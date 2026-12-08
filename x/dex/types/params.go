package types

import (
	"fmt"

	"cosmossdk.io/math"
)

// DefaultSwapFee is the default maximum (and launch) swap fee as a percentage:
// 0.3 means 0.3%.
var DefaultSwapFee = math.LegacyNewDecWithPrec(3, 1) // 0.3

// DefaultMinSwapFee is the default Wall Street floor of the flat reflexive swap
// fee: 0.02 means 0.02% (2 bps per hop, 4 bps for a two-hop swap).
var DefaultMinSwapFee = math.LegacyNewDecWithPrec(2, 2) // 0.02

// MaxSwapFee is the maximum allowed swap fee as a percentage: 10 means 10%.
var MaxSwapFee = math.LegacyNewDec(10)

// MaxLpUnbondingSeconds bounds how long governance may make providers wait for
// their liquidity: 90 days. Unbonding funds cannot be reclaimed early by anyone,
// so an over-long value is not a policy mistake that can be walked back — it
// strands every position already in flight.
const MaxLpUnbondingSeconds = 90 * 24 * 60 * 60

// DefaultVolumeDepthCapPerDay is how much volume a pool may count toward LP
// rewards each day, as a multiple of its ERTH reserve: 2x.
//
// Sized so that honest pools never meet it and manufactured volume always does.
// A pool's ERTH reserve is half its value, so 2x the ERTH side is roughly one
// turn of the whole pool per day — brisk for a real market, and well above what
// all but the hottest pairs sustain. Faking volume up to the cap, by contrast,
// costs the burned half of the fee on every unit: at a 0.3% fee that is 0.3% of
// the pool's ERTH reserve burned per day, over 100% a year, which only pays if
// the LP reward yield exceeds it. The cap is what forces that comparison to
// happen against real deposited depth rather than against nothing at all.
const DefaultVolumeDepthCapPerDay = 2

// MaxVolumeDepthCapPerDay bounds the multiple governance may set (audit 6
// D-L-D2): far above any real market's daily turnover, and far below where
// the cap arithmetic (reserve x multiple x 7 x index, and the int64 cast of
// the multiple) leaves its bounds.
const MaxVolumeDepthCapPerDay = 1_000

// VolumeDepthCapPerDayOrDefault returns the volume cap multiple, reading zero as
// "unset, use the default" rather than as a cap of zero — which would leave
// every pool unable to earn anything. See the proto comment.
func (p Params) VolumeDepthCapPerDayOrDefault() uint64 {
	if p.VolumeDepthCapPerDay == 0 {
		return DefaultVolumeDepthCapPerDay
	}
	return p.VolumeDepthCapPerDay
}

// MinSwapFeeOrDefault returns the reflexive swap fee floor. An unset (nil)
// field — such as a genesis or stored Params predating this field — falls back
// to DefaultMinSwapFee, capped at SwapFee so a low SwapFee ceiling never has a
// floor above it. An explicit zero is honoured.
func (p Params) MinSwapFeeOrDefault() math.LegacyDec {
	if p.MinSwapFee.IsNil() {
		if !p.SwapFee.IsNil() && p.SwapFee.LT(DefaultMinSwapFee) {
			return p.SwapFee
		}
		return DefaultMinSwapFee
	}
	return p.MinSwapFee
}

// SwapFeeSafetyBpsOrDefault returns the wash-trade safety multiplier in basis
// points, reading zero as "unset, use DefaultSwapFeeSafetyBps".
func (p Params) SwapFeeSafetyBpsOrDefault() uint64 {
	if p.SwapFeeSafetyBps == 0 {
		return DefaultSwapFeeSafetyBps
	}
	return p.SwapFeeSafetyBps
}

// NewParams creates a new Params instance.
func NewParams(swapFee math.LegacyDec, lpUnbondingSeconds uint64) Params {
	minFee := DefaultMinSwapFee
	if !swapFee.IsNil() && swapFee.LT(minFee) {
		minFee = swapFee
	}
	return Params{
		SwapFee:              swapFee,
		LpUnbondingSeconds:   lpUnbondingSeconds,
		VolumeDepthCapPerDay: DefaultVolumeDepthCapPerDay,
		MinSwapFee:           minFee,
		SwapFeeSafetyBps:     DefaultSwapFeeSafetyBps,
	}
}

// DefaultParams returns a default set of parameters.
func DefaultParams() Params {
	return NewParams(DefaultSwapFee, DefaultLpUnbondingSeconds)
}

// Validate validates the set of params.
func (p Params) Validate() error {
	if p.SwapFee.IsNil() {
		return fmt.Errorf("swap fee must not be nil")
	}
	if p.SwapFee.IsNegative() {
		return fmt.Errorf("swap fee %s%% must not be negative", p.SwapFee)
	}
	if p.SwapFee.GT(MaxSwapFee) {
		return fmt.Errorf("swap fee %s%% exceeds maximum of %s%%", p.SwapFee, MaxSwapFee)
	}
	if !p.MinSwapFee.IsNil() {
		if p.MinSwapFee.IsNegative() {
			return fmt.Errorf("min swap fee %s%% must not be negative", p.MinSwapFee)
		}
		if p.MinSwapFee.GT(p.SwapFee) {
			return fmt.Errorf("min swap fee %s%% exceeds swap fee %s%%", p.MinSwapFee, p.SwapFee)
		}
	}
	if p.SwapFeeSafetyBps != 0 && (p.SwapFeeSafetyBps < MinSwapFeeSafetyBps || p.SwapFeeSafetyBps > MaxSwapFeeSafetyBps) {
		return fmt.Errorf("swap_fee_safety_bps must be 0 (default) or in %d..%d, got %d",
			MinSwapFeeSafetyBps, MaxSwapFeeSafetyBps, p.SwapFeeSafetyBps)
	}
	// Zero is allowed and means withdrawals settle on the next block, which is
	// the behaviour from before unbonding existed.
	if p.LpUnbondingSeconds > MaxLpUnbondingSeconds {
		return fmt.Errorf("lp unbonding of %ds exceeds maximum of %ds",
			p.LpUnbondingSeconds, MaxLpUnbondingSeconds)
	}
	// Zero means the default.
	if p.VolumeDepthCapPerDay > MaxVolumeDepthCapPerDay {
		return fmt.Errorf("volume_depth_cap_per_day %d exceeds maximum of %d", p.VolumeDepthCapPerDay, MaxVolumeDepthCapPerDay)
	}
	return nil
}
