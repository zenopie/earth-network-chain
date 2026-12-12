package keeper

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	v1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"

	"github.com/earth-network/earth/x/shieldedstaking/types"
)

// Snapshots are O(1) (audit F2: walking every book, with a reward
// computation each, inside the deposit tx that activates voting let enough
// books make every such deposit run out of gas).
//
// A snapshot records the stake root and takes the next sequence number seq.
// A validator's derth supply as of the snapshot is recovered lazily, when a
// vote or the tally needs it, from supply checkpoints written copy-on-write:
// the first time a book's derth supply changes after snapshot seq was taken
// (Delegate, Undelegate, Redelegate on both books, a slash debt:
// checkpointSupply), the supply it had until then is
// stored under (validator, seq) unless an entry is there already. The
// supply snapshot s saw for v is then the entry (v, q) with the smallest
// q >= s.seq — the supply just before v's first change after s — or, with
// no such entry, v's current supply (it has not changed since s). Each
// change writes at most one entry, so a delegation pays O(1) for the
// snapshots it might affect, and a deposit pays O(1) whatever the book
// count. Entries no open snapshot can need (q below the oldest open
// snapshot's seq) are pruned, a bounded number a block.

// checkpointSupply must run before vs's derth supply changes: it records
// the supply open snapshots saw, if this is the book's first change since
// the latest snapshot. vs is updated; the caller stores it.
//
// A snapshot taken in block H sees the supply at the START of H (audit 4,
// I1): its stake roots are the ones recorded at the end of H-1, so a
// change earlier in H must not count. The snapshots in (checkpoint_seq,
// cur] were all taken after the book's last change, at height
// supply_height or later: those taken in that same block saw
// supply_at_block_start, later ones the current supply. Each group gets
// its checkpoint, under the highest seq in it, so snapshotSupply's
// "smallest q >= seq" finds the right one.
func (k Keeper) checkpointSupply(ctx context.Context, vs *types.ValidatorState) error {
	height := sdk.UnwrapSDKContext(ctx).BlockHeight()
	supply := vs.DerthSupply
	if supply.IsNil() {
		supply = math.ZeroInt()
	}
	curScale := normalizeScale(vs.Scale)
	blockStart := vs.SupplyAtBlockStart
	if blockStart.IsNil() {
		blockStart = math.ZeroInt()
	}
	blockStartScale := normalizeScale(vs.ScaleAtBlockStart)
	defer func() {
		if vs.SupplyHeight != height {
			vs.SupplyHeight, vs.SupplyAtBlockStart, vs.ScaleAtBlockStart = height, supply, curScale
		}
	}()
	cur, err := k.SnapshotSeq.Peek(ctx)
	if err != nil {
		return err
	}
	if cur == 0 || vs.CheckpointSeq >= cur {
		return nil
	}
	open, err := k.anyOpenSnapshot(ctx)
	if err != nil {
		return err
	}
	if open {
		// The highest seq in (checkpoint_seq, cur] taken in the block of the
		// book's last change. Seqs are taken in height order and every one in
		// the range at supply_height or later, so those of that block are the
		// range's first run: the walk stops at the first later snapshot
		// instead of reading every snapshot since the book last changed
		// (audit 5 L-ST1: unbounded work under a fixed gas price).
		lastAt := uint64(0)
		rng := new(collections.Range[collections.Pair[uint64, uint64]]).
			StartExclusive(collections.Join(vs.CheckpointSeq, ^uint64(0))).
			EndInclusive(collections.Join(cur, ^uint64(0)))
		if err := k.SnapshotsBySeq.Walk(ctx, rng, func(key collections.Pair[uint64, uint64]) (bool, error) {
			snap, err := k.Snapshots.Get(ctx, key.K2())
			if err != nil {
				return true, err
			}
			if snap.Height != vs.SupplyHeight {
				return true, nil
			}
			if key.K1() > lastAt {
				lastAt = key.K1()
			}
			return false, nil
		}); err != nil {
			return err
		}
		if lastAt > 0 {
			if err := k.putCheckpoint(ctx, vs.Validator, lastAt, blockStart, blockStartScale); err != nil {
				return err
			}
		}
		if lastAt < cur {
			if err := k.putCheckpoint(ctx, vs.Validator, cur, supply, curScale); err != nil {
				return err
			}
		}
	}
	vs.CheckpointSeq = cur
	return nil
}

// putCheckpoint stores (valoper, seq) -> (supply, scale) unless an entry is there.
func (k Keeper) putCheckpoint(ctx context.Context, valoper string, seq uint64, supply math.Int, scale uint64) error {
	key := collections.Join(valoper, seq)
	has, err := k.SupplyCheckpoints.Has(ctx, key)
	if err != nil || has {
		return err
	}
	if err := k.SupplyCheckpoints.Set(ctx, key, supply); err != nil {
		return err
	}
	if err := k.ScaleCheckpoints.Set(ctx, key, normalizeScale(scale)); err != nil {
		return err
	}
	return k.CheckpointsBySeq.Set(ctx, collections.Join(seq, valoper))
}

func (k Keeper) anyOpenSnapshot(ctx context.Context) (bool, error) {
	it, err := k.SnapshotsBySeq.Iterate(ctx, nil)
	if err != nil {
		return false, err
	}
	defer it.Close()
	return it.Valid(), nil
}

// snapshotSupplyScaled is valoper's derth supply and scale as of snap.
func (k Keeper) snapshotSupplyScaled(ctx context.Context, snap types.ProposalSnapshot, valoper string) (math.Int, uint64, error) {
	if snap.Seq == 0 {
		for _, vs := range snap.Validators {
			if vs.Validator == valoper {
				return vs.Supply, 1, nil
			}
		}
		return math.ZeroInt(), 1, nil
	}
	rng := collections.NewPrefixedPairRange[string, uint64](valoper).StartInclusive(snap.Seq)
	it, err := k.SupplyCheckpoints.Iterate(ctx, rng)
	if err != nil {
		return math.Int{}, 0, err
	}
	defer it.Close()
	if it.Valid() {
		key, err := it.Key()
		if err != nil {
			return math.Int{}, 0, err
		}
		sup, err := it.Value()
		if err != nil {
			return math.Int{}, 0, err
		}
		sc, err := k.ScaleCheckpoints.Get(ctx, key)
		if errors.Is(err, collections.ErrNotFound) {
			sc = 1
		} else if err != nil {
			return math.Int{}, 0, err
		}
		return sup, normalizeScale(sc), nil
	}
	// No change since the snapshot, except possibly earlier in its own block
	// (a change after it in that block would have checkpointed): then the
	// snapshot saw the supply and scale at the block's start.
	vs, err := k.Validators.Get(ctx, valoper)
	if errors.Is(err, collections.ErrNotFound) {
		return math.ZeroInt(), 1, nil
	} else if err != nil {
		return math.Int{}, 0, err
	}
	if vs.SupplyHeight == snap.Height && !vs.SupplyAtBlockStart.IsNil() {
		return vs.SupplyAtBlockStart, normalizeScale(vs.ScaleAtBlockStart), nil
	}
	return k.Supply(ctx, valoper), normalizeScale(vs.Scale), nil
}

// snapshotSupply is valoper's derth supply as of snap.
func (k Keeper) snapshotSupply(ctx context.Context, snap types.ProposalSnapshot, valoper string) (math.Int, error) {
	sup, _, err := k.snapshotSupplyScaled(ctx, snap, valoper)
	return sup, err
}

// SnapshotSupply is valoper's derth supply as of proposalID's snapshot.
func (k Keeper) SnapshotSupply(ctx context.Context, proposalID uint64, valoper string) (math.Int, error) {
	snap, err := k.Snapshots.Get(ctx, proposalID)
	if err != nil {
		return math.Int{}, err
	}
	return k.snapshotSupply(ctx, snap, valoper)
}

// snapshotProposal records proposalID's snapshot if it has entered voting.
func (k Keeper) snapshotProposal(ctx context.Context, proposalID uint64) error {
	if k.gov.k == nil {
		return nil
	}
	if ok, err := k.Snapshots.Has(ctx, proposalID); err != nil || ok {
		return err
	}
	prop, err := k.gov.k.Proposals.Get(ctx, proposalID)
	if err != nil {
		return err
	}
	if prop.Status != v1.StatusVotingPeriod || prop.VotingEndTime == nil {
		return nil
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	snap := types.ProposalSnapshot{ProposalId: proposalID, Height: sdkCtx.BlockHeight(), VotingEnd: prop.VotingEndTime.UnixNano(),
		Vintage: k.currentVintage(ctx)}
	// The latest recorded roots are the end of the last block only if that
	// block's recording succeeded. If it failed, the snapshot takes no roots
	// and no note votes on this proposal: roots of different blocks are
	// never paired. Not attacker-reachable; a failure is a store error
	// (audit 6 C-L4).
	stale, err := k.RootsStale.Has(ctx)
	if err != nil {
		return err
	}
	if !stale {
		if root, err := k.StakeLatestRoot.Get(ctx); err == nil {
			rec, err := k.StakeRoots.Get(ctx, root)
			if err != nil {
				return err
			}
			snap.Root, snap.TreeSize = root, rec.TreeSize
		} else if !errors.Is(err, collections.ErrNotFound) {
			return err
		}
		// The nullifier tree as of the end of the same block as the note
		// root (both recorded at EndBlock): a note in snap.Root is unspent at
		// the snapshot iff its nullifier is not under snap.NfRoot.
		if snap.NfRoot, snap.NfSize, err = k.latestNfRoot(ctx); err != nil {
			return err
		}
	}
	seq, err := k.SnapshotSeq.Next(ctx)
	if err != nil {
		return err
	}
	snap.Seq = seq + 1
	if err := k.Snapshots.Set(ctx, proposalID, snap); err != nil {
		return err
	}
	if err := k.SnapshotsBySeq.Set(ctx, collections.Join(snap.Seq, proposalID)); err != nil {
		return err
	}
	if err := k.SnapshotExpiry.Set(ctx, collections.Join(snap.VotingEnd, proposalID)); err != nil {
		return err
	}
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(types.EventTypeSnapshot,
		sdk.NewAttribute(types.AttributeKeyProposal, strconv.FormatUint(proposalID, 10)),
		sdk.NewAttribute(types.AttributeKeyRoot, fmt.Sprintf("%x", snap.Root)),
		sdk.NewAttribute(types.AttributeKeyNfRoot, fmt.Sprintf("%x", snap.NfRoot)),
		sdk.NewAttribute(types.AttributeKeyTreeSize, strconv.FormatUint(snap.TreeSize, 10)),
		sdk.NewAttribute(types.AttributeKeyNfSize, strconv.FormatUint(snap.NfSize, 10)),
	))
	return nil
}

// openSnapshotScaled returns proposalID's snapshot and valoper's derth supply
// and scale as of it, if the proposal is still open to stake votes.
func (k Keeper) openSnapshotScaled(ctx context.Context, proposalID uint64, valoper string) (types.ProposalSnapshot, math.Int, uint64, error) {
	snap, err := k.Snapshots.Get(ctx, proposalID)
	if errors.Is(err, collections.ErrNotFound) {
		return snap, math.Int{}, 0, types.ErrNoVoting.Wrapf("proposal %d has no stake-vote snapshot", proposalID)
	} else if err != nil {
		return snap, math.Int{}, 0, err
	}
	if sdk.UnwrapSDKContext(ctx).BlockTime().UnixNano() >= snap.VotingEnd {
		return snap, math.Int{}, 0, types.ErrNoVoting.Wrapf("voting on proposal %d has ended", proposalID)
	}
	// The snapshot outlives a proposal x/gov ended early (MsgCancelProposal
	// deletes it): no tally will run, so no vote is taken (audit C-7).
	if k.gov.k != nil {
		prop, err := k.gov.k.Proposals.Get(ctx, proposalID)
		if errors.Is(err, collections.ErrNotFound) {
			return snap, math.Int{}, 0, types.ErrNoVoting.Wrapf("proposal %d no longer exists", proposalID)
		} else if err != nil {
			return snap, math.Int{}, 0, err
		}
		if prop.Status != v1.StatusVotingPeriod {
			return snap, math.Int{}, 0, types.ErrNoVoting.Wrapf("proposal %d is not in its voting period", proposalID)
		}
	}
	if len(snap.Root) == 0 {
		return snap, math.Int{}, 0, types.ErrNoVoting.Wrap("the snapshot has no stake root (the tree was empty, or its roots were not recorded)")
	}
	supply, scale, err := k.snapshotSupplyScaled(ctx, snap, valoper)
	if err != nil {
		return snap, math.Int{}, 0, err
	}
	if !supply.IsPositive() {
		return snap, math.Int{}, 0, types.ErrNoVoting.Wrapf("%s had no derth when voting began", valoper)
	}
	return snap, supply, scale, nil
}

// openSnapshot returns proposalID's snapshot and valoper's derth supply as of it.
func (k Keeper) openSnapshot(ctx context.Context, proposalID uint64, valoper string) (types.ProposalSnapshot, math.Int, error) {
	snap, supply, _, err := k.openSnapshotScaled(ctx, proposalID, valoper)
	return snap, supply, err
}

// pruneCheckpoints deletes supply checkpoints no open snapshot can need:
// those with a seq below the oldest open snapshot's (all of them when none
// is open). Bounded per block.
func (k Keeper) pruneCheckpoints(ctx context.Context) error {
	limit := ^uint64(0)
	it, err := k.SnapshotsBySeq.Iterate(ctx, nil)
	if err != nil {
		return err
	}
	if it.Valid() {
		key, err := it.Key()
		if err != nil {
			it.Close()
			return err
		}
		limit = key.K1()
	}
	it.Close()
	var dead []collections.Pair[uint64, string]
	if err := k.CheckpointsBySeq.Walk(ctx, nil, func(key collections.Pair[uint64, string]) (bool, error) {
		if key.K1() >= limit || len(dead) >= types.CheckpointPruneLimit {
			return true, nil
		}
		dead = append(dead, key)
		return false, nil
	}); err != nil {
		return err
	}
	for _, key := range dead {
		ck := collections.Join(key.K2(), key.K1())
		if err := k.SupplyCheckpoints.Remove(ctx, ck); err != nil {
			return err
		}
		if err := k.ScaleCheckpoints.Remove(ctx, ck); err != nil {
			return err
		}
		if err := k.CheckpointsBySeq.Remove(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

// sweepSnapshots forgets proposals whose voting has ended: x/gov (whose
// EndBlocker runs before this one) has tallied them. Bounded per block; a
// long vote list is cleared over several blocks.
func (k Keeper) sweepSnapshots(ctx context.Context) {
	now := sdk.UnwrapSDKContext(ctx).BlockTime().UnixNano()
	var due []collections.Pair[int64, uint64]
	_ = k.SnapshotExpiry.Walk(ctx, nil, func(key collections.Pair[int64, uint64]) (bool, error) {
		if key.K1() > now || len(due) >= types.SnapshotSweepLimit {
			return true, nil
		}
		due = append(due, key)
		return false, nil
	})
	if err := k.guarded(ctx, k.pruneCheckpoints); err != nil {
		k.failure(ctx, "prune_checkpoints", "", err)
	}
	budget := 2_000
	for _, key := range due {
		id := key.K2()
		err := k.guarded(ctx, func(cc context.Context) error {
			// An expedited proposal that failed its quick vote goes on as a
			// regular one, with a later end: its stake votes go on with it.
			if extended, err := k.extendSnapshot(cc, key); err != nil || extended {
				return err
			}
			var votes []collections.Pair[uint64, []byte]
			err := k.Votes.Walk(cc, collections.NewPrefixedPairRange[uint64, []byte](id),
				func(vk collections.Pair[uint64, []byte], _ types.StakeVote) (bool, error) {
					votes = append(votes, vk)
					return len(votes) >= budget, nil
				})
			if err != nil {
				return err
			}
			for _, vk := range votes {
				if err := k.Votes.Remove(cc, vk); err != nil {
					return err
				}
			}
			budget -= len(votes)
			if budget <= 0 {
				return nil // more next block
			}
			var used []collections.Pair[uint64, []byte]
			if err := k.UsedVoteNullifiers.Walk(cc, collections.NewPrefixedPairRange[uint64, []byte](id),
				func(key collections.Pair[uint64, []byte]) (bool, error) {
					used = append(used, key)
					return len(used) >= budget, nil
				}); err != nil {
				return err
			}
			for _, key := range used {
				if err := k.UsedVoteNullifiers.Remove(cc, key); err != nil {
					return err
				}
			}
			budget -= len(used)
			if budget <= 0 {
				return nil // more next block
			}
			if err := k.Tallies.Clear(cc, collections.NewPrefixedPairRange[uint64, string](id)); err != nil {
				return err
			}
			snap, err := k.Snapshots.Get(cc, id)
			if err != nil {
				return err
			}
			if err := k.SnapshotsBySeq.Remove(cc, collections.Join(snap.Seq, id)); err != nil {
				return err
			}
			if err := k.Snapshots.Remove(cc, id); err != nil {
				return err
			}
			return k.SnapshotExpiry.Remove(cc, key)
		})
		if err != nil {
			k.failure(ctx, "sweep_snapshot", "", err)
		}
		if budget <= 0 {
			return
		}
	}
}

// extendSnapshot moves a snapshot's expiry to its proposal's new voting end
// when x/gov has extended voting (an expedited proposal converted to a
// regular one). Reports whether it did.
func (k Keeper) extendSnapshot(ctx context.Context, key collections.Pair[int64, uint64]) (bool, error) {
	if k.gov.k == nil {
		return false, nil
	}
	prop, err := k.gov.k.Proposals.Get(ctx, key.K2())
	if errors.Is(err, collections.ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if prop.Status != v1.StatusVotingPeriod || prop.VotingEndTime == nil || prop.VotingEndTime.UnixNano() <= key.K1() {
		return false, nil
	}
	snap, err := k.Snapshots.Get(ctx, key.K2())
	if err != nil {
		return false, err
	}
	snap.VotingEnd = prop.VotingEndTime.UnixNano()
	if err := k.Snapshots.Set(ctx, key.K2(), snap); err != nil {
		return false, err
	}
	if err := k.SnapshotExpiry.Remove(ctx, key); err != nil {
		return false, err
	}
	return true, k.SnapshotExpiry.Set(ctx, collections.Join(snap.VotingEnd, key.K2()))
}
