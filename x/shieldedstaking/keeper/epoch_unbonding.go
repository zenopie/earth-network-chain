package keeper

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/earth-network/earth/x/shieldedstaking/types"
)

// unbondingEntriesFull reports whether the module's unbonding delegation to
// val already holds x/staking's max_entries entries, so another undelegation
// would be refused.
func (k Keeper) unbondingEntriesFull(ctx context.Context, val sdk.ValAddress) (bool, error) {
	maxEntries, err := k.staking.MaxEntries(ctx)
	if err != nil {
		return false, err
	}
	ubd, err := k.staking.GetUnbondingDelegation(ctx, k.modAddr, val)
	if errors.Is(err, stakingtypes.ErrNoUnbondingDelegation) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return uint32(len(ubd.Entries)) >= maxEntries, nil
}

// pendingRecords is v's PENDING records, in epoch order.
func (k Keeper) pendingRecords(ctx context.Context, valoper string) ([]types.UnbondRecord, error) {
	return k.pendingRecordsUpTo(ctx, valoper, ^uint64(0))
}

// pendingRecordsUpTo is v's PENDING records of epochs up to maxEpoch.
func (k Keeper) pendingRecordsUpTo(ctx context.Context, valoper string, maxEpoch uint64) ([]types.UnbondRecord, error) {
	var out []types.UnbondRecord
	err := k.PendingRecords.Walk(ctx, collections.NewPrefixedPairRange[string, uint64](valoper),
		func(key collections.Pair[string, uint64]) (bool, error) {
			if key.K2() > maxEpoch {
				return true, nil
			}
			r, err := k.UnbondRecords.Get(ctx, key)
			if err != nil {
				return true, err
			}
			out = append(out, r)
			return false, nil
		})
	return out, err
}

// orphanUnbonding undelegates shares that back no derth and no record (a
// book left with a delegation and no derth; audit F5) into an orphan record: requested and outstanding zero, so no
// payout is queued against it; sweepOrphanRecords sends its payout to the community
// pool once it matures. Skipped (left for a later epoch) if v already has a
// record for maxEpoch.
func (k Keeper) orphanUnbonding(ctx context.Context, valoper string, maxEpoch uint64, val sdk.ValAddress, shares math.LegacyDec) error {
	key := collections.Join(valoper, maxEpoch)
	if ok, err := k.UnbondRecords.Has(ctx, key); err != nil || ok {
		return err
	}
	completion, returned, err := k.staking.Undelegate(ctx, k.modAddr, val, shares)
	if err != nil {
		return err
	}
	r := types.UnbondRecord{
		Validator: valoper, Epoch: maxEpoch, Status: types.UNBOND_STATUS_UNBONDING,
		Requested: math.ZeroInt(), Target: math.ZeroInt(), Undelegated: returned,
		Payout: math.ZeroInt(), Outstanding: math.ZeroInt(), Paid: math.ZeroInt(),
		CreationHeight: sdk.UnwrapSDKContext(ctx).BlockHeight(), CompletionTime: completion.UnixNano(),
	}
	if err := k.UnbondRecords.Set(ctx, key, r); err != nil {
		return err
	}
	if err := k.OrphanRecords.Set(ctx, key); err != nil {
		return err
	}
	return k.MaturityQueue.Set(ctx, collections.Join3(r.CompletionTime, valoper, maxEpoch))
}

// hasOrphanRecords reads the orphan index, never v's whole record list (which
// grows with every matured record whose payouts are not all made: audit 3 D).
func (k Keeper) hasOrphanRecords(ctx context.Context, valoper string) (bool, error) {
	found := false
	err := k.OrphanRecords.Walk(ctx, collections.NewPrefixedPairRange[string, uint64](valoper),
		func(collections.Pair[string, uint64]) (bool, error) {
			found = true
			return true, nil
		})
	return found, err
}

// sweepOrphanRecords sends the payout of v's matured orphan records (no note
// was ever minted against them) to the community pool, and forgets them.
// It walks only the orphan index (one orphan per epoch at most, each gone
// once matured), not v's records.
func (k Keeper) sweepOrphanRecords(ctx context.Context, valoper string) error {
	var done []types.UnbondRecord
	if err := k.OrphanRecords.Walk(ctx, collections.NewPrefixedPairRange[string, uint64](valoper),
		func(key collections.Pair[string, uint64]) (bool, error) {
			r, err := k.UnbondRecords.Get(ctx, key)
			if err != nil {
				return true, err
			}
			if r.Status == types.UNBOND_STATUS_MATURED {
				done = append(done, r)
			}
			return false, nil
		}); err != nil {
		return err
	}
	for _, r := range done {
		if amt := r.Payout.Sub(r.Paid); amt.IsPositive() {
			if err := k.distr.FundCommunityPool(ctx, sdk.NewCoins(sdk.NewCoin(types.BondDenom, amt)), k.modAddr); err != nil {
				return err
			}
			sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeOrphan,
				sdk.NewAttribute(types.AttributeKeyValidator, valoper),
				sdk.NewAttribute(types.AttributeKeyAmount, amt.String()),
			))
		}
		if err := k.UnbondRecords.Remove(ctx, collections.Join(r.Validator, r.Epoch)); err != nil {
			return err
		}
		if err := k.OrphanRecords.Remove(ctx, collections.Join(r.Validator, r.Epoch)); err != nil {
			return err
		}
	}
	return nil
}

// share splits total across records pro rata by weight; the last takes the
// remainder, so the parts sum to total exactly.
func share(total math.Int, weights []math.Int) []math.Int {
	sum := math.ZeroInt()
	for _, w := range weights {
		sum = sum.Add(w)
	}
	out := make([]math.Int, len(weights))
	left := total
	for i, w := range weights {
		if i == len(weights)-1 || !sum.IsPositive() {
			out[i] = left
			left = math.ZeroInt()
			continue
		}
		out[i] = total.Mul(w).Quo(sum)
		left = left.Sub(out[i])
	}
	return out
}

func targets(records []types.UnbondRecord) []math.Int {
	w := make([]math.Int, len(records))
	for i, r := range records {
		w[i] = r.Target
	}
	return w
}

// startUnbonding records one SDK undelegation against the records it serves.
func (k Keeper) startUnbonding(ctx context.Context, records []types.UnbondRecord, returned math.Int, height int64, completion time.Time) error {
	parts := share(returned, targets(records))
	for i, r := range records {
		key := collections.Join(r.Validator, r.Epoch)
		r.Status = types.UNBOND_STATUS_UNBONDING
		r.Undelegated = parts[i]
		r.CreationHeight = height
		r.CompletionTime = completion.UnixNano()
		if err := k.UnbondRecords.Set(ctx, key, r); err != nil {
			return err
		}
		if err := k.PendingRecords.Remove(ctx, key); err != nil {
			return err
		}
		if err := k.MaturityQueue.Set(ctx, collections.Join3(r.CompletionTime, r.Validator, r.Epoch)); err != nil {
			return err
		}
	}
	return nil
}

// matureFromQueue settles records with no bonded stake behind them out of the
// validator's queued ERTH. Their payouts are minted from the next block.
func (k Keeper) matureFromQueue(ctx context.Context, records []types.UnbondRecord, paid math.Int) error {
	parts := share(paid, targets(records))
	for i, r := range records {
		key := collections.Join(r.Validator, r.Epoch)
		r.Status = types.UNBOND_STATUS_MATURED
		r.Payout = parts[i]
		r.CreationHeight = sdk.UnwrapSDKContext(ctx).BlockHeight()
		if err := k.UnbondRecords.Set(ctx, key, r); err != nil {
			return err
		}
		if err := k.PendingRecords.Remove(ctx, key); err != nil {
			return err
		}
		if err := k.markMatured(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

// matureRecords reads the SDK entries completing in this block. It must run
// before x/staking's EndBlocker, which pays and deletes them: the module's
// balance then rises by exactly the sum of the payouts recorded here.
//
// Records sharing an entry (same validator and creation height: SDK entries
// merge) split its balance pro rata by what each undelegated.
func (k Keeper) matureRecords(ctx context.Context) {
	now := sdk.UnwrapSDKContext(ctx).BlockTime().UnixNano()
	type group struct {
		valoper string
		height  int64
		keys    []collections.Pair[string, uint64]
		queued  []collections.Triple[int64, string, uint64]
	}
	var groups []*group
	var dangling []collections.Triple[int64, string, uint64]
	idx := map[string]*group{}
	_ = k.MaturityQueue.Walk(ctx, nil, func(key collections.Triple[int64, string, uint64]) (bool, error) {
		if key.K1() > now {
			return true, nil
		}
		r, err := k.UnbondRecords.Get(ctx, collections.Join(key.K2(), key.K3()))
		if errors.Is(err, collections.ErrNotFound) {
			dangling = append(dangling, key)
			return false, nil
		} else if err != nil {
			return false, nil
		}
		id := fmt.Sprintf("%s/%d", r.Validator, r.CreationHeight)
		g, ok := idx[id]
		if !ok {
			g = &group{valoper: r.Validator, height: r.CreationHeight}
			idx[id] = g
			groups = append(groups, g)
		}
		g.keys = append(g.keys, collections.Join(key.K2(), key.K3()))
		g.queued = append(g.queued, key)
		return false, nil
	})
	// A queue entry with no record (only a prior store inconsistency makes
	// one) is dropped and reported, not re-read every block (audit C-4).
	for _, key := range dangling {
		_ = k.guarded(ctx, func(cc context.Context) error { return k.MaturityQueue.Remove(cc, key) })
		k.failure(ctx, "mature", key.K2(), fmt.Errorf("maturity queue entry %d has no unbond record; dropped", key.K3()))
	}
	for _, g := range groups {
		err := k.guarded(ctx, func(cc context.Context) error {
			if err := k.matureGroup(cc, g.valoper, g.height, g.keys); err != nil {
				return err
			}
			for _, key := range g.queued {
				if err := k.MaturityQueue.Remove(cc, key); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			// Left queued. Only a store failure gets here; the retry reads the
			// entry after x/staking paid it and records a payout of zero, which
			// AssertInvariants then reports as a surplus.
			k.failure(ctx, "mature", g.valoper, err)
		}
	}
}

func (k Keeper) matureGroup(ctx context.Context, valoper string, height int64, keys []collections.Pair[string, uint64]) error {
	val, err := k.valAddr(valoper)
	if err != nil {
		return err
	}
	now := sdk.UnwrapSDKContext(ctx).BlockTime()
	balance := math.ZeroInt()
	if ubd, err := k.staking.GetUnbondingDelegation(ctx, k.modAddr, val); err == nil {
		for _, e := range ubd.Entries {
			if e.CreationHeight == height && e.IsMature(now) {
				balance = balance.Add(e.Balance)
			}
		}
	} else if !errors.Is(err, stakingtypes.ErrNoUnbondingDelegation) {
		return err
	}
	records := make([]types.UnbondRecord, len(keys))
	weights := make([]math.Int, len(keys))
	for i, key := range keys {
		r, err := k.UnbondRecords.Get(ctx, key)
		if err != nil {
			return err
		}
		records[i], weights[i] = r, r.Undelegated
	}
	parts := share(balance, weights)
	for i, r := range records {
		r.Status = types.UNBOND_STATUS_MATURED
		r.Payout = parts[i]
		if err := k.UnbondRecords.Set(ctx, keys[i], r); err != nil {
			return err
		}
		if err := k.markMatured(ctx, r); err != nil {
			return err
		}
		sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeMatured,
			sdk.NewAttribute(types.AttributeKeyValidator, r.Validator),
			sdk.NewAttribute(types.AttributeKeyEpoch, strconv.FormatUint(r.Epoch, 10)),
			sdk.NewAttribute(types.AttributeKeyValue, r.Requested.String()),
			sdk.NewAttribute(types.AttributeKeyPayout, r.Payout.String()),
		))
	}
	return nil
}
