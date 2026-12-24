package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/earth-network/earth/x/shieldedstaking/types"
	"github.com/earth-network/earth/zk/privacy"
)

// InitGenesis loads the books. It runs after bank, staking and shielded, and
// checks the books against them.
func (k Keeper) InitGenesis(ctx context.Context, gs types.GenesisState) error {
	// Validate first: what follows reads the amounts (a nil Requested would
	// panic InitChain rather than refuse the file; audit 5 L-ST2).
	if err := gs.Validate(); err != nil {
		return err
	}
	if err := k.checkGenesisValidators(ctx, gs); err != nil {
		return err
	}
	if err := k.checkUnbondingEntries(ctx, gs.Params); err != nil {
		return err
	}
	// The moves before x/staking's redelegations are checked against them.
	if err := k.initMoves(ctx, gs); err != nil {
		return err
	}
	if err := k.checkGenesisDelegations(ctx, gs); err != nil {
		return err
	}
	if err := k.checkModuleWithdrawAddr(ctx); err != nil {
		return err
	}
	if err := k.Params.Set(ctx, gs.Params); err != nil {
		return err
	}
	epoch := gs.Epoch
	if epoch == nil {
		now := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
		epoch = &types.Epoch{Number: 1, StartTime: now, EndTime: now + int64(gs.Params.EpochSeconds)}
	}
	if err := k.Epoch.Set(ctx, *epoch); err != nil {
		return err
	}
	for _, v := range gs.Validators {
		if err := k.Validators.Set(ctx, v.Validator, v); err != nil {
			return err
		}
	}
	// Stake vintages: a new chain's base vintage (the unsuffixed denom's)
	// is its genesis month.
	base := gs.BaseVintage
	if base == 0 {
		base = k.currentVintage(ctx)
	}
	if err := k.BaseVintage.Set(ctx, base); err != nil {
		return err
	}
	for _, vs := range gs.VintageSupplies {
		if _, err := k.valAddr(vs.Validator); err != nil {
			return fmt.Errorf("genesis vintage supply: %w", err)
		}
		if !isValidScale(vs.Scale) {
			return fmt.Errorf("genesis vintage supply %s/%d: invalid scale %d", vs.Validator, vs.Vintage, vs.Scale)
		}
		if vs.Supply.IsPositive() {
			if err := k.VintageSupplies.Set(ctx, collections.Join(vs.Validator, vs.Vintage), vs.Supply); err != nil {
				return err
			}
		}
		if err := k.VintageScales.Set(ctx, collections.Join(vs.Validator, vs.Vintage), normalizeScale(vs.Scale)); err != nil {
			return err
		}
	}
	held := map[uint64]bool{}
	for _, rv := range gs.RetiredVintages {
		if _, err := k.valAddr(rv.Validator); err != nil {
			return fmt.Errorf("genesis retired vintage: %w", err)
		}
		if err := k.RetiredVintages.Set(ctx, collections.Join(rv.Validator, rv.Vintage), rv); err != nil {
			return err
		}
		if rv.RemainingValue.IsPositive() {
			held[rv.PayoutId] = true
		}
	}
	for _, r := range gs.UnbondRecords {
		key := collections.Join(r.Validator, r.Epoch)
		if err := k.UnbondRecords.Set(ctx, key, r); err != nil {
			return err
		}
		if r.Requested.IsZero() {
			if err := k.OrphanRecords.Set(ctx, key); err != nil {
				return err
			}
		}
		switch r.Status {
		case types.UNBOND_STATUS_PENDING:
			if err := k.PendingRecords.Set(ctx, key); err != nil {
				return err
			}
		case types.UNBOND_STATUS_UNBONDING:
			if err := k.MaturityQueue.Set(ctx, collections.Join3(r.CompletionTime, r.Validator, r.Epoch)); err != nil {
				return err
			}
		}
	}
	// Payouts: untried ones under their record (a MATURED record with any is
	// marked for the sweep), failed ones under their retry time.
	for _, p := range gs.UnbondPayouts {
		if err := k.UnbondPayouts.Set(ctx, p.Id, p); err != nil {
			return err
		}
		if held[p.Id] {
			continue // a retired vintage's: queued nowhere
		}
		if p.RetryAt > 0 {
			if err := k.PayoutRetries.Set(ctx, collections.Join(p.RetryAt, p.Id)); err != nil {
				return err
			}
			continue
		}
		if err := k.PayoutsByRecord.Set(ctx, collections.Join3(p.Validator, p.Epoch, p.Id)); err != nil {
			return err
		}
		r, err := k.UnbondRecords.Get(ctx, collections.Join(p.Validator, p.Epoch))
		if err != nil {
			return err
		}
		if r.Status == types.UNBOND_STATUS_MATURED {
			if err := k.MaturedRecords.Set(ctx, collections.Join(p.Validator, p.Epoch)); err != nil {
				return err
			}
		}
	}
	if err := k.UnbondPayoutSeq.Set(ctx, gs.NextUnbondPayoutId); err != nil {
		return err
	}
	for _, v := range gs.Positions {
		if err := k.setVote(ctx, v); err != nil {
			return err
		}
	}
	if err := k.GwVoteSeq.Set(ctx, gs.NextPositionId); err != nil {
		return err
	}
	if err := k.rebuildGwTotals(ctx); err != nil {
		return err
	}
	if err := k.SnapshotSeq.Set(ctx, gs.SnapshotSeq); err != nil {
		return err
	}
	for _, c := range gs.SupplyCheckpoints {
		if !isValidScale(c.Scale) {
			return fmt.Errorf("genesis supply checkpoint %s/%d: invalid scale %d", c.Validator, c.Seq, c.Scale)
		}
		ck := collections.Join(c.Validator, c.Seq)
		if err := k.SupplyCheckpoints.Set(ctx, ck, c.Supply); err != nil {
			return err
		}
		if err := k.ScaleCheckpoints.Set(ctx, ck, normalizeScale(c.Scale)); err != nil {
			return err
		}
		if err := k.CheckpointsBySeq.Set(ctx, collections.Join(c.Seq, c.Validator)); err != nil {
			return err
		}
	}
	if gs.EpochSweep != nil {
		if err := k.EpochSweep.Set(ctx, *gs.EpochSweep); err != nil {
			return err
		}
	}
	// An open snapshot's height is compared with the new chain's heights, so
	// it must be below the
	// chain's first height: a zero-height export shifts it below 1
	// (ResetHeightsForZeroHeight), and an export relaunched at
	// initial_height = export height + 1 has it below already. A snapshot at
	// or above the initial height would sort with the new chain's heights
	// (audit 4, I2).
	// (InitChain's context carries the initial height when it is above 1,
	// and 0 for a chain starting at 1.)
	initialHeight := sdk.UnwrapSDKContext(ctx).BlockHeight()
	if initialHeight < 1 {
		initialHeight = 1
	}
	for _, s := range gs.Snapshots {
		if s.Height >= initialHeight {
			return fmt.Errorf("snapshot %d: height %d is not below the initial height %d (export for zero height, or relaunch past it)",
				s.ProposalId, s.Height, initialHeight)
		}
	}
	for _, s := range gs.Snapshots {
		if err := k.Snapshots.Set(ctx, s.ProposalId, s); err != nil {
			return err
		}
		if err := k.SnapshotExpiry.Set(ctx, collections.Join(s.VotingEnd, s.ProposalId)); err != nil {
			return err
		}
		if s.Seq > 0 {
			if err := k.SnapshotsBySeq.Set(ctx, collections.Join(s.Seq, s.ProposalId)); err != nil {
				return err
			}
		}
	}
	for _, v := range gs.Votes {
		if err := k.putVote(ctx, v); err != nil {
			return err
		}
	}
	if err := k.initStakeTree(ctx, gs); err != nil {
		return err
	}
	retiring := map[string]bool{}
	for _, r := range gs.RetiringEscrows {
		if err := k.RetiringEscrows.Set(ctx, collections.Join(r.ReleaseAt, r.Validator)); err != nil {
			return err
		}
		retiring[string(r.Validator)] = true
	}
	if err := k.initGenesisEscrows(ctx, retiring); err != nil {
		return err
	}
	// Removed validators whose escrow release failed: x/staking no longer
	// lists them, so their escrows are recorded again here, for the epoch
	// end's retry (retryEscrowReleases) to find.
	for _, v := range gs.PendingReleases {
		if err := k.RewardEscrows.Set(ctx, types.RewardEscrowAddress(v), v); err != nil {
			return err
		}
		if err := k.PendingReleases.Set(ctx, v); err != nil {
			return err
		}
	}
	return k.AssertInvariants(ctx)
}

// ExportGenesis exports the books.
func (k Keeper) ExportGenesis(ctx context.Context) (*types.GenesisState, error) {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	gs := &types.GenesisState{Params: params}
	if e, err := k.Epoch.Get(ctx); err == nil {
		gs.Epoch = &e
	} else if !errors.Is(err, collections.ErrNotFound) {
		return nil, err
	}
	if err := k.Validators.Walk(ctx, nil, func(_ string, v types.ValidatorState) (bool, error) {
		gs.Validators = append(gs.Validators, v)
		return false, nil
	}); err != nil {
		return nil, err
	}
	if err := k.UnbondRecords.Walk(ctx, nil, func(_ collections.Pair[string, uint64], r types.UnbondRecord) (bool, error) {
		gs.UnbondRecords = append(gs.UnbondRecords, r)
		return false, nil
	}); err != nil {
		return nil, err
	}
	if err := k.UnbondPayouts.Walk(ctx, nil, func(_ uint64, p types.UnbondPayout) (bool, error) {
		gs.UnbondPayouts = append(gs.UnbondPayouts, p)
		return false, nil
	}); err != nil {
		return nil, err
	}
	if gs.NextUnbondPayoutId, err = k.UnbondPayoutSeq.Peek(ctx); err != nil {
		return nil, err
	}
	if err := k.GwVotes.Walk(ctx, nil, func(_ uint64, v types.GroundworksVote) (bool, error) {
		// A split naming an option pruned since loses it (audit 7, as
		// x/allocation's export drops it from its voters); a vote left with
		// nothing is no vote.
		kept, err := k.existingSplits(ctx, v.Splits)
		if err != nil {
			return true, err
		}
		if len(kept) == 0 {
			return false, nil
		}
		v.Splits = kept
		gs.Positions = append(gs.Positions, v)
		return false, nil
	}); err != nil {
		return nil, err
	}
	if gs.NextPositionId, err = k.GwVoteSeq.Peek(ctx); err != nil {
		return nil, err
	}
	if gs.SnapshotSeq, err = k.SnapshotSeq.Peek(ctx); err != nil {
		return nil, err
	}
	if err := k.SupplyCheckpoints.Walk(ctx, nil, func(key collections.Pair[string, uint64], supply math.Int) (bool, error) {
		sc, err := k.ScaleCheckpoints.Get(ctx, key)
		if errors.Is(err, collections.ErrNotFound) {
			sc = 1
		} else if err != nil {
			return true, err
		}
		gs.SupplyCheckpoints = append(gs.SupplyCheckpoints, types.SupplyCheckpoint{
			Validator: key.K1(), Seq: key.K2(), Supply: supply, Scale: normalizeScale(sc),
		})
		return false, nil
	}); err != nil {
		return nil, err
	}
	if sweep, err := k.EpochSweep.Get(ctx); err == nil {
		if sweep.Active {
			gs.EpochSweep = &sweep
		}
	} else if !errors.Is(err, collections.ErrNotFound) {
		return nil, err
	}
	if err := k.Snapshots.Walk(ctx, nil, func(_ uint64, s types.ProposalSnapshot) (bool, error) {
		gs.Snapshots = append(gs.Snapshots, s)
		return false, nil
	}); err != nil {
		return nil, err
	}
	if err := k.Votes.Walk(ctx, nil, func(_ collections.Pair[uint64, []byte], v types.StakeVote) (bool, error) {
		gs.Votes = append(gs.Votes, v)
		return false, nil
	}); err != nil {
		return nil, err
	}
	t, err := k.stakeTree(ctx)
	if err != nil {
		return nil, err
	}
	for i := uint64(0); i < t.Size(); i++ {
		l, err := t.Leaf(i)
		if err != nil {
			return nil, err
		}
		gs.StakeCommitments = append(gs.StakeCommitments, privacy.FieldBytes(l))
	}
	// Nullifiers in insertion order (leaf 1, 2, ...): InitGenesis re-inserts
	// them so, rebuilding the same tree.
	if err := k.StakeNfValues.Walk(ctx, nil, func(_ uint64, nf []byte) (bool, error) {
		gs.StakeNullifiers = append(gs.StakeNullifiers, nf)
		return false, nil
	}); err != nil {
		return nil, err
	}
	// Roots oldest first, the latest last (InitGenesis makes the last one
	// the latest).
	latest, err := k.StakeLatestRoot.Get(ctx)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return nil, err
	}
	var last *types.StakeRoot
	if err := k.StakeRootsByTime.Walk(ctx, nil, func(key collections.Pair[int64, []byte]) (bool, error) {
		r, err := k.StakeRoots.Get(ctx, key.K2())
		if err != nil {
			return true, err
		}
		if bytes.Equal(r.Root, latest) {
			last = &r
			return false, nil
		}
		gs.StakeRoots = append(gs.StakeRoots, r)
		return false, nil
	}); err != nil {
		return nil, err
	}
	if last != nil {
		gs.StakeRoots = append(gs.StakeRoots, *last)
	}
	if err := k.PendingReleases.Walk(ctx, nil, func(v []byte) (bool, error) {
		gs.PendingReleases = append(gs.PendingReleases, v)
		return false, nil
	}); err != nil {
		return nil, err
	}
	if err := k.RetiringEscrows.Walk(ctx, nil, func(key collections.Pair[int64, []byte]) (bool, error) {
		gs.RetiringEscrows = append(gs.RetiringEscrows, types.RetiringEscrow{ReleaseAt: key.K1(), Validator: key.K2()})
		return false, nil
	}); err != nil {
		return nil, err
	}
	// Moves still open to slashing, the debt rows in insertion order (each
	// with its latest retained), and the longest unbonding_time seen.
	if err := k.Moves.Walk(ctx, nil, func(_ []byte, mv types.Move) (bool, error) {
		gs.Moves = append(gs.Moves, mv)
		return false, nil
	}); err != nil {
		return nil, err
	}
	if gs.DebtRows, err = k.DebtRows(ctx, 0, ^uint64(0)); err != nil {
		return nil, err
	}
	if m, err := k.MaxUnbonding.Get(ctx); err == nil {
		gs.MaxUnbondingSeconds = m
	} else if !errors.Is(err, collections.ErrNotFound) {
		return nil, err
	}
	if m, err := k.MaxClearBefore.Get(ctx); err == nil {
		gs.MaxClearBefore = m
	} else if !errors.Is(err, collections.ErrNotFound) {
		return nil, err
	}
	if gs.BaseVintage, err = k.baseVintage(ctx); err != nil {
		return nil, err
	}
	type vkey struct {
		val     string
		vintage uint32
	}
	exportedScales := map[vkey]bool{}
	if err := k.VintageSupplies.Walk(ctx, nil, func(key collections.Pair[string, uint32], s math.Int) (bool, error) {
		sc, err := k.VintageScale(ctx, key.K1(), key.K2())
		if err != nil {
			return true, err
		}
		gs.VintageSupplies = append(gs.VintageSupplies, types.VintageSupply{
			Validator: key.K1(), Vintage: key.K2(), Supply: s, Scale: sc,
		})
		exportedScales[vkey{key.K1(), key.K2()}] = true
		return false, nil
	}); err != nil {
		return nil, err
	}
	if err := k.VintageScales.Walk(ctx, nil, func(key collections.Pair[string, uint32], sc uint64) (bool, error) {
		if exportedScales[vkey{key.K1(), key.K2()}] {
			return false, nil
		}
		gs.VintageSupplies = append(gs.VintageSupplies, types.VintageSupply{
			Validator: key.K1(), Vintage: key.K2(), Supply: math.ZeroInt(), Scale: normalizeScale(sc),
		})
		return false, nil
	}); err != nil {
		return nil, err
	}
	sort.Slice(gs.VintageSupplies, func(i, j int) bool {
		if gs.VintageSupplies[i].Validator != gs.VintageSupplies[j].Validator {
			return gs.VintageSupplies[i].Validator < gs.VintageSupplies[j].Validator
		}
		return gs.VintageSupplies[i].Vintage < gs.VintageSupplies[j].Vintage
	})
	if err := k.RetiredVintages.Walk(ctx, nil, func(_ collections.Pair[string, uint32], rv types.RetiredVintage) (bool, error) {
		gs.RetiredVintages = append(gs.RetiredVintages, rv)
		return false, nil
	}); err != nil {
		return nil, err
	}
	return gs, nil
}
