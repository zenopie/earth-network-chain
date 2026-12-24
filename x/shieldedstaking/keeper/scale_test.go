package keeper

import (
	"testing"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/earth-network/earth/x/shieldedstaking/types"
)

func TestScaleArithmeticAndZeroMinimum(t *testing.T) {
	// Reproduce earth-validator's live state: backing ~1.394M ERTH, supply ~1,723.48 derth (rate ~808.89).
	backing := math.NewInt(1_394_113_297_550)
	supply := math.NewInt(1_723_483_237)

	// 90 ERTH at rate ~808.89 buys ~111,263 base derth units; with zero minimum
	// checkCredit accepts any credit in [1, buys].
	buys90, err := derthForScaled(math.NewInt(90_000_000), backing, supply, 1)
	require.NoError(t, err)
	require.Equal(t, math.NewInt(111_263), buys90)
	require.NoError(t, checkCredit("delegation", buys90, buys90, rateOf(backing, supply)))
	require.NoError(t, checkCredit("delegation", math.NewInt(1), buys90, rateOf(backing, supply)))

	// Even 0.001 ERTH (1,000 uerth) buys 1 base derth unit and succeeds.
	buysDust, err := derthForScaled(math.NewInt(1_000), backing, supply, 1)
	require.NoError(t, err)
	require.Equal(t, math.NewInt(1), buysDust)
	require.NoError(t, checkCredit("delegation", buysDust, buysDust, rateOf(backing, supply)))

	// 0 buys or 0 credit or over-credit still rejected.
	buysZero, err := derthForScaled(math.NewInt(500), backing, supply, 1)
	require.NoError(t, err)
	require.True(t, buysZero.IsZero())
	require.Error(t, checkCredit("delegation", math.NewInt(1), buysZero, rateOf(backing, supply)))
	require.Error(t, checkCredit("delegation", math.ZeroInt(), buys90, rateOf(backing, supply)))
	require.Error(t, checkCredit("delegation", buys90.AddRaw(1), buys90, rateOf(backing, supply)))

	// After a 100x scale bump (new month opens at scale=100, rate=8.0889):
	// - New vintage (factor = 1) buys 100x more raw derth for 90 ERTH (~11,126,318).
	// - Old vintage (factor = 100, grace-period tx) still buys the exact same 111,263 raw derth.
	scaledSupply := supply.MulRaw(100)
	buysNew, err := derthForScaled(math.NewInt(90_000_000), backing, scaledSupply, 1)
	require.NoError(t, err)
	require.Equal(t, math.NewInt(11_126_318), buysNew)

	buysOldGrace, err := derthForScaled(math.NewInt(90_000_000), backing, scaledSupply, 100)
	require.NoError(t, err)
	require.Equal(t, buys90, buysOldGrace)

	// Undelegating 1 old raw derth (factor=100) vs 100 new raw derth (factor=1)
	// returns the exact same ERTH value.
	valOld := valueOfScaled(math.NewInt(1_000), backing, scaledSupply, 100)
	valNew := valueOfScaled(math.NewInt(100_000), backing, scaledSupply, 1)
	require.Equal(t, valOld, valNew)
	require.Equal(t, valueOf(math.NewInt(1_000), backing, supply), valOld)
}

func TestScaleValidation(t *testing.T) {
	require.True(t, isValidScale(0))
	require.True(t, isValidScale(1))
	require.True(t, isValidScale(10))
	require.True(t, isValidScale(100))
	require.True(t, isValidScale(1_000_000))
	require.True(t, isValidScale(maxBookScale))
	require.False(t, isValidScale(maxBookScale*10), "10^19 overflows int64 and must be rejected (R2-L1-B)")
	require.False(t, isValidScale(2))
	require.False(t, isValidScale(50))
	require.False(t, isValidScale(105))

	r, err := scaleRatio(1000, 10, "val", 202612)
	require.NoError(t, err)
	require.Equal(t, uint64(100), r)

	_, err = scaleRatio(10, 100, "val", 202612)
	require.Error(t, err)

	// Params validation allows MinDelegation = 0 and rejects negative.
	p := types.DefaultParams()
	require.True(t, p.MinDelegation.IsZero())
	require.NoError(t, p.Validate())
	p.MinDelegation = math.NewInt(-1)
	require.Error(t, p.Validate())
}
