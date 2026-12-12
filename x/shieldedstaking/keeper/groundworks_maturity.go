package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	allocationtypes "github.com/earth-network/earth/x/allocation/types"
)

// maturesAt is when an exposure moved under key at moveTime may count: the
// first second its label could clear (moveTime < ClearBefore, under the
// label window as it stands now), and not before its move's x/staking entry
// completes: an entry merged into a later one (mergeOldEntries) stays
// slashable past the label window, and a debt row it takes then must still
// cut the exposure before it counts.
func (k Keeper) maturesAt(ctx context.Context, key []byte, moveTime uint64) (int64, error) {
	w, err := k.labelWindow(ctx)
	if err != nil {
		return 0, err
	}
	t := moveTime + w + 1
	if t < moveTime || t > uint64(1<<62) {
		return 1 << 62, nil
	}
	at := int64(t)
	mv, err := k.Moves.Get(ctx, key)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return 0, err
	}
	if err == nil && mv.Completion > 0 {
		if c := mv.Completion/1_000_000_000 + 1; c > at {
			at = c
		}
	}
	return at, nil
}

// exposureWorth is what exposed derth moved under key is worth now: the
// slash debt row's retained derth if the move was slashed, else all of it.
func (k Keeper) exposureWorth(ctx context.Context, key []byte, exposed math.Int) (math.Int, error) {
	r, err := k.DebtRetained.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) {
		return exposed, nil
	} else if err != nil {
		return math.Int{}, err
	}
	return math.MinInt(exposed, math.NewIntFromUint64(r)), nil
}

// maturesPerBlock bounds matureVotes' work in one block; the rest waits a
// block (each is a few writes and a voter re-filed).
const maturesPerBlock = 200

// matureVotes adds every due pending exposure to its vote (BeginBlock,
// after the slash watch settles, so a debt row written this block is seen):
// at what the debt tree says it is worth, the vote's validator's totals and
// voter updated. A window grown since the vote was cast (unbonding_time
// raised) is waited out (re-queued). Each in its own cache: one that fails
// is retried a day later and never halts the block.
func (k Keeper) matureVotes(ctx context.Context) {
	now := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
	var due []collections.Pair[int64, uint64]
	it, err := k.GwMatures.Iterate(ctx, new(collections.Range[collections.Pair[int64, uint64]]).
		EndExclusive(collections.Join(now+1, uint64(0))))
	if err != nil {
		k.failure(ctx, "mature_groundworks", "", err)
		return
	}
	for ; it.Valid() && len(due) < maturesPerBlock; it.Next() {
		key, err := it.Key()
		if err != nil {
			break
		}
		due = append(due, key)
	}
	it.Close()
	for _, key := range due {
		err := k.guarded(ctx, func(cc context.Context) error { return k.matureVote(cc, key) })
		if err != nil {
			k.failure(ctx, "mature_groundworks", "", err)
			_ = k.guarded(ctx, func(cc context.Context) error {
				v, err := k.GwVotes.Get(cc, key.K2())
				if err != nil {
					return k.GwMatures.Remove(cc, key)
				}
				if err := k.GwMatures.Remove(cc, key); err != nil {
					return err
				}
				v.MaturesAt = now + 86400
				return k.setVote(cc, v)
			})
		}
	}
}

// matureVote counts vote key.K2()'s pending exposure (due at key.K1()).
func (k Keeper) matureVote(ctx context.Context, key collections.Pair[int64, uint64]) error {
	v, err := k.GwVotes.Get(ctx, key.K2())
	if errors.Is(err, collections.ErrNotFound) {
		return k.GwMatures.Remove(ctx, key)
	} else if err != nil {
		return err
	}
	if !hasPending(v) || v.MaturesAt != key.K1() {
		return k.GwMatures.Remove(ctx, key)
	}
	at, err := k.maturesAt(ctx, v.PendingKey, v.PendingMoveTime)
	if err != nil {
		return err
	}
	if sdk.UnwrapSDKContext(ctx).BlockTime().Unix() < at {
		// The window grew, or the move's entry completes later (merged): wait it out.
		if err := k.GwMatures.Remove(ctx, key); err != nil {
			return err
		}
		v.MaturesAt = at
		return k.setVote(ctx, v)
	}
	worth, err := k.exposureWorth(ctx, v.PendingKey, v.Pending)
	if err != nil {
		return err
	}
	if err := k.allocation.AdvanceIndex(ctx, allocationtypes.STREAM_ID_GROUNDWORKS); err != nil {
		return err
	}
	epoch, err := k.gwEpoch(ctx)
	if err != nil {
		return err
	}
	live := voteLive(v, epoch, k.currentVintage(ctx))
	if live {
		if err := k.addVoteTotals(ctx, v, -1, epoch); err != nil {
			return err
		}
	}
	if err := k.GwMatures.Remove(ctx, key); err != nil {
		return err
	}
	v.Derth = v.Derth.Add(worth)
	v.Pending, v.PendingKey, v.PendingMoveTime, v.MaturesAt = math.ZeroInt(), nil, 0, 0
	if v.Derth.IsZero() {
		// A slash cut it to nothing: the vote weighs nothing, and goes.
		if err := k.removeVote(ctx, v); err != nil {
			return err
		}
		if live {
			if err := k.syncValidatorVoter(ctx, v.Validator); err != nil {
				return err
			}
		}
		k.voteEvent(ctx, "cancelled", v)
		return nil
	}
	if live {
		if err := k.addVoteTotals(ctx, v, 1, epoch); err != nil {
			return err
		}
	}
	if err := k.setVote(ctx, v); err != nil {
		return err
	}
	if live {
		if err := k.syncValidatorVoter(ctx, v.Validator); err != nil {
			return err
		}
	}
	k.voteEvent(ctx, "matured", v)
	return nil
}
