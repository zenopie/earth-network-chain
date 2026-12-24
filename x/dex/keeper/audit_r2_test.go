package keeper_test

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/earth-network/earth/x/dex/keeper"
	"github.com/earth-network/earth/x/dex/types"
)

// TestAuditR2C1_ReclampPersistedOnPolBurnAndUnbonding verifies R2-C1:
//   - BurnDuePol persists the re-clamped pool.VolumeWeight when a pool at its
//     depth cap loses ERTH reserve, so CheckVolumeAccounting & AssertInvariants pass.
//   - SweepMaturedUnbondings persists the re-clamped pool.VolumeWeight when a
//     pool at its depth cap pays out an unbonding, so CheckVolumeAccounting &
//     AssertInvariants pass.
//   - settlePoolRewards refuses pending < owed (never lets PendingLpRewards go negative).
//   - AssertBoundedSolvency refuses negative PendingLpRewards.
func TestAuditR2C1_ReclampPersistedOnPolBurnAndUnbonding(t *testing.T) {
	// 1. BurnDuePol on a pool sitting at its volume depth cap.
	{
		k, ctx, bank := initRewardFixture(t)
		seedPol(t, k, ctx, bank, 1, 1_000_000, 1_000_000, true)

		// Push pool 1's volume all the way to its depth cap.
		p, err := k.Pool.Get(ctx, 1)
		require.NoError(t, err)
		require.NoError(t, k.ApplyVolumeForTest(ctx, &p, math.NewInt(1_000_000_000)))
		require.NoError(t, k.SetPool(ctx, 1, p))
		beforeVol := p.VolumeWeight
		require.True(t, beforeVol.IsPositive())

		// Advance halfway through POL retirement -> pool loses 50% of its ERTH reserve.
		ctx = ctx.WithBlockTime(ctx.BlockTime().Add(time.Duration(types.PolBurnSeconds/2) * time.Second))
		require.NoError(t, k.BurnDuePol(ctx))

		after, err := k.Pool.Get(ctx, 1)
		require.NoError(t, err)
		require.True(t, after.VolumeWeight.LT(beforeVol),
			"reclamped pool.VolumeWeight must be persisted after BurnDuePol")
		stored, summed, err := k.CheckVolumeAccounting(ctx)
		require.NoError(t, err)
		require.Equal(t, summed, stored, "LpTotalVolume must equal sum(pool.VolumeWeight) after BurnDuePol")
		require.NoError(t, k.AssertInvariants(ctx))
	}

	// 2. SweepMaturedUnbondings on a pool sitting at its volume depth cap.
	{
		k, ctx, bank, _, addrStr := unbondFixture(t, 1_000)
		// Fund module to back the seeded pool so AssertInvariants passes cleanly.
		bank.fundModule(sdk.NewInt64Coin("uerth", 1_000_000), sdk.NewInt64Coin(seedTokenDenom(1), 1_000_000))

		// Push pool 1's volume to its depth cap.
		p, err := k.Pool.Get(ctx, 1)
		require.NoError(t, err)
		require.NoError(t, k.ApplyVolumeForTest(ctx, &p, math.NewInt(1_000_000_000)))
		require.NoError(t, k.SetPool(ctx, 1, p))
		beforeVol := p.VolumeWeight

		// Start an unbonding of 50% of shares and mature it.
		ms := keeper.NewMsgServerImpl(k)
		resp, err := ms.RemoveLiquidity(ctx, &types.MsgRemoveLiquidity{
			Creator: addrStr,
			PoolId:  1,
			Shares:  sdk.NewInt64Coin(types.LPShareDenom(1), 500),
		})
		require.NoError(t, err)

		ctx = ctx.WithBlockTime(time.Unix(resp.CompletionTime, 0))
		require.NoError(t, k.SweepMaturedUnbondings(ctx))

		after, err := k.Pool.Get(ctx, 1)
		require.NoError(t, err)
		require.True(t, after.VolumeWeight.LT(beforeVol),
			"reclamped pool.VolumeWeight must be persisted after SweepMaturedUnbondings")
		stored, summed, err := k.CheckVolumeAccounting(ctx)
		require.NoError(t, err)
		require.Equal(t, summed, stored, "LpTotalVolume must equal sum(pool.VolumeWeight) after SweepMaturedUnbondings")
		require.NoError(t, k.AssertInvariants(ctx))
	}

	// 3. settlePoolRewards refuses pending < owed (defense-in-depth).
	{
		k, ctx, _ := initRewardFixture(t)
		seedPool(t, k, ctx, 1, 1_000_000, 1_000_000, 1_000)
		require.NoError(t, k.LpRewardIndex.Set(ctx, math.NewIntWithDecimal(1, 18))) // owes 1000 uerth
		require.NoError(t, k.PendingLpRewards.Set(ctx, math.NewInt(100)))          // only 100 pending
		p, err := k.Pool.Get(ctx, 1)
		require.NoError(t, err)
		err = k.SettleForTest(ctx, 1, &p)
		require.ErrorIs(t, err, types.ErrInvariantBroken)
	}

	// 4. checkErthSolvency (AssertBoundedSolvency) refuses negative PendingLpRewards.
	{
		k, ctx, bank := initRewardFixture(t)
		seedFundedPool(t, k, ctx, bank, 1, 1_000_000, 1_000_000, 0)
		require.NoError(t, k.PendingLpRewards.Set(ctx, math.NewInt(-10)))
		err := k.AssertBoundedSolvency(ctx)
		require.ErrorIs(t, err, types.ErrInvariantBroken)
		require.Contains(t, err.Error(), "negative")
	}
}

// TestAuditR2M1B_BoundedMultiBlockVolumeRebase verifies R2-M1-B (CH-M3):
//   - RebaseVolumeIndex processes at most VolumeRebaseBatchSize pools per EndBlock.
//   - CheckVolumeAccounting holds at every intermediate block during a multi-block rebase.
//   - DistributeLPRewards returns 0 while rebasing (no reward distortion).
//   - A pool touched mid-rebase (before cursor reaches it) syncs lazily and is NOT
//     double-divided when the cursor passes it in a later block.
//   - ExportGenesis mid-rebase produces a clean, valid genesis that imports cleanly.
func TestAuditR2M1B_BoundedMultiBlockVolumeRebase(t *testing.T) {
	k, ctx, bank := initRewardFixture(t)

	const numPools = types.VolumeRebaseBatchSize + 50
	atThreshold := math.NewIntWithDecimal(1, 18).MulRaw(types.VolumeIndexRebaseAt)
	require.NoError(t, k.VolumeIndex.Set(ctx, atThreshold))

	for id := uint64(1); id <= numPools; id++ {
		seedFundedPool(t, k, ctx, bank, id, 100_000_000, 100_000_000, 0)
		p, err := k.Pool.Get(ctx, id)
		require.NoError(t, err)
		require.NoError(t, k.ApplyVolumeForTest(ctx, &p, math.NewInt(1_000_000)))
		require.NoError(t, k.SetPool(ctx, id, p))
	}

	// Distribute rewards before rebase starts.
	distributeLP(t, k, ctx, bank, math.NewInt(10_000_000))

	// Block 1: processes first VolumeRebaseBatchSize (200) pools; cursor remains active.
	require.NoError(t, k.RebaseVolumeIndex(ctx))
	rebasing, err := k.VolumeRebaseCursor.Has(ctx)
	require.NoError(t, err)
	require.True(t, rebasing, "rebase of %d pools must span multiple blocks (batch size %d)", numPools, types.VolumeRebaseBatchSize)

	// VolumeIndex is already divided immediately on block 1.
	idx, err := k.VolumeIndex.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, atThreshold.QuoRaw(types.VolumeIndexRebaseFactor), idx)

	// Volume accounting holds exactly mid-rebase!
	stored, summed, err := k.CheckVolumeAccounting(ctx)
	require.NoError(t, err)
	require.Equal(t, summed, stored, "LpTotalVolume must match sum(pool.VolumeWeight) mid-rebase")

	// DistributeLPRewards pauses cleanly mid-rebase (returns 0 so x/allocation carries forward).
	claimed, err := k.DistributeLPRewards(ctx, math.NewInt(5_000_000))
	require.NoError(t, err)
	require.True(t, claimed.IsZero(), "DistributeLPRewards must hold rewards while rebase sweep is active")

	// Touch pool #240 (not yet reached by cursor) mid-rebase: settles old rewards,
	// syncs to new epoch lazily, and adds 500_000 new-scale volume.
	p240, err := k.Pool.Get(ctx, 240)
	require.NoError(t, err)
	require.NoError(t, k.SettleForTest(ctx, 240, &p240))
	require.Equal(t, math.NewInt(1_000_000), p240.VolumeWeight, "lazy sync divides old volume once")
	require.NoError(t, k.ApplyVolumeForTest(ctx, &p240, math.NewInt(500_000)))
	require.NoError(t, k.SetPool(ctx, 240, p240))
	require.Equal(t, math.NewInt(1_500_000), p240.VolumeWeight)

	// ExportGenesis mid-rebase produces a fully normalized, valid genesis.
	gs, err := k.ExportGenesis(ctx)
	require.NoError(t, err)
	require.NoError(t, gs.Validate())
	for _, gp := range gs.PoolMap {
		if gp.PoolId == 240 {
			require.Equal(t, math.NewInt(1_500_000), gp.VolumeWeight)
		} else {
			require.Equal(t, math.NewInt(1_000_000), gp.VolumeWeight, "un-swept pool %d normalized on export", gp.PoolId)
		}
	}

	// Block 2: finishes remaining 50 pools and clears VolumeRebaseCursor.
	require.NoError(t, k.RebaseVolumeIndex(ctx))
	rebasing, err = k.VolumeRebaseCursor.Has(ctx)
	require.NoError(t, err)
	require.False(t, rebasing, "rebase must complete on block 2")

	// Pool #240 was NOT double-divided!
	p240After, err := k.Pool.Get(ctx, 240)
	require.NoError(t, err)
	require.Equal(t, math.NewInt(1_500_000), p240After.VolumeWeight,
		"lazily synced pool must NOT be double-divided when cursor passes it")

	stored, summed, err = k.CheckVolumeAccounting(ctx)
	require.NoError(t, err)
	require.Equal(t, summed, stored)

	// DistributeLPRewards resumes immediately after rebase completes.
	claimed, err = k.DistributeLPRewards(ctx, math.NewInt(5_000_000))
	require.NoError(t, err)
	require.True(t, claimed.IsPositive())
}
