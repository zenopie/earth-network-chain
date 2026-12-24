package keeper

import (
	"context"
	"errors"
	"math/big"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/earth-network/earth/x/dex/types"
	earthtypes "github.com/earth-network/earth/x/earth/types"
)

// Flat reflexive swap fee.
//
// Groundworks emits up to 1 ERTH/sec (86,400 ERTH/day) into volume-weighted LP
// rewards. Every unit of ERTH swap volume recorded today earns roughly
//   E_day / D_total = (VolumeDecayWindowDays * E_day) / V_unscaled
// of LP rewards over its decay lifetime, while wash-trading a self-owned pool
// costs only the burned half of the swap fee (f / 2).
//
// Setting the chain-wide flat swap fee to
//   f = clamp(2 * k * VolumeDecayWindowDays * E_day / V_unscaled, f_min, f_max)
// with k >= 1 (swap_fee_safety_bps / 10000, default 1.25x) keeps wash trading
// strictly negative-EV at every volume level while compressing the universal
// fee automatically from swap_fee (default 0.30%) down to min_swap_fee
// (default 0.02%, 2 bps) as real DEX volume scales.
//
// The volume input V_unscaled is snapshotted once per UTC day into
// DailyFeeVolume when VolumeIndex advances, before any of that day's swaps are
// recorded. Every swap, quote, simulation, and POL retirement during a UTC day
// therefore sees the exact same fee: no intra-block or intra-day fee drift and
// no flash manipulation.

var (
	decPrecisionScale = new(big.Int).Exp(big.NewInt(10), big.NewInt(math.LegacyPrecision), nil)
	bigOne            = big.NewInt(1)
)

// ComputeReflexiveSwapFee returns the flat swap fee percentage for the given
// params and unscaled 14-day-weighted ERTH volume (in uerth).
//
// Pure and overflow-free: all intermediate arithmetic runs in big.Int and
// rounds up (protocol's favour, matching feeOf) before clamping into
// [min_swap_fee, swap_fee].
func ComputeReflexiveSwapFee(params types.Params, unscaledVolume math.Int) math.LegacyDec {
	maxFee := params.SwapFee
	if maxFee.IsNil() || !maxFee.IsPositive() {
		if maxFee.IsNil() {
			return math.LegacyZeroDec()
		}
		return maxFee
	}
	minFee := params.MinSwapFeeOrDefault()
	if minFee.GTE(maxFee) {
		return maxFee
	}
	if unscaledVolume.IsNil() || !unscaledVolume.IsPositive() {
		return maxFee
	}

	// Fractional target:
	//   f_frac = 2 * (safetyBps / 10000) * VolumeDecayWindowDays * E_day / V_unscaled
	// Percentage points (100 * f_frac):
	//   f_pct  = 2 * safetyBps * VolumeDecayWindowDays * (E_day / 100) / V_unscaled
	//
	// E_day = 86_400 * EmissionPerSecondPerPillar (86,400,000,000 uerth) is
	// divisible by 100 cleanly (864,000,000).
	const dailyPillarEmissionPerHundred = int64(86_400) * earthtypes.EmissionPerSecondPerPillar / 100

	num := big.NewInt(2)
	num.Mul(num, new(big.Int).SetUint64(params.SwapFeeSafetyBpsOrDefault()))
	num.Mul(num, big.NewInt(types.VolumeDecayWindowDays))
	num.Mul(num, big.NewInt(dailyPillarEmissionPerHundred))
	num.Mul(num, decPrecisionScale)

	denom := unscaledVolume.BigInt()
	q, r := new(big.Int).QuoRem(num, denom, new(big.Int))
	if r.Sign() != 0 {
		q.Add(q, bigOne)
	}

	maxRaw := maxFee.BigInt()
	if q.Cmp(maxRaw) >= 0 {
		return maxFee
	}
	minRaw := minFee.BigInt()
	if q.Cmp(minRaw) <= 0 {
		return minFee
	}
	return math.LegacyNewDecFromBigIntWithPrec(q, math.LegacyPrecision)
}

// advanceIndexSteps compounds idx forward by steps UTC days using the exact
// same integer arithmetic as AdvanceVolumeIndex.
func advanceIndexSteps(idx math.Int, steps uint64) math.Int {
	if steps > types.VolumeIndexMaxCatchUpDays {
		steps = types.VolumeIndexMaxCatchUpDays
	}
	for i := uint64(0); i < steps; i++ {
		idx = idx.MulRaw(types.VolumeDecayWindowDays).QuoRaw(types.VolumeDecayWindowDays - 1)
	}
	return idx
}

// unscaledTotalVolume converts the stored scaled LpTotalVolume back into real
// uerth against idx, using big.Int so large scaled totals never overflow.
func (k Keeper) unscaledTotalVolume(ctx context.Context, idx math.Int) (math.Int, error) {
	total, err := k.getLpTotalVolume(ctx)
	if err != nil {
		return math.Int{}, err
	}
	if !total.IsPositive() || idx.IsNil() || !idx.IsPositive() {
		return math.ZeroInt(), nil
	}
	return mulDiv(total, volumeIndexPrecision, idx)
}

// effectiveFeeVolume returns the unscaled 14-day-weighted ERTH volume snapshot
// governing today's reflexive swap fee, without writing to state.
//
// During a UTC day whose index has already advanced, it returns the stored
// DailyFeeVolume snapshot so every swap that day sees the same fee. On the
// first block of a new UTC day (before AdvanceVolumeIndex has run) it projects
// the volume index forward identically to AdvanceVolumeIndex, so queries,
// simulations, and the day's first swap all agree to the exact uerth.
func (k Keeper) effectiveFeeVolume(ctx context.Context) (math.Int, error) {
	if rebasing, err := k.isRebasing(ctx); err != nil {
		return math.Int{}, err
	} else if rebasing {
		v, err := k.DailyFeeVolume.Get(ctx)
		if errors.Is(err, collections.ErrNotFound) {
			return math.ZeroInt(), nil
		}
		return v, err
	}

	day := dayOf(sdk.UnwrapSDKContext(ctx).BlockTime())
	last, err := k.VolumeIndexDay.Get(ctx)
	if err != nil {
		if !errors.Is(err, collections.ErrNotFound) {
			return math.Int{}, err
		}
		last = 0
	}

	switch {
	case last == 0:
		if v, err := k.DailyFeeVolume.Get(ctx); err == nil {
			return v, nil
		} else if !errors.Is(err, collections.ErrNotFound) {
			return math.Int{}, err
		}
		idx, err := k.getVolumeIndex(ctx)
		if err != nil {
			return math.Int{}, err
		}
		return k.unscaledTotalVolume(ctx, idx)

	case day <= last:
		v, err := k.DailyFeeVolume.Get(ctx)
		if err != nil {
			if errors.Is(err, collections.ErrNotFound) {
				// Pre-upgrade state on its first partial day: stay at the
				// ceiling (volume 0) until the next UTC day snapshots cleanly.
				return math.ZeroInt(), nil
			}
			return math.Int{}, err
		}
		return v, nil

	default:
		idx, err := k.getVolumeIndex(ctx)
		if err != nil {
			return math.Int{}, err
		}
		projected := advanceIndexSteps(idx, day-last)
		return k.unscaledTotalVolume(ctx, projected)
	}
}

// CurrentSwapFee returns the flat reflexive swap fee percentage in force for
// the current UTC day.
func (k Keeper) CurrentSwapFee(ctx context.Context) (math.LegacyDec, error) {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return math.LegacyDec{}, err
	}
	vol, err := k.effectiveFeeVolume(ctx)
	if err != nil {
		return math.LegacyDec{}, err
	}
	return ComputeReflexiveSwapFee(params, vol), nil
}
