package keeper

import (
	"context"
	"errors"
	"sort"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"

	allocationtypes "github.com/earth-network/earth/x/allocation/types"
	"github.com/earth-network/earth/x/shieldedstaking/types"
)

// freshTotals makes v's totals belong to epoch: totals from an older epoch
// (before a reset) are deleted first.
func (k Keeper) freshTotals(ctx context.Context, v string, epoch uint64) error {
	e, err := k.GwEpoch.Get(ctx, v)
	if err == nil && e == epoch {
		return nil
	}
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return err
	}
	if err := k.clearTotals(ctx, v); err != nil {
		return err
	}
	return k.GwEpoch.Set(ctx, v, epoch)
}

// clearTotals deletes v's totals, every vintage's.
func (k Keeper) clearTotals(ctx context.Context, v string) error {
	return k.GwTotals.Clear(ctx, collections.NewPrefixedTripleRange[string, uint32, uint64](v))
}

// liveTotalsRange is v's totals of the vintages live in month cur.
func liveTotalsRange(v string, cur uint32) *collections.Range[collections.Triple[string, uint32, uint64]] {
	return new(collections.Range[collections.Triple[string, uint32, uint64]]).
		StartInclusive(collections.TripleSuperPrefix[string, uint32, uint64](v, types.OldestLiveVintage(cur))).
		EndInclusive(collections.Join3(v, cur, ^uint64(0)))
}

// dropStaleTotals deletes v's totals of vintages retired by month cur,
// reporting whether it deleted any.
func (k Keeper) dropStaleTotals(ctx context.Context, v string, cur uint32) (bool, error) {
	rng := new(collections.Range[collections.Triple[string, uint32, uint64]]).
		StartInclusive(collections.TriplePrefix[string, uint32, uint64](v)).
		EndExclusive(collections.TripleSuperPrefix[string, uint32, uint64](v, types.OldestLiveVintage(cur)))
	var stale []collections.Triple[string, uint32, uint64]
	if err := k.GwTotals.Walk(ctx, rng, func(key collections.Triple[string, uint32, uint64], _ math.Int) (bool, error) {
		stale = append(stale, key)
		return false, nil
	}); err != nil {
		return false, err
	}
	for _, key := range stale {
		if err := k.GwTotals.Remove(ctx, key); err != nil {
			return false, err
		}
	}
	return len(stale) > 0, nil
}

// addTotal adds delta to m[key], deleting it at zero; below zero is an
// invariant failure.
func addTotal(ctx context.Context, m collections.Map[collections.Triple[string, uint32, uint64], math.Int], key collections.Triple[string, uint32, uint64], delta math.Int) error {
	cur, err := m.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) {
		cur = math.ZeroInt()
	} else if err != nil {
		return err
	}
	next := cur.Add(delta)
	switch {
	case next.IsNegative():
		return types.ErrInvariant.Wrapf("groundworks total %s/%d/%d below zero", key.K1(), key.K2(), key.K3())
	case next.IsZero():
		return m.Remove(ctx, key)
	default:
		return m.Set(ctx, key, next)
	}
}

// addVoteTotals adds (sign 1) or removes (sign -1) a live vote's
// contribution, derth x percent per option, to its validator's totals of
// its vintage. Removing exactly what adding put there is the point: the same
// vote always contributes the same integers.
func (k Keeper) addVoteTotals(ctx context.Context, p types.GroundworksVote, sign int64, epoch uint64) error {
	if err := k.freshTotals(ctx, p.Validator, epoch); err != nil {
		return err
	}
	for _, w := range p.Splits {
		key := collections.Join3(p.Validator, p.Vintage, w.OptionId)
		if err := addTotal(ctx, k.GwTotals, key, p.Derth.MulRaw(int64(w.Percent)).MulRaw(sign)); err != nil {
			return err
		}
	}
	return nil
}

// validatorOptionWeights is v's Groundworks voter: trunc(rate_v x sum over
// v's live vintages m of T[v][m][o] x (book_scale / scale_m) / 100) per option,
// nothing when its totals are stale (a reset since).
//
// Deliberately not gated on v's status (audit C-8, decided: keep). Votes are
// private stake whose holders chose where Groundworks money goes; they
// keep that weight while their validator is jailed, unbonding or unbonded,
// as they keep their derth (and earn nothing meanwhile). Only an operator's
// self-bond is gated, counting at a Bonded validator alone (D7-L2): that is
// the operator's own power, which a validator out of the set does not hold.
func (k Keeper) validatorOptionWeights(ctx context.Context, v string, epoch uint64) ([]allocationtypes.OptionWeight, error) {
	e, err := k.GwEpoch.Get(ctx, v)
	if errors.Is(err, collections.ErrNotFound) || (err == nil && e != epoch) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	rate := k.epochRate(ctx, v)
	sums := map[uint64]math.Int{}
	var order []uint64
	err = k.GwTotals.Walk(ctx, liveTotalsRange(v, k.currentVintage(ctx)),
		func(key collections.Triple[string, uint32, uint64], t math.Int) (bool, error) {
			factor, err := k.vintageFactor(ctx, v, key.K2())
			if err != nil {
				return true, err
			}
			scaled := t.MulRaw(int64(factor))
			if cur, ok := sums[key.K3()]; ok {
				sums[key.K3()] = cur.Add(scaled)
			} else {
				sums[key.K3()] = scaled
				order = append(order, key.K3())
			}
			return false, nil
		})
	if err != nil {
		return nil, err
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })
	var ws []allocationtypes.OptionWeight
	for _, o := range order {
		// An option pruned since a vote named it takes nothing
		// (x/allocation skips it); the voter leaves it out (audit 7).
		if ok, err := k.gwOptionExists(ctx, o); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		w := rate.MulInt(sums[o]).QuoInt64(100).TruncateInt()
		if w.IsPositive() {
			ws = append(ws, allocationtypes.OptionWeight{OptionId: o, Weight: w})
		}
	}
	return ws, nil
}

// gwOptionExists reports whether Groundworks option id still exists (not
// pruned).
func (k Keeper) gwOptionExists(ctx context.Context, id uint64) (bool, error) {
	return k.allocation.Options.Has(ctx, collections.Join(uint32(allocationtypes.STREAM_ID_GROUNDWORKS), id))
}

// existingSplits is splits without the options pruned since (what an export
// writes: x/allocation's export drops them from its voters alike, audit 6
// D-L-A1; a vote naming one would rebuild totals naming it).
func (k Keeper) existingSplits(ctx context.Context, splits []allocationtypes.AllocationWeight) ([]allocationtypes.AllocationWeight, error) {
	var out []allocationtypes.AllocationWeight
	for _, w := range splits {
		ok, err := k.gwOptionExists(ctx, w.OptionId)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, w)
		}
	}
	return out, nil
}

// syncValidatorVoter re-files v's Groundworks voter from its totals at its
// epoch rate; stale totals (a reset since) are deleted and the voter cleared.
func (k Keeper) syncValidatorVoter(ctx context.Context, v string) error {
	return k.syncValidatorVoterWith(ctx, v, false)
}

// syncValidatorVoterWith is syncValidatorVoter; settled: the stream is
// already settled to the moment of the change (a lapse), so the voter is
// written without settling to the block time. Otherwise the stream is
// settled first, before the totals are read: nothing between the read and
// the write may move them (audit round 2, CD-1).
func (k Keeper) syncValidatorVoterWith(ctx context.Context, v string, settled bool) error {
	if !settled {
		if err := k.allocation.AdvanceIndex(ctx, allocationtypes.STREAM_ID_GROUNDWORKS); err != nil {
			return err
		}
	}
	valBz, err := k.valAddr(v)
	if err != nil {
		return err
	}
	epoch, err := k.gwEpoch(ctx)
	if err != nil {
		return err
	}
	if e, err := k.GwEpoch.Get(ctx, v); err == nil && e != epoch {
		if err := k.clearTotals(ctx, v); err != nil {
			return err
		}
		if err := k.GwEpoch.Remove(ctx, v); err != nil {
			return err
		}
	}
	// Totals of vintages retired since are dropped (the retirement sweep
	// does so too; a resync never counts them).
	cur := k.currentVintage(ctx)
	if _, err := k.dropStaleTotals(ctx, v, cur); err != nil {
		return err
	}
	// No live totals left (the last vote cancelled, or its vintage
	// retired): the validator leaves the Groundworks index, so nothing walks
	// or re-files it until a note votes there again.
	empty := true
	if err := k.GwTotals.Walk(ctx, liveTotalsRange(v, cur),
		func(collections.Triple[string, uint32, uint64], math.Int) (bool, error) {
			empty = false
			return true, nil
		}); err != nil {
		return err
	}
	if empty {
		if err := k.GwEpoch.Remove(ctx, v); err != nil {
			return err
		}
	}
	ws, err := k.validatorOptionWeights(ctx, v, epoch)
	if err != nil {
		return err
	}
	return k.allocation.SetWeightedVoterSettled(ctx, allocationtypes.STREAM_ID_GROUNDWORKS, types.ValidatorVoterKey(valBz), ws)
}

// resyncValidatorVoter is syncValidatorVoter in its own cache, for EndBlock:
// on failure v keeps its old weights until the next try.
func (k Keeper) resyncValidatorVoter(ctx context.Context, v string) {
	if err := k.guarded(ctx, func(cc context.Context) error { return k.syncValidatorVoter(cc, v) }); err != nil {
		k.failure(ctx, "reweigh_groundworks", v, err)
	}
}

// ReweighGroundworks re-files every validator's Groundworks voter at its
// epoch rate: one voter per validator with live votes, whatever the number
// of votes. Unbounded in validators, so the epoch end does not
// run it (the bounded book sweep re-files each voter, resyncBooks); for
// tests and tools. Never fails.
func (k Keeper) ReweighGroundworks(ctx context.Context) {
	var vals []string
	_ = k.GwEpoch.Walk(ctx, nil, func(v string, _ uint64) (bool, error) {
		vals = append(vals, v)
		return false, nil
	})
	for _, v := range vals {
		k.resyncValidatorVoter(ctx, v)
	}
}

// reweighSlashed: a slash lowers a validator's rate at once (its delegation
// lost tokens), so its votes must not keep voting at the pre-slash epoch
// rate until the next epoch. For each validator recorded this block (slashed,
// by the slash hook, which runs before the tokens move; the source and every
// destination of a slashed redelegation; both sides of a private
// redelegation, audit 7): the live rate becomes its epoch rate if lower,
// and only its votes re-weigh at it, each in its own cache. Rewards still
// reach votes at the daily epoch. Never fails: it runs in
// EndBlock.
func (k Keeper) reweighSlashed(ctx context.Context) {
	var vals []string
	_ = k.SlashedValidators.Walk(ctx, nil, func(v string) (bool, error) {
		vals = append(vals, v)
		return false, nil
	})
	for _, v := range vals {
		err := k.guarded(ctx, func(cc context.Context) error {
			// A validator with no book has no votes to re-weigh; writing
			// one here would only create an empty book (audit 6 C-L1).
			if has, err := k.Validators.Has(cc, v); err != nil || !has {
				return err
			}
			rate, err := k.Rate(cc, v)
			if err != nil {
				return err
			}
			vs, err := k.ValidatorState(cc, v)
			if err != nil {
				return err
			}
			// The live rate also counts the rewards accrued since the epoch
			// end (and the queue), which votes only take at the next
			// epoch: a slash may only lower the epoch rate, never raise it.
			if !vs.EpochRate.IsNil() && vs.EpochRate.IsPositive() && rate.GT(vs.EpochRate) {
				rate = vs.EpochRate
			}
			vs.EpochRate = rate
			return k.Validators.Set(cc, v, vs)
		})
		if err != nil {
			k.failure(ctx, "slash_rate", v, err)
		} else if _, err := k.GwEpoch.Get(ctx, v); err == nil {
			k.resyncValidatorVoter(ctx, v)
		}
		_ = k.SlashedValidators.Remove(ctx, v)
	}
}

// gwKey is a (validator, vintage, option) totals key as a comparable map
// key.
type gwKey struct {
	val     string
	vintage uint32
	option  uint64
}

// gwTotalsOf computes every validator's totals from the votes: per vintage,
// the sum of derth x percent over its votes that count in epoch in month
// cur. O(votes): for InitGenesis, the upgrade and the invariant only.
func (k Keeper) gwTotalsOf(ctx context.Context, epoch uint64, cur uint32) (map[gwKey]math.Int, error) {
	out := map[gwKey]math.Int{}
	err := k.GwVotes.Walk(ctx, nil, func(_ uint64, p types.GroundworksVote) (bool, error) {
		if !voteLive(p, epoch, cur) {
			return false, nil
		}
		for _, w := range p.Splits {
			key := gwKey{p.Validator, p.Vintage, w.OptionId}
			c := p.Derth.MulRaw(int64(w.Percent))
			if cur, ok := out[key]; ok {
				c = c.Add(cur)
			}
			out[key] = c
		}
		return false, nil
	})
	// Stored totals are never zero (addTotal deletes them): a vote all of
	// whose weight is still pending adds none.
	for key, c := range out {
		if c.IsZero() {
			delete(out, key)
		}
	}
	return out, err
}

// rebuildGwTotals writes the totals from the imported votes (InitGenesis;
// x/allocation, initialized first, already holds the voters).
func (k Keeper) rebuildGwTotals(ctx context.Context) error {
	epoch, err := k.gwEpoch(ctx)
	if err != nil {
		return err
	}
	totals, err := k.gwTotalsOf(ctx, epoch, k.currentVintage(ctx))
	if err != nil {
		return err
	}
	for key, t := range totals {
		if err := k.GwTotals.Set(ctx, collections.Join3(key.val, key.vintage, key.option), t); err != nil {
			return err
		}
		if err := k.GwEpoch.Set(ctx, key.val, epoch); err != nil {
			return err
		}
	}
	return nil
}

// assertGwTotals: every validator's stored totals of a live vintage (in
// the current epoch) equal the sum of its live votes' contributions.
// Totals of a vintage retired since are stale (counted as zero, deleted by
// the retirement sweep or the next resync).
func (k Keeper) assertGwTotals(ctx context.Context) error {
	epoch, err := k.gwEpoch(ctx)
	if err != nil {
		return err
	}
	cur := k.currentVintage(ctx)
	want, err := k.gwTotalsOf(ctx, epoch, cur)
	if err != nil {
		return err
	}
	seen := 0
	err = k.GwTotals.Walk(ctx, nil, func(key collections.Triple[string, uint32, uint64], t math.Int) (bool, error) {
		e, err := k.GwEpoch.Get(ctx, key.K1())
		if err != nil || e != epoch || !types.VintageLive(key.K2(), cur) {
			return false, nil // stale: counts as zero, deleted on next touch
		}
		w, ok := want[gwKey{key.K1(), key.K2(), key.K3()}]
		if !ok || !w.Equal(t) {
			return true, types.ErrInvariant.Wrapf("groundworks total %s/%d/%d is %s, votes give %s", key.K1(), key.K2(), key.K3(), t, w)
		}
		seen++
		return false, nil
	})
	if err != nil {
		return err
	}
	if seen != len(want) {
		return types.ErrInvariant.Wrapf("%d groundworks totals stored, votes give %d", seen, len(want))
	}
	return nil
}
