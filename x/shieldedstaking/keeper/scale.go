package keeper

import (
	"context"
	"errors"
	"strconv"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/earth-network/earth/x/shieldedstaking/types"
)

// Per-vintage derth scale (v1.6.0).
//
// As a validator auto-compounds rewards, its ERTH-per-derth rate grows
// monotonically. Without rescaling, 1 base unit of derth eventually grows large
// enough to degrade sub-ERTH precision.
//
// Each validator book keeps a monotonically non-decreasing power-of-10
// `scale` (ValidatorState.Scale; 0 means 1). DerthSupply, EpochRate, and
// SlashDebt are denominated at this finest book scale.
//
// Each stake vintage m records its own immutable power-of-10 scale
// VintageScales[v, m] <= book_scale. A raw derth unit of vintage m represents
// exactly (book_scale / scale_m) canonical units of DerthSupply — always an
// exact integer power of 10, so:
//
//   DerthSupply == sum_{m live} VintageSupplies[v, m] * (book_scale / scale_m)
//
// Whenever a new UTC month opens (or at epoch end before any stake enters the
// current month) and B_v / S_v >= 10, maybeBumpScale multiplies the book's
// scale and DerthSupply by the largest power of 10 that keeps the new month's
// rate in [1.0, 10.0) (guaranteeing S_v <= B_v always, so derth can never
// overflow 2^63-1 before ERTH itself would). Existing vintages keep their
// original scale untouched; MsgCheckIn into a newer higher-scale vintage splits
// 1 old derth -> (scale_to / scale_from) new derth with zero circuit changes.

const (
	// maxBookScale caps ValidatorState.Scale at 10^18 so scale * 10 never
	// overflows uint64 (max ~1.84e19).
	maxBookScale uint64 = 1_000_000_000_000_000_000
	// scaleStep is the base multiplier when re-centering a new month's rate
	// into [1.0, 10.0).
	scaleStep uint64 = 10
)

func normalizeScale(s uint64) uint64 {
	if s == 0 {
		return 1
	}
	return s
}

func isValidScale(s uint64) bool {
	if s == 0 {
		return true // proto default => 1
	}
	if s > maxBookScale {
		return false
	}
	for s > 1 {
		if s%10 != 0 {
			return false
		}
		s /= 10
	}
	return s == 1
}

// BookScale returns valoper's current finest derth scale (>= 1).
func (k Keeper) BookScale(ctx context.Context, valoper string) (uint64, error) {
	vs, err := k.ValidatorState(ctx, valoper)
	if err != nil {
		return 0, err
	}
	return normalizeScale(vs.Scale), nil
}

// VintageScale returns the immutable scale of (valoper, vintage):
//   - the stored VintageScales entry if present;
//   - 1 if VintageSupplies already holds supply (pre-v1.6.0 legacy vintage);
//   - otherwise the validator book's current scale (for a fresh empty month).
func (k Keeper) VintageScale(ctx context.Context, valoper string, vintage uint32) (uint64, error) {
	sc, err := k.VintageScales.Get(ctx, collections.Join(valoper, vintage))
	if err == nil {
		return normalizeScale(sc), nil
	}
	if !errors.Is(err, collections.ErrNotFound) {
		return 0, err
	}
	has, err := k.VintageSupplies.Has(ctx, collections.Join(valoper, vintage))
	if err != nil {
		return 0, err
	}
	if has {
		return 1, nil
	}
	return k.BookScale(ctx, valoper)
}

// lockVintageScale fixes (valoper, vintage)'s immutable scale on first use so
// subsequent month bumps can never alter a vintage that has received stake.
func (k Keeper) lockVintageScale(ctx context.Context, valoper string, vintage uint32) (uint64, error) {
	key := collections.Join(valoper, vintage)
	sc, err := k.VintageScales.Get(ctx, key)
	if err == nil {
		return normalizeScale(sc), nil
	}
	if !errors.Is(err, collections.ErrNotFound) {
		return 0, err
	}
	sc, err = k.VintageScale(ctx, valoper, vintage)
	if err != nil {
		return 0, err
	}
	if err := k.VintageScales.Set(ctx, key, sc); err != nil {
		return 0, err
	}
	return sc, nil
}

// vintageFactor returns bookScale / vintageScale: how many canonical book units
// 1 raw derth of (valoper, vintage) represents. Always an exact power of 10 >= 1.
func (k Keeper) vintageFactor(ctx context.Context, valoper string, vintage uint32) (uint64, error) {
	bs, err := k.BookScale(ctx, valoper)
	if err != nil {
		return 0, err
	}
	vs, err := k.VintageScale(ctx, valoper, vintage)
	if err != nil {
		return 0, err
	}
	return scaleRatio(bs, vs, valoper, vintage)
}

func scaleRatio(hi, lo uint64, valoper string, vintage uint32) (uint64, error) {
	hi, lo = normalizeScale(hi), normalizeScale(lo)
	if hi < lo || hi%lo != 0 {
		return 0, types.ErrInvariant.Wrapf("%s/%d: book scale %d is not a multiple of vintage scale %d", valoper, vintage, hi, lo)
	}
	return hi / lo, nil
}

// maybeBumpScale increases valoper's book scale by the largest power of 10 that
// keeps the new month's rate in [1.0, 10.0) whenever month `cur` has no stake
// and no locked scale yet. Called in BeginBlock when a new UTC month begins and
// in processValidator at epoch end, never mid-tx.
func (k Keeper) maybeBumpScale(ctx context.Context, valoper string, cur uint32) error {
	key := collections.Join(valoper, cur)
	if has, err := k.VintageSupplies.Has(ctx, key); err != nil || has {
		return err
	}
	if has, err := k.VintageScales.Has(ctx, key); err != nil || has {
		return err
	}
	vs, err := k.ValidatorState(ctx, valoper)
	if err != nil {
		return err
	}
	if !vs.DerthSupply.IsPositive() {
		return nil
	}
	b, s, err := k.Backing(ctx, valoper)
	if err != nil {
		return err
	}
	if !s.IsPositive() || !b.IsPositive() {
		return nil
	}
	curScale := normalizeScale(vs.Scale)
	mult := uint64(1)
	scaledS := s
	for curScale <= maxBookScale/scaleStep && mult <= maxBookScale/scaleStep {
		nextS := scaledS.MulRaw(int64(scaleStep))
		if nextS.GT(b) {
			break
		}
		scaledS = nextS
		mult *= scaleStep
		curScale *= scaleStep
	}
	if mult == 1 {
		return nil
	}
	// Checkpoint at the OLD scale before mutating DerthSupply and Scale so open
	// gov snapshots see their exact pre-bump supply & scale.
	if err := k.checkpointSupply(ctx, &vs); err != nil {
		return err
	}
	vs.Scale = curScale
	vs.DerthSupply = vs.DerthSupply.MulRaw(int64(mult))
	if !vs.SlashDebt.IsNil() && vs.SlashDebt.IsPositive() {
		vs.SlashDebt = vs.SlashDebt.MulRaw(int64(mult))
	}
	if !vs.EpochRate.IsNil() && vs.EpochRate.IsPositive() {
		vs.EpochRate = vs.EpochRate.QuoInt64(int64(mult))
	}
	if err := k.Validators.Set(ctx, valoper, vs); err != nil {
		return err
	}
	if err := k.VintageScales.Set(ctx, key, curScale); err != nil {
		return err
	}
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(
		"shieldedstaking_scale_bump",
		sdk.NewAttribute(types.AttributeKeyValidator, valoper),
		sdk.NewAttribute(types.AttributeKeyVintage, strconv.FormatUint(uint64(cur), 10)),
		sdk.NewAttribute("scale", strconv.FormatUint(curScale, 10)),
		sdk.NewAttribute("multiplier", strconv.FormatUint(mult, 10)),
	))
	return nil
}

// derthForScaled is the most raw derth of a vintage with factor = bookScale/vScale
// that `amount` uerth buys: floor(amount * S / (B * factor)), or floor(amount / factor) when S == 0.
func derthForScaled(amount, backing, supply math.Int, factor uint64) (math.Int, error) {
	if !supply.IsPositive() {
		if factor > 1 {
			return amount.QuoRaw(int64(factor)), nil
		}
		return amount, nil
	}
	if !backing.IsPositive() {
		return math.Int{}, types.ErrValidator.Wrap("validator's derth is backed by nothing (slashed to zero)")
	}
	return amount.Mul(supply).Quo(backing.MulRaw(int64(factor))), nil
}

// valueOfScaled is the ERTH value of `rawDerth` of a vintage with factor = bookScale/vScale:
// floor(rawDerth * factor * B / S).
func valueOfScaled(rawDerth, backing, supply math.Int, factor uint64) math.Int {
	return valueOf(rawDerth.MulRaw(int64(factor)), backing, supply)
}
