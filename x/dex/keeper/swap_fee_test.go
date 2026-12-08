package keeper_test

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/earth-network/earth/x/dex/keeper"
	"github.com/earth-network/earth/x/dex/types"
	earthtypes "github.com/earth-network/earth/x/earth/types"
)

// TestComputeReflexiveSwapFeeCurves pins the exact no-wash-trade formula at
// its key milestones (ceiling, mid-slide, Wall Street floor) and verifies
// overflow immunity up to MaxPoolAmount.
func TestComputeReflexiveSwapFeeCurves(t *testing.T) {
	p := types.DefaultParams()
	require.Equal(t, math.LegacyNewDecWithPrec(3, 1), p.SwapFee)
	require.Equal(t, math.LegacyNewDecWithPrec(2, 2), p.MinSwapFee)
	require.Equal(t, uint64(12_500), p.SwapFeeSafetyBps)

	const uerthPerErth int64 = 1_000_000
	volForDailyErth := func(dailyErth int64) math.Int {
		// Steady-state 14-day decayed accumulator holds VolumeDecayWindowDays * daily.
		return math.NewInt(dailyErth).MulRaw(uerthPerErth).MulRaw(types.VolumeDecayWindowDays)
	}

	cases := []struct {
		name string
		vol  math.Int
		want math.LegacyDec
	}{
		{"zero volume stays at ceiling", math.ZeroInt(), math.LegacyNewDecWithPrec(3, 1)},
		{"small volume stays at ceiling", volForDailyErth(1_000_000), math.LegacyNewDecWithPrec(3, 1)},
		{"exact ceiling knee (72M ERTH/day)", volForDailyErth(72_000_000), math.LegacyNewDecWithPrec(3, 1)},
		{"144M ERTH/day halves fee to 0.15%", volForDailyErth(144_000_000), math.LegacyNewDecWithPrec(15, 2)},
		{"432M ERTH/day hits 0.05% (5 bps)", volForDailyErth(432_000_000), math.LegacyNewDecWithPrec(5, 2)},
		{"exact floor knee (1.08B ERTH/day) hits 0.02% (2 bps)", volForDailyErth(1_080_000_000), math.LegacyNewDecWithPrec(2, 2)},
		{"100B ERTH/day clamps to 0.02% floor", volForDailyErth(100_000_000_000), math.LegacyNewDecWithPrec(2, 2)},
		{"MaxPoolAmount never overflows", types.MaxPoolAmount, math.LegacyNewDecWithPrec(2, 2)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := keeper.ComputeReflexiveSwapFee(p, tc.vol)
			require.True(t, got.Equal(tc.want), "got %s, want %s", got, tc.want)
		})
	}
}

// TestReflexiveSwapFeeWashTradeInvariant verifies that across the entire
// reflexive curve past the ceiling knee, burning half of the swap fee destroys
// at least safety * 1 ERTH/sec (86,400 ERTH/day) — making LP-reward wash
// trading strictly negative-EV at every volume level.
func TestReflexiveSwapFeeWashTradeInvariant(t *testing.T) {
	p := types.DefaultParams()
	dailyPillarUerth := math.LegacyNewDec(86_400 * earthtypes.EmissionPerSecondPerPillar)
	safety := math.LegacyNewDec(int64(p.SwapFeeSafetyBpsOrDefault())).QuoInt64(int64(types.SwapFeeBpsDenominator))
	minDailyBurn := dailyPillarUerth.Mul(safety) // 108,000 ERTH/day in uerth
	twoHundred := math.LegacyNewDec(200)         // fee% / 100 / 2 = fee / 200

	for _, dailyErth := range []int64{
		72_000_000,
		100_000_000,
		144_000_000,
		250_000_000,
		432_000_000,
		750_000_000,
		1_080_000_000,
		5_000_000_000,
	} {
		dailyUerth := math.NewInt(dailyErth).MulRaw(1_000_000)
		unscaled := dailyUerth.MulRaw(types.VolumeDecayWindowDays)
		fee := keeper.ComputeReflexiveSwapFee(p, unscaled)
		dailyBurn := math.LegacyNewDecFromInt(dailyUerth).Mul(fee).Quo(twoHundred)
		require.True(t, dailyBurn.GTE(minDailyBurn),
			"daily=%d ERTH: fee=%s%% burns %s uerth/day < min %s", dailyErth, fee, dailyBurn, minDailyBurn)
	}
}

// TestReflexiveSwapFeeParamsControls verifies governance overrides: pinning
// min_swap_fee == swap_fee disables the slide, explicit 0% works, custom
// safety_bps scales the curve, and unset (nil) min_swap_fee falls back safely.
func TestReflexiveSwapFeeParamsControls(t *testing.T) {
	highVol := math.NewInt(1_080_000_000).MulRaw(1_000_000).MulRaw(types.VolumeDecayWindowDays)

	// Pinned fee: min == max disables the slide.
	pinned := types.DefaultParams()
	pinned.MinSwapFee = pinned.SwapFee
	require.NoError(t, pinned.Validate())
	require.True(t, keeper.ComputeReflexiveSwapFee(pinned, highVol).Equal(pinned.SwapFee))

	// Explicit zero swap_fee ceiling -> 0%.
	zero := types.NewParams(math.LegacyZeroDec(), types.DefaultLpUnbondingSeconds)
	require.NoError(t, zero.Validate())
	require.True(t, zero.MinSwapFee.IsZero())
	require.True(t, keeper.ComputeReflexiveSwapFee(zero, highVol).IsZero())

	// Legacy/pre-upgrade params with nil MinSwapFee and zero SafetyBps fall back
	// to defaults and pass Validate.
	legacy := types.Params{
		SwapFee:            types.DefaultSwapFee,
		LpUnbondingSeconds: types.DefaultLpUnbondingSeconds,
	}
	require.NoError(t, legacy.Validate())
	require.True(t, legacy.MinSwapFeeOrDefault().Equal(types.DefaultMinSwapFee))
	require.Equal(t, types.DefaultSwapFeeSafetyBps, legacy.SwapFeeSafetyBpsOrDefault())
	require.True(t, keeper.ComputeReflexiveSwapFee(legacy, highVol).Equal(types.DefaultMinSwapFee))

	// Invalid params rejected.
	badNegMin := types.DefaultParams()
	badNegMin.MinSwapFee = math.LegacyNewDecWithPrec(-1, 2)
	require.Error(t, badNegMin.Validate())

	badMinGtMax := types.DefaultParams()
	badMinGtMax.MinSwapFee = math.LegacyNewDecWithPrec(5, 1) // 0.5 > 0.3
	require.Error(t, badMinGtMax.Validate())

	badSafetyLow := types.DefaultParams()
	badSafetyLow.SwapFeeSafetyBps = 9_999
	require.Error(t, badSafetyLow.Validate())

	badSafetyHigh := types.DefaultParams()
	badSafetyHigh.SwapFeeSafetyBps = 100_001
	require.Error(t, badSafetyHigh.Validate())
}

// TestReflexiveSwapFeeDailySnapshotAndDecay verifies the full stateful lifecycle:
//   - volume recorded during day D does NOT change day D's fee mid-day;
//   - rolling into day D+1 drops the live fee, and SwapExactIn, SimulateSwapExactIn,
//     QuoteHubToToken, and Query/SwapFee all agree to the exact uerth;
//   - subsequent quiet days decay the volume and smoothly lift the fee back up;
//   - a mid-day governance Params update takes effect immediately.
func TestReflexiveSwapFeeDailySnapshotAndDecay(t *testing.T) {
	k, ctx, bank := initRewardFixture(t)

	// Deep pool: 2B ERTH so a large swap fits easily inside the 2x/day volume cap.
	erthReserve := int64(2_000_000_000_000_000) // 2B ERTH in uerth
	tokReserve := int64(2_000_000_000_000_000)
	seedFundedPool(t, k, ctx, bank, 1, erthReserve, tokReserve, 0)

	// Anchor day 0 via AdvanceVolumeIndex: 0 volume -> 0.30% ceiling.
	require.NoError(t, k.AdvanceVolumeIndex(ctx))
	fee0, err := k.CurrentSwapFee(ctx)
	require.NoError(t, err)
	require.True(t, fee0.Equal(math.LegacyNewDecWithPrec(3, 1)), "initial fee should be 0.30%%, got %s", fee0)

	// Record huge volume during day 0: 18B ERTH in unscaled volume (inside the
	// 2B * 14 = 28B ERTH depth cap, and > 15.12B * 14/13 = 16.29B ERTH so day 1
	// lands cleanly on the 0.02% floor after 13/14 decay).
	p1, err := k.Pool.Get(ctx, 1)
	require.NoError(t, err)
	hugeVol := math.NewInt(18_000_000_000).MulRaw(1_000_000) // 18B ERTH in uerth
	require.NoError(t, k.ApplyVolumeForTest(ctx, &p1, hugeVol))
	require.NoError(t, k.SetPool(ctx, 1, p1))

	// Same UTC day: fee MUST stay frozen at 0.30% (no intra-day drift).
	sameDayFee, err := k.CurrentSwapFee(ctx)
	require.NoError(t, err)
	require.True(t, sameDayFee.Equal(math.LegacyNewDecWithPrec(3, 1)),
		"intra-day volume must not change today's fee, got %s", sameDayFee)

	// Next UTC day (before AdvanceVolumeIndex runs): read-only projection must
	// already predict the exact 0.02% fee that day 1 will execute with.
	day1 := ctx.WithBlockTime(ctx.BlockTime().Add(24 * time.Hour))
	projectedFee, err := k.CurrentSwapFee(day1)
	require.NoError(t, err)
	require.True(t, projectedFee.Equal(math.LegacyNewDecWithPrec(2, 2)),
		"day 1 projected fee should be 0.02%%, got %s", projectedFee)

	// Query/SwapFee agrees before AdvanceVolumeIndex.
	qs := keeper.NewQueryServerImpl(k)
	qRes, err := qs.SwapFee(day1, &types.QuerySwapFeeRequest{})
	require.NoError(t, err)
	require.True(t, qRes.SwapFee.Equal(projectedFee))
	require.True(t, qRes.MinSwapFee.Equal(types.DefaultMinSwapFee))
	require.True(t, qRes.MaxSwapFee.Equal(types.DefaultSwapFee))
	require.True(t, qRes.DailyFeeVolume.IsPositive())

	// SimulateSwapExactIn, QuoteHubToToken, and SwapExactIn all agree at 0.02%!
	swapAmt := math.NewInt(100_000_000) // 100 ERTH
	simRes, err := qs.SimulateSwapExactIn(day1, &types.QuerySimulateSwapExactInRequest{
		OfferDenom: "uerth", OfferAmount: swapAmt, AskDenom: "utok",
	})
	require.NoError(t, err)
	// 0.02% of 100,000,000 uerth = 20,000 uerth (vs 300,000 uerth at 0.30%).
	require.Equal(t, math.NewInt(20_000), simRes.Fee.Amount, "fee should be 0.02%% (20,000 uerth)")
	require.Equal(t, math.NewInt(10_000), simRes.ErthBurned, "half of 0.02%% burned")

	quoted, err := k.QuoteHubToToken(day1, "utok", swapAmt)
	require.NoError(t, err)
	require.Equal(t, simRes.TokenOut.Amount, quoted, "QuoteHubToToken must match SimulateSwapExactIn at reflexive fee")

	out, err := k.SwapExactIn(day1, sdk.AccAddress("trader______________"),
		sdk.NewCoin("uerth", swapAmt), "utok", simRes.TokenOut.Amount)
	require.NoError(t, err)
	require.Equal(t, simRes.TokenOut, out, "SwapExactIn must match SimulateSwapExactIn on day rollover")

	// Advance 45 quiet days: volume decays by (13/14)^45 (~0.036), bringing
	// ~16B ERTH down to ~570M ERTH (< 1.008B ERTH ceiling knee) -> fee climbs
	// all the way back to 0.30%!
	day46 := day1.WithBlockTime(day1.BlockTime().Add(45 * 24 * time.Hour))
	require.NoError(t, k.AdvanceVolumeIndex(day46))
	recoveredFee, err := k.CurrentSwapFee(day46)
	require.NoError(t, err)
	require.True(t, recoveredFee.Equal(math.LegacyNewDecWithPrec(3, 1)),
		"after 45 quiet days fee should recover to 0.30%% ceiling, got %s", recoveredFee)

	// Mid-day governance update on day 1 (when volume is high): raising
	// min_swap_fee to 0.10% immediately raises CurrentSwapFee to 0.10%.
	require.NoError(t, k.DailyFeeVolume.Set(day1, math.NewInt(20_000_000_000).MulRaw(1_000_000)))
	p := types.DefaultParams()
	p.MinSwapFee = math.LegacyNewDecWithPrec(1, 1) // 0.10%
	require.NoError(t, k.Params.Set(day1, p))
	govFee, err := k.CurrentSwapFee(day1)
	require.NoError(t, err)
	require.True(t, govFee.Equal(math.LegacyNewDecWithPrec(1, 1)),
		"governance min_swap_fee update must take effect immediately, got %s", govFee)
}

// TestGenesisRoundTripsDailyFeeVolume verifies that DailyFeeVolume and the new
// reflexive fee params survive ExportGenesis -> InitGenesis unchanged.
func TestGenesisRoundTripsDailyFeeVolume(t *testing.T) {
	f := initFixture(t)
	params := types.DefaultParams()
	params.MinSwapFee = math.LegacyNewDecWithPrec(5, 2) // 0.05%
	params.SwapFeeSafetyBps = 15_000                    // 1.50x

	vol := math.NewInt(5_000_000_000_000_000)
	gs := types.GenesisState{
		Params:         params,
		PoolMap:        []types.Pool{validPool(1, "utokena")},
		DailyFeeVolume: vol,
		VolumeIndexDay: 20_000,
	}
	require.NoError(t, f.keeper.InitGenesis(f.ctx, gs))

	got, err := f.keeper.ExportGenesis(f.ctx)
	require.NoError(t, err)
	require.EqualExportedValues(t, params, got.Params)
	require.Equal(t, vol, got.DailyFeeVolume)
	require.Equal(t, uint64(20_000), got.VolumeIndexDay)
}
