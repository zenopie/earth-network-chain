package keeper

import (
	"context"
	"errors"
	"time"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/earth-network/earth/x/shieldedstaking/types"
)

// Note-enforced slash debt (ORCHARD_DESIGN.md 8.7).
//
// A private redelegation ("move") from src to dst credits derth/dst to its
// owner's note LABELLED with the move: (move key = the credit nullifier,
// move_time, exposed = the credited derth), hidden in the note's commitment.
// The bonded part of the value moves with x/staking's primitives (Unbond at
// src, Delegate at dst, a redelegation entry the module records itself), so
// there is no transitive lock and no max_entries, and x/staking still
// slashes the entry when src is punished for an infraction before the move:
// it unbonds slash_fraction x the entry's shares from the module's
// delegation at dst and burns them.
//
// The module covers that burn so dst's rate does not move: the derth the
// burnt value backed is taken off dst's supply (ValidatorState.slash_debt),
// and the moves in the slashed entries owe it, pro rata to their shares, as
// rows of the slash debt tree (debt_tree.go): what each move's exposure is
// still worth. The exposure never leaves its note while the move's entry can
// be slashed (the circuit keeps the label on the note and moves only its
// unexposed value), so every note that owes is in dst's book. Once the
// entry has matured (the label window: the longest unbonding_time seen
// plus MoveTimeSlackSeconds after move_time) the next stake proof spending
// the note clears the label at the row's retained value (or the whole
// exposure for a move never slashed): from then on the note holds exactly
// what it is worth, and the supply already left the rest out. Votes count a
// labelled note at its current value. Nothing about which note owes, or how
// much a note holds, becomes public.
//
// Which moves a slash reached: x/staking calls BeforeValidatorModified(src)
// as a slash begins (openSlashWatch: the module's shares at each dst), then
// unbonds the module's delegation at dst once per entry of the module's
// (src, dst) redelegation it slashes (BeforeDelegationSharesModified:
// countSlashUnbond). No hook names the slash's fraction or infraction height,
// so finishSlashWatch (at the next slash, or this module's BeginBlocker,
// right after x/slashing's and x/evidence's: no tx runs in between) replays
// x/staking's own rule (SlashRedelegation) on the pair's entries for each
// fraction x/staking is ever called with (x/slashing's downtime and
// x/evidence's double sign, read from x/slashing's params in the same block)
// and each infraction height an entry boundary allows: the one replay that
// makes exactly the counted unbonds and burns exactly the fall of the
// module's shares is the slash (slashedEntries). An entry x/staking skips
// (its slash truncates to nothing, or the delegation is gone) is skipped in
// the replay too, whatever slash fraction governance sets (audit 7, A7-L2).

// labelWindow is how long after its move_time a label lasts: the longest
// x/staking unbonding_time seen (the entry's maturity, from any block time up
// to MoveTimeSlackSeconds after move_time), plus that slack.
func (k Keeper) labelWindow(ctx context.Context) (uint64, error) {
	max, err := k.MaxUnbonding.Get(ctx)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return 0, err
	}
	ut, err := k.staking.UnbondingTime(ctx)
	if err != nil {
		return 0, err
	}
	if cur := unbondingSeconds(ut); cur > max {
		max = cur
	}
	return max + types.MoveTimeSlackSeconds, nil
}

func unbondingSeconds(d time.Duration) uint64 {
	s := uint64(d / time.Second)
	if d%time.Second != 0 {
		s++
	}
	return s
}

// noteMaxUnbonding records the current unbonding_time if it is the longest
// seen (EndBlocker, InitGenesis): a later cut by governance does not shorten
// the window of labels made before it.
func (k Keeper) noteMaxUnbonding(ctx context.Context) error {
	max, err := k.MaxUnbonding.Get(ctx)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return err
	}
	ut, err := k.staking.UnbondingTime(ctx)
	if err != nil {
		return err
	}
	if cur := unbondingSeconds(ut); cur > max {
		return k.MaxUnbonding.Set(ctx, cur)
	}
	return nil
}

// noteClearBefore records cb, an accepted stake proof's clear_before, if it
// is the highest named: every label with an earlier move_time may have
// cleared since (settleSlash).
func (k Keeper) noteClearBefore(ctx context.Context, cb uint64) error {
	cur, err := k.MaxClearBefore.Get(ctx)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return err
	}
	if cb > cur {
		return k.MaxClearBefore.Set(ctx, cb)
	}
	return nil
}

// clearedBefore is the move_time below which a label may have cleared: the
// highest clear_before a proof has named, or the current ClearBefore if
// higher (any later proof may name that; a label window that governance
// lengthened since does not lower it).
func (k Keeper) clearedBefore(ctx context.Context) (uint64, error) {
	named, err := k.MaxClearBefore.Get(ctx)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return 0, err
	}
	cb, err := k.ClearBefore(ctx)
	if err != nil {
		return 0, err
	}
	if cb > named {
		named = cb
	}
	return named, nil
}

// ClearBefore is the latest clear_before a stake proof may name now: the
// block time less the label window (0 before the chain is that old).
func (k Keeper) ClearBefore(ctx context.Context) (uint64, error) {
	w, err := k.labelWindow(ctx)
	if err != nil {
		return 0, err
	}
	now := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
	if now < 0 || uint64(now) <= w {
		return 0, nil
	}
	return uint64(now) - w, nil
}

// checkStakeClear: every stake proof names the label window's current
// clear_before and the current debt root (audit 7, B L-1 / A7-L3), whether or
// not it clears a label, so a proof that clears one looks like every other:
// clear_before within ClearBeforeSlackSeconds below ClearBefore(now) (the
// proof was made against a recent block), and the debt root current. (Both
// are 0 only while the block time is less than the window, which no real
// chain sees.) The circuit clears only a label with move_time <
// clear_before, and checks nothing about either when it clears none.
func (k Keeper) checkStakeClear(ctx context.Context, p *types.StakeProof) error {
	cb, err := k.ClearBefore(ctx)
	if err != nil {
		return err
	}
	if cb == 0 {
		if p.ClearBefore != 0 {
			return types.ErrStakeTree.Wrapf("clear_before must be 0 while the block time is within the label window (it is %d)", p.ClearBefore)
		}
		return nil
	}
	lo := uint64(1)
	if cb > types.ClearBeforeSlackSeconds {
		lo = cb - types.ClearBeforeSlackSeconds
	}
	if p.ClearBefore < lo || p.ClearBefore > cb {
		return types.ErrStakeTree.Wrapf("clear_before %d is not within [%d, %d]: name the label window's current clear_before (Query/DebtTree)", p.ClearBefore, lo, cb)
	}
	return k.checkDebtRoot(ctx, p.DebtRoot)
}

// checkMoveTime refuses a move_time the block time is not within
// [move_time, move_time + MoveTimeSlackSeconds] of.
func checkMoveTime(ctx context.Context, moveTime uint64) error {
	now := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
	if now < 0 || moveTime > uint64(now) || uint64(now)-moveTime > types.MoveTimeSlackSeconds {
		return errorsmod.Wrapf(types.ErrRedelegation, "move_time %d is not within %ds before the block time %d (name a recent block's time)",
			moveTime, types.MoveTimeSlackSeconds, now)
	}
	return nil
}

func entryID(src, dst string) string { return src + "/" + dst }

// moveBonded moves shares worth `bonded` of the module's delegation from src
// to dst at once, as x/staking's BeginRedelegation does but without its
// transitive and max_entries refusals: Unbond at src, Delegate at dst, and
// the redelegation entry recorded (one per (src, dst, block): moves in one
// block share it), so a slash of src for an infraction before the move still
// reaches it. Returns the shares created at dst and the entry's height and
// completion (both 0 when src is unbonded: no entry, nothing to slash).
func (k Keeper) moveBonded(ctx sdk.Context, src, dst sdk.ValAddress, bonded math.Int) (math.LegacyDec, int64, int64, error) {
	srcVal, err := k.staking.GetValidator(ctx, src)
	if err != nil {
		return math.LegacyDec{}, 0, 0, errorsmod.Wrapf(types.ErrRedelegation, "source: %v", err)
	}
	dstVal, err := k.staking.GetValidator(ctx, dst)
	if err != nil {
		return math.LegacyDec{}, 0, 0, errorsmod.Wrapf(types.ErrRedelegation, "destination: %v", err)
	}
	shares, err := k.staking.ValidateUnbondAmount(ctx, k.modAddr, src, bonded)
	if err != nil {
		return math.LegacyDec{}, 0, 0, errorsmod.Wrapf(types.ErrRedelegation, "%s from the source: %v", bonded, err)
	}
	returned, err := k.staking.Unbond(ctx, k.modAddr, src, shares)
	if err != nil {
		return math.LegacyDec{}, 0, 0, errorsmod.Wrapf(types.ErrRedelegation, "unbond: %v", err)
	}
	if !returned.IsPositive() {
		return math.LegacyDec{}, 0, 0, errorsmod.Wrap(types.ErrRedelegation, "the source returns nothing for that value")
	}
	created, err := k.staking.Delegate(ctx, k.modAddr, returned, srcVal.GetStatus(), dstVal, false)
	if err != nil {
		return math.LegacyDec{}, 0, 0, errorsmod.Wrapf(types.ErrRedelegation, "delegate: %v", err)
	}
	// x/staking's getBeginInfo, after the unbond (a source that just lost
	// its last bonded tokens may be unbonding now).
	if srcVal, err = k.staking.GetValidator(ctx, src); err != nil {
		return math.LegacyDec{}, 0, 0, err
	}
	ut, err := k.staking.UnbondingTime(ctx)
	if err != nil {
		return math.LegacyDec{}, 0, 0, err
	}
	var completion time.Time
	var height int64
	switch {
	case srcVal.IsBonded():
		completion, height = ctx.BlockTime().Add(ut), ctx.BlockHeight()
	case srcVal.IsUnbonding():
		completion, height = srcVal.UnbondingTime, srcVal.UnbondingHeight
	default: // unbonded: nothing can be slashed, no entry
		return created, 0, 0, nil
	}
	h, c, err := k.recordEntry(ctx, src, dst, height, completion, returned, shares, created)
	return created, h, c, err
}

// recordEntry adds the move to the module's (src, dst) redelegation: into the
// latest entry when it has the same creation height and completion (moves in
// one block, or from one unbonding source); else as a new entry, queued for
// completion, after merging the two oldest when the pair already holds
// MaxEntryHeightsPerPair (mergeOldEntries). Only if no two entries can be
// merged does the move join the latest entry, which keeps its height and
// completion. Returns the entry's height and completion (ns), which the move
// records.
func (k Keeper) recordEntry(ctx sdk.Context, src, dst sdk.ValAddress, height int64, completion time.Time,
	balance math.Int, sharesSrc, sharesDst math.LegacyDec,
) (int64, int64, error) {
	red, err := k.staking.GetRedelegation(ctx, k.modAddr, src, dst)
	switch {
	case errors.Is(err, stakingtypes.ErrNoRedelegation):
	case err != nil:
		return 0, 0, err
	default:
		n := len(red.Entries)
		joinLast := n > 0 && red.Entries[n-1].CreationHeight == height && red.Entries[n-1].CompletionTime.Equal(completion)
		if !joinLast && countedEntries(red.Entries) >= types.MaxEntryHeightsPerPair {
			merged, err := k.mergeOldEntries(ctx, &red)
			if err != nil {
				return 0, 0, err
			}
			joinLast = !merged
		}
		if joinLast {
			e := &red.Entries[n-1]
			e.InitialBalance = e.InitialBalance.Add(balance)
			e.SharesDst = e.SharesDst.Add(sharesDst)
			return e.CreationHeight, e.CompletionTime.UnixNano(), k.staking.SetRedelegation(ctx, red)
		}
	}
	red, err = k.staking.SetRedelegationEntry(ctx, k.modAddr, src, dst, height, completion, balance, sharesSrc, sharesDst)
	if err != nil {
		return 0, 0, err
	}
	return height, completion.UnixNano(), k.staking.InsertRedelegationQueue(ctx, red, completion)
}

// countedEntries is how many entries count against MaxEntryHeightsPerPair:
// those of positive creation height (an entry at height 0 or below is a
// zero-height export's, never slashed on this chain, and matures away).
func countedEntries(es []stakingtypes.RedelegationEntry) int {
	n := 0
	for _, e := range es {
		if e.CreationHeight > 0 {
			n++
		}
	}
	return n
}

// mergeOldEntries merges two adjacent entries of red, the oldest pair whose
// moves (at most MaxMergeMoves together) can be re-filed, trying at most
// MergeTries pairs, and saves red. The merged entry takes the later
// creation height (a slash for an infraction between the two heights now
// charges the older entry's moves too: never less than x/staking would) and
// the later completion (audit C-2: the earlier one let x/staking complete
// the merged entry before the newer moves' slash window closed, so their
// share of a late slash fell on src's holders). Each entry's queue slot
// stays, and the one at the later completion completes it. The older
// entry's moves stay slashable to the later completion, past their own
// label window: a slash then writes their debt row after their labels could
// clear (a label cleared already carries none of it; the cut falls on dst's
// holders), and a Groundworks vote's pending exposure waits for the move's
// completion before it counts (maturesAt). Its moves' entry height and
// completion follow. Returns false, with nothing changed, when no pair
// qualifies.
func (k Keeper) mergeOldEntries(ctx context.Context, red *stakingtypes.Redelegation) (bool, error) {
	id := entryID(red.ValidatorSrcAddress, red.ValidatorDstAddress)
	var idx []int
	for i, e := range red.Entries {
		if e.CreationHeight > 0 {
			idx = append(idx, i)
		}
	}
	for a := 0; a+1 < len(idx) && a < types.MergeTries; a++ {
		i, j := idx[a], idx[a+1]
		ei, ej := red.Entries[i], red.Entries[j]
		mi, ok, err := k.entryMoves(ctx, id, ei, types.MaxMergeMoves)
		if err != nil {
			return false, err
		}
		if !ok {
			continue
		}
		mj, ok, err := k.entryMoves(ctx, id, ej, types.MaxMergeMoves-len(mi))
		if err != nil {
			return false, err
		}
		if !ok {
			continue
		}
		m := ej
		if ei.CreationHeight > m.CreationHeight {
			m.CreationHeight = ei.CreationHeight
		}
		if ei.CompletionTime.After(m.CompletionTime) {
			m.CompletionTime = ei.CompletionTime
		}
		m.InitialBalance = ei.InitialBalance.Add(ej.InitialBalance)
		m.SharesDst = ei.SharesDst.Add(ej.SharesDst)
		entries := make([]stakingtypes.RedelegationEntry, 0, len(red.Entries)-1)
		entries = append(entries, red.Entries[:i]...)
		entries = append(entries, red.Entries[i+1:j]...)
		entries = append(entries, m)
		entries = append(entries, red.Entries[j+1:]...)
		red.Entries = entries
		if err := k.staking.SetRedelegation(ctx, *red); err != nil {
			return false, err
		}
		// The merged-away entry's unbonding id indexes nothing now (its
		// queue slot finds the record and completes nothing, or completes
		// the merged entry if it matured).
		if err := k.staking.DeleteUnbondingIndex(ctx, ei.UnbondingId); err != nil {
			return false, err
		}
		for _, mv := range append(mi, mj...) {
			if err := k.removeMoveIndexes(ctx, mv); err != nil {
				return false, err
			}
			mv.EntryHeight, mv.Completion = m.CreationHeight, m.CompletionTime.UnixNano()
			if err := k.putMove(ctx, mv); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	return false, nil
}

// entryMoves is the moves of entry e of the pair id (its height and
// completion), or false when there are more than limit.
func (k Keeper) entryMoves(ctx context.Context, id string, e stakingtypes.RedelegationEntry, limit int) ([]types.Move, bool, error) {
	var out []types.Move
	over := false
	rng := collections.NewSuperPrefixedTripleRange[string, int64, []byte](id, e.CreationHeight)
	err := k.MovesByEntry.Walk(ctx, rng, func(key collections.Triple[string, int64, []byte]) (bool, error) {
		mv, err := k.Moves.Get(ctx, key.K3())
		if err != nil {
			return true, err
		}
		if mv.Completion != e.CompletionTime.UnixNano() {
			return false, nil // another entry at the same height (height <= 0 only)
		}
		if len(out) >= limit {
			over = true
			return true, nil
		}
		out = append(out, mv)
		return false, nil
	})
	return out, !over, err
}

func (k Keeper) valString(v sdk.ValAddress) string {
	s, _ := k.staking.ValidatorAddressCodec().BytesToString(v)
	return s
}

// putMove stores a move and its indexes.
func (k Keeper) putMove(ctx context.Context, mv types.Move) error {
	if err := k.Moves.Set(ctx, mv.Key, mv); err != nil {
		return err
	}
	if err := k.MovesByEntry.Set(ctx, collections.Join3(entryID(mv.SrcValidator, mv.DstValidator), mv.EntryHeight, mv.Key)); err != nil {
		return err
	}
	return k.MovesByCompletion.Set(ctx, collections.Join(mv.Completion, mv.Key))
}

// removeMoveIndexes removes a move's two indexes (not the move).
func (k Keeper) removeMoveIndexes(ctx context.Context, mv types.Move) error {
	if err := k.MovesByEntry.Remove(ctx, collections.Join3(entryID(mv.SrcValidator, mv.DstValidator), mv.EntryHeight, mv.Key)); err != nil {
		return err
	}
	return k.MovesByCompletion.Remove(ctx, collections.Join(mv.Completion, mv.Key))
}

// pruneMoves forgets moves whose entry has matured (x/staking no longer
// slashes it): at most limit a block. A slashed move keeps its debt row.
func (k Keeper) pruneMoves(ctx context.Context, limit int) error {
	now := sdk.UnwrapSDKContext(ctx).BlockTime().UnixNano()
	var done []collections.Pair[int64, []byte]
	if err := k.MovesByCompletion.Walk(ctx, nil, func(key collections.Pair[int64, []byte]) (bool, error) {
		if key.K1() > now || len(done) >= limit {
			return true, nil
		}
		done = append(done, key)
		return false, nil
	}); err != nil {
		return err
	}
	for _, key := range done {
		mv, err := k.Moves.Get(ctx, key.K2())
		if err != nil {
			return err
		}
		if err := k.MovesByEntry.Remove(ctx, collections.Join3(entryID(mv.SrcValidator, mv.DstValidator), mv.EntryHeight, mv.Key)); err != nil {
			return err
		}
		if err := k.MovesByCompletion.Remove(ctx, key); err != nil {
			return err
		}
		if err := k.Moves.Remove(ctx, key.K2()); err != nil {
			return err
		}
	}
	return nil
}
