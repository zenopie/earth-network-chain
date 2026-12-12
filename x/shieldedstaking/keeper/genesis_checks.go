package keeper

import (
	"context"
	"fmt"
	"time"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/earth-network/earth/x/shieldedstaking/types"
)

// checkUnbondingEntries refuses params under which an epoch's undelegation
// could hit x/staking's max_entries for the module's delegation to one
// validator (audit F8): one entry per epoch over the unbonding time, plus
// one for a sweep under way. It also refuses an unbonding_time above
// types.MaxUnbondingSeconds (stake vintages: a label window must close
// before the credit's vintage can retire).
func (k Keeper) checkUnbondingEntries(ctx context.Context, p types.Params) error {
	ut, err := k.staking.UnbondingTime(ctx)
	if err != nil {
		return err
	}
	if err := CheckUnbondingTime(ut); err != nil {
		return err
	}
	maxEntries, err := k.staking.MaxEntries(ctx)
	if err != nil {
		return err
	}
	if need := p.MaxEpochUnbondings(uint64(ut / time.Second)); need > uint64(maxEntries) {
		return types.ErrInvalidMsg.Wrapf("epoch_seconds %d with x/staking's unbonding_time %s needs max_entries >= %d, have %d",
			p.EpochSeconds, ut, need, maxEntries)
	}
	return nil
}

// checkGenesisValidators refuses a genesis whose books, records, Groundworks votes,
// snapshots or votes name a validator by any string but its canonical
// encoding under this chain's validator codec (keeper.valAddr).
func (k Keeper) checkGenesisValidators(_ context.Context, gs types.GenesisState) error {
	check := func(what, v string) error {
		if _, err := k.valAddr(v); err != nil {
			return fmt.Errorf("genesis %s: %w", what, err)
		}
		return nil
	}
	for _, v := range gs.Validators {
		if err := check("book", v.Validator); err != nil {
			return err
		}
	}
	for _, r := range gs.UnbondRecords {
		if err := check("unbond record", r.Validator); err != nil {
			return err
		}
	}
	for _, v := range gs.Positions {
		if err := check("groundworks vote", v.Validator); err != nil {
			return err
		}
	}
	for _, v := range gs.VintageSupplies {
		if err := check("vintage supply", v.Validator); err != nil {
			return err
		}
	}
	for _, v := range gs.RetiredVintages {
		if err := check("retired vintage", v.Validator); err != nil {
			return err
		}
	}
	for _, s := range gs.Snapshots {
		for _, vs := range s.Validators {
			if err := check("snapshot", vs.Validator); err != nil {
				return err
			}
		}
	}
	for _, v := range gs.Votes {
		if err := check("vote", v.Validator); err != nil {
			return err
		}
	}
	for _, c := range gs.SupplyCheckpoints {
		if err := check("supply checkpoint", c.Validator); err != nil {
			return err
		}
	}
	if gs.EpochSweep != nil && gs.EpochSweep.Cursor != "" {
		if err := check("epoch sweep cursor", gs.EpochSweep.Cursor); err != nil {
			return err
		}
	}
	return nil
}

// CheckUnbondingTime refuses an x/staking unbonding_time above
// types.MaxUnbondingSeconds: a redelegation's label window (unbonding_time
// + MoveTimeSlackSeconds) must close before the credit's stake vintage can
// retire (at least 365 days after the credit). Applied to x/staking's
// MsgUpdateParams on every route that executes it (app/operator_router.go),
// at genesis and by the epoch end's report.
func CheckUnbondingTime(ut time.Duration) error {
	if ut > types.MaxUnbondingSeconds*time.Second {
		return types.ErrInvalidMsg.Wrapf("x/staking unbonding_time %s exceeds %ds: a slash label would outlive its stake vintage",
			ut, types.MaxUnbondingSeconds)
	}
	return nil
}

// checkGenesisDelegations enforces the delegation rule on what x/staking
// loaded (it runs no hooks for an exported genesis): every delegation and
// unbonding delegation is this module's or an operator's on its own
// validator, and every redelegation is this module's (private
// redelegations in flight; a self-bond moved to another validator would stop
// being one, so an operator never redelegates).
//
// A delegation of this module's needs its validator's book (audit 6 C-I2):
// without one, delegating there is refused as settling, and the sweep, which
// walks books, never settles it.
func (k Keeper) checkGenesisDelegations(ctx context.Context, gs types.GenesisState) error {
	dels, err := k.staking.GetAllDelegations(ctx)
	if err != nil {
		return err
	}
	books := make(map[string]bool, len(gs.Validators))
	for _, v := range gs.Validators {
		books[v.Validator] = true
	}
	for _, d := range dels {
		del, val, err := k.delegationAddrs(d.DelegatorAddress, d.ValidatorAddress)
		if err != nil {
			return err
		}
		if !k.AllowedDelegator(del, val) {
			return errorsmod.Wrapf(types.ErrTransparentStaking, "genesis delegation %s -> %s", d.DelegatorAddress, d.ValidatorAddress)
		}
		if del.Equals(k.modAddr) && !books[d.ValidatorAddress] {
			return errorsmod.Wrapf(types.ErrValidator, "genesis: the module's delegation to %s has no book", d.ValidatorAddress)
		}
	}
	var bad error
	if err := k.staking.IterateUnbondingDelegations(ctx, func(_ int64, u stakingtypes.UnbondingDelegation) bool {
		del, val, err := k.delegationAddrs(u.DelegatorAddress, u.ValidatorAddress)
		if err != nil {
			bad = err
		} else if !k.AllowedDelegator(del, val) {
			bad = errorsmod.Wrapf(types.ErrTransparentStaking, "genesis unbonding delegation %s -> %s", u.DelegatorAddress, u.ValidatorAddress)
		}
		return bad != nil
	}); err != nil {
		return err
	}
	if bad != nil {
		return bad
	}
	held := 0
	if err := k.staking.IterateRedelegations(ctx, func(_ int64, r stakingtypes.Redelegation) bool {
		n, err := k.checkRedelegationRecord(ctx, r)
		if err != nil {
			bad = fmt.Errorf("genesis %w", err)
		}
		held += n
		return bad != nil
	}); err != nil {
		return err
	}
	if bad != nil {
		return bad
	}
	if err := k.checkOpenMoves(ctx, held); err != nil {
		return fmt.Errorf("genesis: %w", err)
	}
	return nil
}

// checkRedelegationRecord is the rule for an x/staking redelegation, at
// genesis and in invariant 9: only this module redelegates (a private
// redelegation; an operator's self-bond cannot move), between two different
// canonical validators, with at least one entry and at most
// MaxEntryHeightsPerPair of positive height, in creation-height order (a
// slash's replay relies on it: moves.go slashedEntries). An entry is known
// by its creation height and completion (two can share a height: a move in
// the block where the source began unbonding, and one after, at the
// source's unbonding height). Every unmatured entry of positive height is
// the only one with its height and completion, and its moves (those at its
// height with its completion) hold exactly its shares, so a slash of it is
// owed by them. An entry at height 0 or below
// is a zero-height export's (x/staking reset its height; the export dropped
// its moves): no slash on this chain reaches it, so no shares are checked;
// a move there (a source unbonding since the export) must still match one
// such entry's completion. Returns how many unmatured moves the record's
// entries hold: every unmatured move must be one (invariant 10, genesis).
func (k Keeper) checkRedelegationRecord(ctx context.Context, r stakingtypes.Redelegation) (int, error) {
	del, err := k.addressCodec.StringToBytes(r.DelegatorAddress)
	if err != nil {
		return 0, fmt.Errorf("redelegation delegator %q: %w", r.DelegatorAddress, err)
	}
	if !sdk.AccAddress(del).Equals(k.modAddr) {
		return 0, errorsmod.Wrapf(types.ErrTransparentStaking, "redelegation %s: %s -> %s (only private staking redelegates)",
			r.DelegatorAddress, r.ValidatorSrcAddress, r.ValidatorDstAddress)
	}
	src, err := k.valAddr(r.ValidatorSrcAddress)
	if err != nil {
		return 0, err
	}
	dst, err := k.valAddr(r.ValidatorDstAddress)
	if err != nil {
		return 0, err
	}
	if src.Equals(dst) {
		return 0, errorsmod.Wrapf(types.ErrRedelegation, "redelegation %s -> itself", r.ValidatorSrcAddress)
	}
	id := entryID(r.ValidatorSrcAddress, r.ValidatorDstAddress)
	if n := countedEntries(r.Entries); len(r.Entries) == 0 || n > types.MaxEntryHeightsPerPair {
		return 0, errorsmod.Wrapf(types.ErrRedelegation, "redelegation %s has %d entries, %d of positive height (1.., at most %d)",
			id, len(r.Entries), n, types.MaxEntryHeightsPerPair)
	}
	now := sdk.UnwrapSDKContext(ctx).BlockTime()
	// The unmatured entries' completions, by height.
	open := map[int64]map[int64]math.LegacyDec{}
	var heights []int64
	for i, e := range r.Entries {
		if i > 0 && e.CreationHeight < r.Entries[i-1].CreationHeight {
			return 0, errorsmod.Wrapf(types.ErrRedelegation, "redelegation %s: entries out of creation-height order", id)
		}
		if e.IsMature(now) {
			continue
		}
		h, c := e.CreationHeight, e.CompletionTime.UnixNano()
		if open[h] == nil {
			open[h] = map[int64]math.LegacyDec{}
			heights = append(heights, h)
		}
		if _, dup := open[h][c]; dup && h > 0 {
			return 0, errorsmod.Wrapf(types.ErrRedelegation, "redelegation %s: two entries at height %d completing at %d", id, h, c)
		}
		open[h][c] = e.SharesDst
	}
	moves := 0
	for _, h := range heights {
		sum := map[int64]math.LegacyDec{}
		rng := collections.NewSuperPrefixedTripleRange[string, int64, []byte](id, h)
		if err := k.MovesByEntry.Walk(ctx, rng, func(key collections.Triple[string, int64, []byte]) (bool, error) {
			mv, err := k.Moves.Get(ctx, key.K3())
			if err != nil {
				return true, err
			}
			if mv.SrcValidator != r.ValidatorSrcAddress || mv.DstValidator != r.ValidatorDstAddress || mv.EntryHeight != h {
				return true, errorsmod.Wrapf(types.ErrRedelegation, "move %X is indexed under %s at height %d", mv.Key, id, h)
			}
			if _, ok := open[h][mv.Completion]; !ok {
				return true, errorsmod.Wrapf(types.ErrRedelegation, "move %X: completion %d, no entry of %s at height %d has it", mv.Key, mv.Completion, id, h)
			}
			moves++
			if s, ok := sum[mv.Completion]; ok {
				sum[mv.Completion] = s.Add(mv.Shares)
			} else {
				sum[mv.Completion] = mv.Shares
			}
			return false, nil
		}); err != nil {
			return 0, err
		}
		if h <= 0 {
			continue
		}
		for c, shares := range open[h] {
			got, ok := sum[c]
			if !ok {
				got = math.LegacyZeroDec()
			}
			if !got.Equal(shares) {
				return 0, errorsmod.Wrapf(types.ErrRedelegation, "redelegation %s at height %d: its moves hold %s shares, the entry %s",
					id, h, got, shares)
			}
		}
	}
	return moves, nil
}

// checkOpenMoves: every unmatured move is one of the held moves the module's
// unmatured redelegation entries hold (checkRedelegationRecord counts them).
func (k Keeper) checkOpenMoves(ctx context.Context, held int) error {
	now := sdk.UnwrapSDKContext(ctx).BlockTime().UnixNano()
	open := 0
	if err := k.Moves.Walk(ctx, nil, func(_ []byte, mv types.Move) (bool, error) {
		if mv.Completion > now {
			open++
		}
		return false, nil
	}); err != nil {
		return err
	}
	if open != held {
		return errorsmod.Wrapf(types.ErrRedelegation, "%d unmatured moves, %d of them in an unmatured entry of theirs", open, held)
	}
	return nil
}

func (k Keeper) delegationAddrs(del, val string) (sdk.AccAddress, sdk.ValAddress, error) {
	d, err := k.addressCodec.StringToBytes(del)
	if err != nil {
		return nil, nil, fmt.Errorf("genesis delegator %q: %w", del, err)
	}
	v, err := k.valAddr(val)
	if err != nil {
		return nil, nil, fmt.Errorf("genesis validator %q: %w", val, err)
	}
	return d, v, nil
}

// checkModuleWithdrawAddr refuses a genesis in which x/distribution pays
// this module's delegation rewards anywhere but the module account (audit
// 4, G2): the epoch end withdraws them by balance delta, so rewards paid
// elsewhere would simply never be booked, every private staker's yield
// going to whoever the withdraw address names, with no invariant noticing.
// Nothing on chain can set it (the module has no key, and MsgSetWithdrawAddress
// needs the delegator's signature), so genesis is the one way in.
func (k Keeper) checkModuleWithdrawAddr(ctx context.Context) error {
	wa, err := k.distr.GetDelegatorWithdrawAddr(ctx, k.modAddr)
	if err != nil {
		return err
	}
	if !wa.Equals(k.modAddr) {
		return fmt.Errorf("genesis: the %s module account's withdraw address is %s, not itself", types.ModuleName, wa)
	}
	return nil
}
