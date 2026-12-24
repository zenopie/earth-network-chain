package keeper_test

import (
	"context"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/earth-network/earth/x/dex/keeper"
	"github.com/earth-network/earth/x/dex/types"
	earthtypes "github.com/earth-network/earth/x/earth/types"
)

// seedPol writes a pool the protocol owns outright, plus the schedule retiring
// it: reserves in place, every share outstanding and none of them ever sent, so
// they sit on the module account the way genesis leaves them.
func seedPol(t *testing.T, k keeper.Keeper, ctx sdk.Context, bank *mintingBank,
	id uint64, erth, token int64, burnToken bool) math.Int {
	t.Helper()
	seedFundedPool(t, k, ctx, bank, id, erth, token, 0)

	shares := math.NewInt(erth).Mul(math.NewInt(token))
	shares = math.NewIntFromBigInt(shares.BigInt().Sqrt(shares.BigInt()))
	// The shares exist AND the module holds them: that is what makes the
	// position the protocol's, and what the retirement will burn.
	bank.setSupply(types.LPShareDenom(id), shares)
	bank.fundModule(sdk.NewCoin(types.LPShareDenom(id), shares))

	require.NoError(t, k.PolBurns.Set(ctx, id, types.PolBurn{
		PoolId:          id,
		TotalShares:     shares,
		SharesRemaining: shares,
		StartTime:       ctx.BlockTime().Unix(),
		DurationSeconds: types.PolBurnSeconds,
		BurnToken:       burnToken,
	}))
	return shares
}

// A schedule with start_time 0 is what a genesis file has to write, because it
// cannot know the chain's first block time. Reading that zero as the unix epoch
// would put the end date thirty-five years in the past and retire the entire
// position in block one, so the first block that sees the entry has to anchor it
// instead — and retire nothing while doing so.
func TestPolBurnAnchorsZeroStartOnFirstBlock(t *testing.T) {
	k, ctx, bank := initRewardFixture(t)
	shares := seedPol(t, k, ctx, bank, 1, 1_000_000, 1_000_000, true)
	b, err := k.PolBurns.Get(ctx, 1)
	require.NoError(t, err)
	b.StartTime = 0
	require.NoError(t, k.PolBurns.Set(ctx, 1, b))

	require.NoError(t, k.BurnDuePol(ctx))

	b, err = k.PolBurns.Get(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, ctx.BlockTime().Unix(), b.StartTime, "zero start should anchor on this block")
	require.Equal(t, shares, b.SharesRemaining, "anchoring must not retire anything")
	require.True(t, bank.burned.IsZero())
}

// The genesis ANML/ERTH schedule: both assets are the chain's own, so a retired
// slice burns both sides. Both reserves shrink by the same fraction, which is
// what makes retirement invisible to the pool's price — an LP or a trader sees
// a thinner book, never a different quote.
func TestPolBurnBothSidesLeavesPriceUnchanged(t *testing.T) {
	k, ctx, bank := initRewardFixture(t)
	shares := seedPol(t, k, ctx, bank, 1, 4_000_000, 1_000_000, true)

	// A tenth of the way through the schedule.
	ctx = ctx.WithBlockTime(ctx.BlockTime().Add(time.Duration(types.PolBurnSeconds/10) * time.Second))
	require.NoError(t, k.BurnDuePol(ctx))

	pool, err := k.Pool.Get(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, math.NewInt(3_600_000), pool.ReserveErth.Amount)
	require.Equal(t, math.NewInt(900_000), pool.ReserveToken.Amount)
	require.Equal(t, math.NewInt(4), pool.ReserveErth.Amount.Quo(pool.ReserveToken.Amount),
		"burning both sides must not move the price")

	require.Equal(t, math.NewInt(400_000), bank.burned.AmountOf("uerth"))
	require.Equal(t, math.NewInt(100_000), bank.burned.AmountOf("utok"))

	b, err := k.PolBurns.Get(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, shares.Sub(shares.QuoRaw(10)), b.SharesRemaining)
	require.Equal(t, shares.QuoRaw(10), bank.burned.AmountOf(types.LPShareDenom(1)),
		"the shares behind the burned assets must be retired too")
}

// The auction pool's schedule. Its spoke side is a bridged asset the chain
// cannot recreate, so each retired tranche withdraws both sides proportionally
// (preserving external LPs' per-share backing), burns the ERTH leg, and swaps
// the spoke leg back into the pool to buy back and burn more ERTH.
func TestPolBurnErthOnlyLeavesTheSpokeAsset(t *testing.T) {
	k, ctx, bank := initRewardFixture(t)
	seedPol(t, k, ctx, bank, 1, 4_000_000, 1_000_000, false)

	ctx = ctx.WithBlockTime(ctx.BlockTime().Add(time.Duration(types.PolBurnSeconds/10) * time.Second))
	require.NoError(t, k.BurnDuePol(ctx))

	pool, err := k.Pool.Get(ctx, 1)
	require.NoError(t, err)
	// 400,000 ERTH retired + 359,460 ERTH bought back by swapping the 100,000
	// spoke slice into the remaining 3,600,000 / 900,000 pool.
	require.Equal(t, math.NewInt(3_240_540), pool.ReserveErth.Amount)
	require.Equal(t, math.NewInt(1_000_000), pool.ReserveToken.Amount,
		"the spoke asset must stay in the pool")
	require.Equal(t, math.NewInt(759_460), bank.burned.AmountOf("uerth"))
	require.True(t, bank.burned.AmountOf("utok").IsZero())
}

// The target is recomputed from the clock every block rather than accumulated,
// so a chain that halts does not push its end date out by the length of the
// halt: it catches up on the block it resumes on, and truncation never
// compounds across the millions of blocks in five years.
func TestPolBurnCatchesUpAfterAHalt(t *testing.T) {
	k, ctx, bank := initRewardFixture(t)
	start := ctx.BlockTime()
	seedPol(t, k, ctx, bank, 1, 10_000_000, 10_000_000, true)

	// Tick along for a while, then jump as though the chain had stopped.
	for i := 1; i <= 5; i++ {
		ctx = ctx.WithBlockTime(start.Add(time.Duration(int64(i)*types.PolBurnSeconds/100) * time.Second))
		require.NoError(t, k.BurnDuePol(ctx))
	}
	ctx = ctx.WithBlockTime(start.Add(time.Duration(types.PolBurnSeconds/2) * time.Second))
	require.NoError(t, k.BurnDuePol(ctx))

	b, err := k.PolBurns.Get(ctx, 1)
	require.NoError(t, err)
	retired := b.TotalShares.Sub(b.SharesRemaining)
	require.Equal(t, b.TotalShares.QuoRaw(2), retired,
		"half the schedule elapsed, so half the position should be retired regardless of the halt")
}

// The end of the line. The position goes to zero — not to a floor — because the
// protocol getting out of the way completely is the point: LPs take the book
// over, and a residual position nobody can manage would be the same mismatch in
// miniature. The finished schedule is deleted rather than left for the
// EndBlocker to reload every block forever.
func TestPolBurnRetiresTheWholePositionAndStops(t *testing.T) {
	k, ctx, bank := initRewardFixture(t)
	start := ctx.BlockTime()
	shares := seedPol(t, k, ctx, bank, 1, 1_000_000, 1_000_000, true)

	ctx = ctx.WithBlockTime(start.Add(time.Duration(types.PolBurnSeconds+1) * time.Second))
	require.NoError(t, k.BurnDuePol(ctx))

	require.Equal(t, shares, bank.burned.AmountOf(types.LPShareDenom(1)))
	require.Equal(t, math.NewInt(1_000_000), bank.burned.AmountOf("uerth"))
	require.Equal(t, math.NewInt(1_000_000), bank.burned.AmountOf("utok"))

	has, err := k.PolBurns.Has(ctx, 1)
	require.NoError(t, err)
	require.False(t, has, "a finished schedule should be deleted")

	// Running again is a no-op rather than an error or a second burn.
	before := bank.burned
	require.NoError(t, k.BurnDuePol(ctx))
	require.Equal(t, before, bank.burned)
}

// LP rewards accrue into the reserve, so the protocol's position keeps earning
// ERTH the whole time it is being retired. Those earnings have to be settled
// into the reserve before a slice is priced against it, or the position is
// retired at less than it is worth and the ERTH it earned is left behind for
// whoever is still holding shares at the end.
//
// One day of the schedule, not the whole thing: a pool left untouched past the
// volume window decays to zero weight and collects nothing, so a five-year jump
// would test the dormancy rule rather than this one.
func TestPolBurnClawsBackTheRewardsItEarned(t *testing.T) {
	k, ctx, bank := initRewardFixture(t)
	start := ctx.BlockTime()
	seedPol(t, k, ctx, bank, 1, 1_000_000, 1_000_000, true)

	// Give the pool volume so it can collect, then hand the dex a reward.
	pool, err := k.Pool.Get(ctx, 1)
	require.NoError(t, err)
	pool.VolumeWeight = math.NewInt(1_000)
	require.NoError(t, k.SetPool(ctx, 1, pool))
	require.NoError(t, k.LpTotalVolume.Set(ctx, math.NewInt(1_000)))
	distributeLP(t, k, ctx, bank, math.NewInt(100_000))

	ctx = ctx.WithBlockTime(start.Add(24 * time.Hour))
	require.NoError(t, k.BurnDuePol(ctx))

	// The pool was seeded 1:1, so had the slice been priced before the reward
	// settled both legs would have burned the same amount. The ERTH leg is
	// larger by exactly the reward's share of the slice.
	burnedErth := bank.burned.AmountOf("uerth")
	burnedToken := bank.burned.AmountOf("utok")
	require.True(t, burnedErth.GT(burnedToken),
		"the erth leg should be priced against a reserve that already holds the reward")

	// A day of a five-year schedule is 1/1826.25 of the position: 547 of
	// 1,000,000 shares. The whole 100,000 settles in — the pool's stored volume
	// is scaled, not decayed, so a day passing takes nothing away from what it
	// is owed.
	require.Equal(t, math.NewInt(547), bank.burned.AmountOf(types.LPShareDenom(1)))
	require.Equal(t, math.NewInt(547), burnedToken)
	require.Equal(t, math.NewInt(601), burnedErth)
	pool, err = k.Pool.Get(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, math.NewInt(1_000_000+100_000-601), pool.ReserveErth.Amount)
}

// Third-party shares are in the denominator, so retirement prices the protocol's
// slice at the fraction of the pool it actually owns — and a provider who joined
// is left with exactly the assets their shares are worth, untouched.
func TestPolBurnPricesAgainstThirdPartyShares(t *testing.T) {
	k, ctx, bank := initRewardFixture(t)
	start := ctx.BlockTime()
	polShares := seedPol(t, k, ctx, bank, 1, 1_000_000, 1_000_000, true)

	// A provider matches the pool: same shares again, reserves doubled.
	bank.setSupply(types.LPShareDenom(1), polShares)
	pool, err := k.Pool.Get(ctx, 1)
	require.NoError(t, err)
	pool.ReserveErth = pool.ReserveErth.AddAmount(math.NewInt(1_000_000))
	pool.ReserveToken = pool.ReserveToken.AddAmount(math.NewInt(1_000_000))
	require.NoError(t, k.SetPool(ctx, 1, pool))

	ctx = ctx.WithBlockTime(start.Add(time.Duration(types.PolBurnSeconds) * time.Second))
	require.NoError(t, k.BurnDuePol(ctx))

	// The protocol owned half the pool, so half of each reserve is burned and
	// the provider's half is still standing.
	require.Equal(t, math.NewInt(1_000_000), bank.burned.AmountOf("uerth"))
	require.Equal(t, math.NewInt(1_000_000), bank.burned.AmountOf("utok"))
	pool, err = k.Pool.Get(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, math.NewInt(1_000_000), pool.ReserveErth.Amount)
	require.Equal(t, math.NewInt(1_000_000), pool.ReserveToken.Amount)
	require.Equal(t, polShares, bank.GetSupply(ctx, types.LPShareDenom(1)).Amount,
		"only the protocol's shares should be retired")
}

// Settling the auction has to register the pool it just opened, or two thirds of
// the pre-mine would sit in a position nothing ever retires. Its five years run
// from the day the pool opens, not from block zero: governance chooses when to
// hold the auction, and a schedule already part-spent before there was anything
// to retire would dump the position the moment it existed.
func TestAuctionSettlementSchedulesItsOwnRetirement(t *testing.T) {
	k, ctx, _ := initRewardFixture(t)
	ms := keeper.NewMsgServerImpl(k)
	seedAuction(t, k, ctx)

	_, err := ms.StartLiquidityAuction(ctx, &types.MsgStartLiquidityAuction{
		Authority: govAddr(t), BidDenom: bidDenom, DurationSeconds: 3600,
	})
	require.NoError(t, err)
	_, alice := bidderAddr(t, 1)
	_, err = ms.BidLiquidityAuction(ctx, &types.MsgBidLiquidityAuction{
		Bidder: alice, Amount: sdk.NewInt64Coin(bidDenom, 1_000),
	})
	require.NoError(t, err)

	settleAt := ctx.BlockTime().Add(2 * time.Hour)
	ctx = ctx.WithBlockTime(settleAt)
	require.NoError(t, k.SettleDueAuction(ctx))

	a, err := k.LiquidityAuction.Get(ctx)
	require.NoError(t, err)
	b, err := k.PolBurns.Get(ctx, a.PoolId)
	require.NoError(t, err)
	require.Equal(t, settleAt.Unix(), b.StartTime, "the clock starts when the pool opens")
	require.Equal(t, int64(types.PolBurnSeconds), b.DurationSeconds)
	require.False(t, b.BurnToken, "the auction's spoke side is bridged and must not be burned")
	require.Equal(t, b.TotalShares, b.SharesRemaining)
}

// TestPolBurnCountsAssetsNotShares: the retirement burns three things — the LP
// shares and both sides of what they were worth — but only two of them are
// supply. Shares are a claim on the pool, destroyed by every withdrawal as a
// matter of bookkeeping, and counting them would inflate the chain's burn total
// with an entry that never represented anything anyone held.
func TestPolBurnCountsAssetsNotShares(t *testing.T) {
	k, ctx, bank := initRewardFixture(t)
	seedPol(t, k, ctx, bank, 1, 4_000_000, 1_000_000, true)

	ctx = ctx.WithBlockTime(ctx.BlockTime().Add(time.Duration(types.PolBurnSeconds/10) * time.Second))
	require.NoError(t, k.BurnDuePol(ctx))

	counted := bank.counted[earthtypes.SourcePolRetire]
	require.Equal(t, bank.burned.AmountOf("uerth"), counted.AmountOf("uerth"))
	require.Equal(t, bank.burned.AmountOf("utok"), counted.AmountOf("utok"))
	require.True(t, counted.AmountOf(types.LPShareDenom(1)).IsZero(),
		"LP shares are a claim on the pool, not supply")
	require.False(t, bank.burned.AmountOf(types.LPShareDenom(1)).IsZero(),
		"the shares were burned even though they are not counted")
}

// TestPolBurnCountsOnlyErthWhenTheSpokeSurvives: the auction pool's spoke side
// is a bridged asset the chain cannot recreate, so the withdrawn spoke slice is
// swapped back into the pool for ERTH and only ERTH is burned. The counter has
// to agree — reporting a burn of an asset still sitting in the pool would be
// the figure's most embarrassing failure.
func TestPolBurnCountsOnlyErthWhenTheSpokeSurvives(t *testing.T) {
	k, ctx, bank := initRewardFixture(t)
	seedPol(t, k, ctx, bank, 1, 4_000_000, 1_000_000, false)

	ctx = ctx.WithBlockTime(ctx.BlockTime().Add(time.Duration(types.PolBurnSeconds/10) * time.Second))
	require.NoError(t, k.BurnDuePol(ctx))

	counted := bank.counted[earthtypes.SourcePolRetire]
	require.Equal(t, math.NewInt(759_460), counted.AmountOf("uerth"))
	require.True(t, counted.AmountOf("utok").IsZero())
}

// External LPs in the auction pool must not receive a free donation of POL's
// spoke asset when POL retires: their constant-product backing k = (E/S)*(T/S)
// only grows by normal swap fees, never by unburned POL spoke equity.
func TestPolBurnAuctionDoesNotDonateToExternalLPs(t *testing.T) {
	k, ctx, bank := initRewardFixture(t)
	// Pool has 2M ERTH + 2M utok across 2M shares: 1M POL + 1M external LP.
	seedFundedPool(t, k, ctx, bank, 1, 2_000_000, 2_000_000, 0)
	polShares := math.NewInt(1_000_000)
	totalShares := math.NewInt(2_000_000)
	bank.setSupply(types.LPShareDenom(1), totalShares)
	bank.fundModule(sdk.NewCoin(types.LPShareDenom(1), polShares))
	require.NoError(t, k.PolBurns.Set(ctx, 1, types.PolBurn{
		PoolId:          1,
		TotalShares:     polShares,
		SharesRemaining: polShares,
		StartTime:       ctx.BlockTime().Unix(),
		DurationSeconds: types.PolBurnSeconds,
		BurnToken:       false,
	}))

	// Retire half of POL (500k shares: 500k ERTH + 500k utok).
	ctx = ctx.WithBlockTime(ctx.BlockTime().Add(time.Duration(types.PolBurnSeconds/2) * time.Second))
	require.NoError(t, k.BurnDuePol(ctx))

	pool, err := k.Pool.Get(ctx, 1)
	require.NoError(t, err)
	// Withdrawing both sides leaves 1.5M/1.5M across 1.5M shares; swapping the
	// 500k utok into 1.5M/1.5M buys ~375k ERTH and burns it, so total burned
	// ERTH is ~875k (vs 500k under the old donation bug).
	require.True(t, bank.burned.AmountOf("uerth").GT(math.NewInt(870_000)),
		"spoke slice must buy back ERTH rather than donate to external LPs, burned=%s", bank.burned.AmountOf("uerth"))
	require.True(t, bank.burned.AmountOf("utok").IsZero())
	require.Equal(t, math.NewInt(2_000_000), pool.ReserveToken.Amount)
}

// TestPolBurnZeroGrossErthNoDonation verifies CH-M4: when swapTokenForHub
// floors grossErth to 0 against a dust external LP, auction POL retirement
// must NOT donate outToken into the pool's ReserveToken — it routes outToken
// to the community pool sink (or burns it if no sink is wired).
func TestPolBurnZeroGrossErthNoDonation(t *testing.T) {
	k, ctx, bank := initRewardFixture(t)
	const poolID = uint64(2)
	seedFundedPool(t, k, ctx, bank, poolID, 10, 10_000_000_000, 0)
	bank.setSupply(types.LPShareDenom(poolID), math.NewInt(1000))
	bank.fundModule(sdk.NewCoin(types.LPShareDenom(poolID), math.NewInt(900)))

	var sunk sdk.Coins
	k.RegisterCommunityPoolSink(func(_ context.Context, coins sdk.Coins) error {
		sunk = sunk.Add(coins...)
		return nil
	})

	require.NoError(t, k.PolBurns.Set(ctx, poolID, types.PolBurn{
		PoolId:          poolID,
		TotalShares:     math.NewInt(900),
		SharesRemaining: math.NewInt(900),
		StartTime:       ctx.BlockTime().Unix() - types.PolBurnSeconds/10,
		DurationSeconds: types.PolBurnSeconds,
		BurnToken:       false,
	}))

	// Advance 10% (90 shares -> 0 uerth, 900_000_000 utok; remaining reserves
	// are 10 uerth and 9_100_000_000 utok -> grossErth = 10*9e8 / 1e10 = 0).
	require.NoError(t, k.BurnDuePol(ctx))

	pool, err := k.Pool.Get(ctx, poolID)
	require.NoError(t, err)
	require.Equal(t, math.NewInt(9_100_000_000), pool.ReserveToken.Amount,
		"outToken must NOT be donated back into dust external LP reserves when grossErth == 0")
	require.Equal(t, math.NewInt(900_000_000), sunk.AmountOf(seedTokenDenom(poolID)),
		"outToken must be routed to communityPoolSink instead of donated")
}
