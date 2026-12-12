package keeper

import (
	"context"
	"encoding/hex"
	"errors"
	"sort"
	"strconv"
	"time"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/earth-network/earth/x/shieldedstaking/types"
)

// ---- which moves a slash reached ---------------------------------------------

// openSlashWatch starts watching a slash of src (x/staking's
// BeforeValidatorModified, outside txs): the module's shares at every
// destination of its redelegations from src. Never fails the slash.
func (k Keeper) openSlashWatch(ctx context.Context, src sdk.ValAddress, reds []stakingtypes.Redelegation) {
	k.finishSlashWatch(ctx)
	srcoper := k.valString(src)
	if err := k.guarded(ctx, func(cc context.Context) error {
		if err := k.WatchSrc.Set(cc, srcoper); err != nil {
			return err
		}
		// The source is re-weighed at the end of the block, like every
		// destination (prepareRedelegationSlash), even when x/staking takes
		// the whole slash from the entries and never calls
		// BeforeValidatorSlashed for it (audit 7).
		if err := k.SlashedValidators.Set(cc, srcoper); err != nil {
			return err
		}
		mod := k.modString(cc)
		for _, r := range reds {
			if r.DelegatorAddress != mod {
				continue
			}
			dst, err := k.valAddr(r.ValidatorDstAddress)
			if err != nil {
				return err
			}
			shares := math.LegacyZeroDec()
			if del, err := k.staking.GetDelegation(cc, k.modAddr, dst); err == nil {
				shares = del.Shares
			} else if !errors.Is(err, stakingtypes.ErrNoDelegation) {
				return err
			}
			if err := k.WatchShares.Set(cc, r.ValidatorDstAddress, shares); err != nil {
				return err
			}
			if err := k.WatchCalls.Set(cc, r.ValidatorDstAddress, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		k.failure(ctx, "slash_watch", srcoper, err)
	}
}

// countSlashUnbond counts x/staking's unbonding of the module's delegation at
// val while a slash is watched: one per slashed entry of the module's
// redelegation from the source to val.
func (k Keeper) countSlashUnbond(ctx context.Context, del sdk.AccAddress, val sdk.ValAddress) {
	if !del.Equals(k.modAddr) || len(sdk.UnwrapSDKContext(ctx).TxBytes()) != 0 {
		return
	}
	if has, err := k.WatchSrc.Has(ctx); err != nil || !has {
		return
	}
	dst := k.valString(val)
	n, err := k.WatchCalls.Get(ctx, dst)
	if err != nil {
		return // not a destination of the source's redelegations
	}
	if err := k.WatchCalls.Set(ctx, dst, n+1); err != nil {
		k.failure(ctx, "slash_watch", dst, err)
	}
}

// finishSlashWatch settles the watched slash, if any: per destination, the
// burnt shares become slash debt owed by the moves of the slashed entries.
// Never fails; the watch is cleared.
func (k Keeper) finishSlashWatch(ctx context.Context) {
	src, err := k.WatchSrc.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		return
	}
	type dstWatch struct {
		dst    string
		before math.LegacyDec
		calls  uint64
	}
	var dsts []dstWatch
	_ = k.WatchShares.Walk(ctx, nil, func(dst string, before math.LegacyDec) (bool, error) {
		calls, _ := k.WatchCalls.Get(ctx, dst)
		dsts = append(dsts, dstWatch{dst, before, calls})
		return false, nil
	})
	for _, d := range dsts {
		if d.calls == 0 {
			continue
		}
		if err := k.guarded(ctx, func(cc context.Context) error {
			return k.settleSlash(cc, src, d.dst, d.before, d.calls)
		}); err != nil {
			k.failure(ctx, "slash_debt", d.dst, err)
		}
	}
	if err := k.guarded(ctx, func(cc context.Context) error {
		for _, d := range dsts {
			if err := k.WatchShares.Remove(cc, d.dst); err != nil {
				return err
			}
			if err := k.WatchCalls.Remove(cc, d.dst); err != nil {
				return err
			}
		}
		return k.WatchSrc.Remove(cc)
	}); err != nil {
		k.failure(ctx, "slash_watch", src, err)
	}
}

// settleSlash books the slash of src's redelegations into dst: x/staking
// unbonded `calls` entries' slash shares from the module's delegation at dst
// (its shares fell from before) and burnt them. That value's derth comes off
// dst's supply, so dst's rate is what it was before the burn, and the moves
// of the slashed entries owe it pro rata to the shares the slash took from
// each (their debt rows). Burnt shares no move owns (an entry at height 0 or
// below, whose moves a zero-height export dropped) stay with dst's book.
func (k Keeper) settleSlash(ctx context.Context, src, dstoper string, before math.LegacyDec, calls uint64) error {
	srcAddr, err := k.valAddr(src)
	if err != nil {
		return err
	}
	dst, err := k.valAddr(dstoper)
	if err != nil {
		return err
	}
	now := math.LegacyZeroDec()
	if del, err := k.staking.GetDelegation(ctx, k.modAddr, dst); err == nil {
		now = del.Shares
	} else if !errors.Is(err, stakingtypes.ErrNoDelegation) {
		return err
	}
	burnt := before.Sub(now)
	if !burnt.IsPositive() {
		return nil
	}
	red, err := k.staking.GetRedelegation(ctx, k.modAddr, srcAddr, dst)
	if err != nil {
		return err
	}
	fractions, err := k.slashFractions(ctx)
	if err != nil {
		return err
	}
	hit, ok := slashedEntries(red.Entries, sdk.UnwrapSDKContext(ctx).BlockTime(), fractions, before, burnt, calls)
	if !ok {
		return errorsmod.Wrapf(types.ErrRedelegation, "no replay of x/staking's slash of the %s -> %s entries makes %d unbonds of %s shares: the book absorbs them",
			src, dstoper, calls, burnt)
	}
	id := entryID(src, dstoper)
	type owed struct {
		mv     types.Move
		weight math.LegacyDec
	}
	var moves []owed
	for _, h := range hit {
		ms, _, err := k.entryMoves(ctx, id, h.entry, int(^uint(0)>>1))
		if err != nil {
			return err
		}
		for _, mv := range ms {
			// The move's part of what the slash took from its entry.
			moves = append(moves, owed{mv, mv.Shares.Mul(h.shares).Quo(h.entry.SharesDst)})
		}
	}
	if len(moves) == 0 {
		return errorsmod.Wrapf(types.ErrRedelegation, "no move owns the slashed %s -> %s entries: the book absorbs %s shares", src, dstoper, burnt)
	}
	// The burnt shares' value now, and the derth it backed at dst's rate
	// before the burn: dst's rate is (B + v) / S before and B / (S - debt)
	// after, equal for debt = v x S / (B + v).
	v, err := k.staking.GetValidator(ctx, dst)
	if err != nil {
		return err
	}
	value := v.TokensFromShares(burnt).TruncateInt()
	b, s, err := k.Backing(ctx, dstoper)
	if err != nil {
		return err
	}
	if !s.IsPositive() || !value.IsPositive() {
		return nil
	}
	total := value.Mul(s).Quo(b.Add(value))
	// A move whose label may already have cleared (move_time below the
	// highest clear_before named: only an x/staking entry merged into a
	// later one keeps a move slashable past its window, mergeOldEntries)
	// owes nothing on its note: its note may hold the whole exposure, and
	// dst's supply already counts it. Its share of the burn stays with
	// dst's rate, so dst's live holders bear it, once, through the rate,
	// and no vintage is charged for derth its notes still hold (audit 1,
	// L2: charging the credit's vintage left its last holders unable to
	// leave, or, once it retired, stranded the debt in its held payout
	// while the rate bore it too).
	cleared, err := k.clearedBefore(ctx)
	if err != nil {
		return err
	}
	late := make([]bool, len(moves))
	inWeight := math.LegacyZeroDec()
	for i, o := range moves {
		late[i] = o.mv.MoveTime < cleared
		if !late[i] {
			inWeight = inWeight.Add(o.weight)
		}
	}
	// What the in-window moves owe: all of it when none is late.
	owedIn := total
	if inWeight.LT(burnt) {
		owedIn = math.LegacyNewDecFromInt(total).Mul(inWeight).Quo(burnt).TruncateInt()
	}
	// Each in-window move owes floor(total x weight / burnt), within its
	// retained value. The flooring's remainder (under one derth per move; a
	// capped move's excess is not passed on) goes, one derth each, to the
	// in-window moves owing most that still have retained value: rounding
	// favours the book, not the movers (audit C-9).
	base, err := k.baseVintage(ctx)
	if err != nil {
		return err
	}
	// Each move's vintage may have a coarser scale than the book's current
	// scale (factor = bookScale / vintageScale >= 1). Convert each move's
	// canonical debt into its vintage's raw derth units.
	factors := make([]uint64, len(moves))
	for i, o := range moves {
		vin := o.mv.Vintage
		if vin == 0 {
			vin = base
		}
		f, err := k.vintageFactor(ctx, dstoper, vin)
		if err != nil {
			return err
		}
		factors[i] = f
	}
	debts := make([]math.Int, len(moves))
	floors := math.ZeroInt()
	for i, o := range moves {
		if late[i] {
			debts[i] = math.ZeroInt()
			continue
		}
		dCanon := math.LegacyNewDecFromInt(total).Mul(o.weight).Quo(burnt).TruncateInt()
		f := int64(factors[i])
		var d math.Int
		if f == 1 {
			d = dCanon
		} else {
			// Ceiling division favors the book (audit C-9) when a coarser vintage owes fractional canonical units.
			d = dCanon.AddRaw(f - 1).QuoRaw(f)
		}
		floors = floors.Add(d.MulRaw(f))
		if d.GT(o.mv.Retained) {
			d = o.mv.Retained
		}
		debts[i] = d
	}
	if rem := owedIn.Sub(floors); rem.IsPositive() {
		order := make([]int, len(moves))
		for i := range order {
			order[i] = i
		}
		sort.SliceStable(order, func(x, y int) bool {
			return moves[order[x]].weight.GT(moves[order[y]].weight)
		})
		for _, i := range order {
			if !rem.IsPositive() {
				break
			}
			f := int64(factors[i])
			if !late[i] && debts[i].LT(moves[i].mv.Retained) {
				debts[i] = debts[i].AddRaw(1)
				if rem.GT(math.NewInt(f)) {
					rem = rem.SubRaw(f)
				} else {
					rem = math.ZeroInt()
				}
			}
		}
	}
	byVintage := map[uint32]math.Int{}
	var vintages []uint32
	absorbed := 0
	for i, o := range moves {
		mv := o.mv
		d := debts[i]
		if late[i] {
			absorbed++
		}
		if !d.IsPositive() {
			continue
		}
		mv.Retained = mv.Retained.Sub(d)
		vin := mv.Vintage
		if vin == 0 {
			vin = base
		}
		if cur, ok := byVintage[vin]; ok {
			byVintage[vin] = cur.Add(d)
		} else {
			byVintage[vin] = d
			vintages = append(vintages, vin)
		}
		if err := k.Moves.Set(ctx, mv.Key, mv); err != nil {
			return err
		}
		if err := k.setDebtRow(ctx, mv.Key, mv.Retained.Uint64()); err != nil {
			return err
		}
		sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeMoveSlashed,
			sdk.NewAttribute(types.AttributeKeyMoveKey, hex.EncodeToString(mv.Key)),
			sdk.NewAttribute(types.AttributeKeySrcValidator, src),
			sdk.NewAttribute(types.AttributeKeyDstValidator, dstoper),
			sdk.NewAttribute(types.AttributeKeyDebt, d.String()),
			sdk.NewAttribute(types.AttributeKeyRetained, mv.Retained.String()),
		))
	}
	// The debt comes off the supply of the vintage each move's credit
	// landed in. An in-window move's labelled note is in that vintage (a
	// label never leaves its note's vintage: a check-in's credit lane is
	// unlabelled) and the vintage is live (its window closes before the
	// vintage can retire: types.MaxUnbondingSeconds), so the vintage holds
	// at least the debt; less is an invariant failure, and the whole slash
	// then stays with the rate (the guarded settle writes nothing).
	sort.Slice(vintages, func(i, j int) bool { return vintages[i] < vintages[j] })
	booked := math.ZeroInt()
	for _, vin := range vintages {
		if !types.VintageLive(vin, k.currentVintage(ctx)) {
			return types.ErrInvariant.Wrapf("slash debt on %s's vintage %d, which is not live", dstoper, vin)
		}
		if err := k.addVintageSupply(ctx, dstoper, vin, byVintage[vin].Neg()); err != nil {
			return errorsmod.Wrapf(types.ErrInvariant, "slash debt on %s's vintage %d: %v", dstoper, vin, err)
		}
		factor, err := k.vintageFactor(ctx, dstoper, vin)
		if err != nil {
			return err
		}
		booked = booked.Add(byVintage[vin].MulRaw(int64(factor)))
	}
	vs, err := k.ValidatorState(ctx, dstoper)
	if err != nil {
		return err
	}
	if err := k.checkpointSupply(ctx, &vs); err != nil {
		return err
	}
	if booked.GT(vs.DerthSupply) {
		return types.ErrInvariant.Wrapf("%s: slash debt %s above its supply %s", dstoper, booked, vs.DerthSupply)
	}
	vs.DerthSupply = vs.DerthSupply.Sub(booked)
	vs.SlashDebt = vs.SlashDebt.Add(booked)
	if err := k.Validators.Set(ctx, dstoper, vs); err != nil {
		return err
	}
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeSlashDebt,
		sdk.NewAttribute(types.AttributeKeySrcValidator, src),
		sdk.NewAttribute(types.AttributeKeyDstValidator, dstoper),
		sdk.NewAttribute(types.AttributeKeyValue, value.String()),
		sdk.NewAttribute(types.AttributeKeyDebt, booked.String()),
		sdk.NewAttribute(types.AttributeKeyEntries, strconv.FormatUint(calls, 10)),
		sdk.NewAttribute(types.AttributeKeyLateMoves, strconv.Itoa(absorbed)),
	))
	return nil
}

// slashFractions is every fraction x/staking's Slash is called with: x/slashing's
// downtime fraction and x/evidence's double-sign one (x/evidence has no
// router, so nothing else slashes).
func (k Keeper) slashFractions(ctx context.Context) ([]math.LegacyDec, error) {
	ds, err := k.slashing.SlashFractionDoubleSign(ctx)
	if err != nil {
		return nil, err
	}
	dt, err := k.slashing.SlashFractionDowntime(ctx)
	if err != nil {
		return nil, err
	}
	if dt.Equal(ds) {
		return []math.LegacyDec{ds}, nil
	}
	return []math.LegacyDec{ds, dt}, nil
}

// entryHit is an entry a slash reached and the shares it took from the
// module's delegation at the destination.
type entryHit struct {
	entry  stakingtypes.RedelegationEntry
	shares math.LegacyDec
}

// slashedEntries replays x/staking's SlashRedelegation on a pair's entries
// (in its order) for each candidate fraction and each infraction height an
// entry boundary allows, the module's delegation holding `before` shares
// (its unbonding delegation at the destination is set aside, so nothing
// reduces a slash amount): an entry is slashed iff created at or after the
// infraction height, not mature, its slash amount trunc(f x initial balance)
// and its shares f x shares_dst both non-zero, and the delegation still
// there; it takes min(f x shares_dst, the delegation's shares). The replay
// that makes exactly `calls` unbonds of exactly `burnt` shares in all is the
// slash. Entries are in creation-height order (checkRedelegationRecord), so
// the entries an infraction height reaches are a suffix.
func slashedEntries(entries []stakingtypes.RedelegationEntry, now time.Time, fractions []math.LegacyDec,
	before, burnt math.LegacyDec, calls uint64,
) ([]entryHit, bool) {
	type eligible struct {
		at  int
		hit entryHit
	}
	// replay is x/staking's loop over entries[from:], the delegation's
	// shares capping each unbond (and gone once they reach 0).
	replay := func(el []eligible) ([]entryHit, math.LegacyDec) {
		running := before
		var hit []entryHit
		total := math.LegacyZeroDec()
		for _, x := range el {
			if !running.IsPositive() {
				break
			}
			sh := x.hit.shares
			if sh.GT(running) {
				sh = running
			}
			running = running.Sub(sh)
			total = total.Add(sh)
			hit = append(hit, entryHit{x.hit.entry, sh})
		}
		return hit, total
	}
	gone := burnt.Equal(before) // the module's delegation at dst is gone
	for _, f := range fractions {
		if !f.IsPositive() {
			continue
		}
		var el []eligible
		for i, e := range entries {
			if e.IsMature(now) && !e.OnHold() || f.MulInt(e.InitialBalance).TruncateInt().IsZero() {
				continue
			}
			if sh := f.Mul(e.SharesDst); !sh.IsZero() {
				el = append(el, eligible{i, entryHit{e, sh}})
			}
		}
		// From the latest boundary back: an infraction height above
		// entries[from-1]'s height and at most entries[from]'s reaches
		// entries[from:]. With the delegation still there, nothing capped
		// an unbond: the suffix's uncapped sum is what was burnt.
		first, sum := len(el), math.LegacyZeroDec()
		for from := len(entries) - 1; from >= 0; from-- {
			for first > 0 && el[first-1].at >= from {
				first--
				sum = sum.Add(el[first].hit.shares)
			}
			if from > 0 && entries[from-1].CreationHeight == entries[from].CreationHeight {
				continue
			}
			switch {
			case !gone && sum.GTE(before):
				// Past here the delegation would have run out.
			case !gone:
				if uint64(len(el)-first) == calls && sum.Equal(burnt) {
					hit := make([]entryHit, 0, calls)
					for _, x := range el[first:] {
						hit = append(hit, x.hit)
					}
					return hit, true
				}
			case sum.GTE(before):
				if hit, total := replay(el[first:]); uint64(len(hit)) == calls && total.Equal(burnt) {
					return hit, true
				}
			}
		}
	}
	return nil, false
}
