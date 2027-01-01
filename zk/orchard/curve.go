// Package orchard is the chain's half of the Orchard-style shielded bundle
// (ORCHARD_DESIGN.md): Grumpkin points as the action circuit computes them,
// the canonical value bases, value commitments, the binding signature and the
// bundle balance check.
//
// Grumpkin is Noir's embedded curve (std::embedded_curve_ops): y^2 = x^3 - 17
// over the BN254 scalar field, prime order n = the BN254 base-field modulus,
// so every point other than infinity generates the group (cofactor 1).
// Coordinates are therefore BN254 fr elements, exactly the circuits' Field.
// Low-level Grumpkin curve operations live in zk/privacy and are re-exported
// here.
package orchard

import (
	"math/big"
	"sync"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	gfr "github.com/consensys/gnark-crypto/ecc/grumpkin/fr"

	"github.com/earth-network/earth/zk/privacy"
)

// Point is a Grumpkin point in affine coordinates.
type Point = privacy.Point

var (
	// TagGen domain-separates the per-asset value bases (ValueBase).
	TagGen = tag("earth.gen")
	// TagCvR domain-separates the value-commitment randomness base R.
	TagCvR = tag("earth.cv.r")
	// TagBsig domain-separates the binding signature challenge.
	TagBsig = tag("earth.bsig")
	// TagSpendG domain-separates the spend-authorization base G_SPEND.
	TagSpendG = privacy.TagSpendG
	// TagSasig domain-separates the spend-authorization signature challenge.
	TagSasig = tag("earth.sasig")
	// TagBundle domain-separates the bundle digest the sighash binds.
	TagBundle = tag("earth.bundle")
)

func tag(s string) fr.Element {
	var e fr.Element
	e.SetBigInt(new(big.Int).SetBytes([]byte(s)))
	return e
}

// R is the value-commitment randomness base and the binding signature's
// base: HashToPoint(TagCvR, 0). Nothing-up-my-sleeve; no discrete log
// relative to any value base is known.
var R Point

// RCounter is the counter HashToPoint settled on for R.
var RCounter uint32

// GSpend is the spend-authorization base: HashToPoint(TagSpendG, 0).
// Every spend authorization key is ak = ask * GSpend, re-randomized per
// action/proof as rk = ak + alpha * GSpend.
var GSpend = privacy.GSpend

// GSpendCounter is the counter HashToPoint settled on for GSpend.
var GSpendCounter = privacy.GSpendCounter

func init() {
	R, RCounter = HashToPoint(TagCvR, fr.Element{})
}

// SpendAuthKey derives ak = ask * GSpend.
func SpendAuthKey(ask gfr.Element) Point { return Mul(GSpend, ask) }

// RandomizeAK computes rk = ak + alpha * GSpend.
func RandomizeAK(ak Point, alpha fr.Element) Point {
	return Add(ak, Mul(GSpend, ScalarFromField(alpha)))
}

// RandomizeASK computes rsk = ask + alpha mod n.
func RandomizeASK(ask gfr.Element, alpha fr.Element) gfr.Element {
	a := ScalarFromField(alpha)
	var out gfr.Element
	out.Add(&ask, &a)
	return out
}

// HashToPoint is try-and-increment onto Grumpkin (delegated to zk/privacy).
func HashToPoint(t, input fr.Element) (Point, uint32) {
	return privacy.HashToPoint(t, input)
}

// HashToPointAt is HashToPoint's step for one counter.
func HashToPointAt(t, input fr.Element, ctr uint32) (Point, bool) {
	return privacy.HashToPointAt(t, input, ctr)
}

// ValueBase is asset's value base G_a = HashToPoint(TagGen, asset_id), with
// the least counter. A pure function of the asset id, memoized: the chain
// derives the base of every balance it checks rather than storing it.
func ValueBase(asset fr.Element) Point {
	if p, ok := baseCache.Load(asset); ok {
		return p.(Point)
	}
	p, _ := HashToPoint(TagGen, asset)
	baseCache.Store(asset, p)
	return p
}

var baseCache sync.Map

// Canonical reports whether p's y is the canonical root (y <= (p-1)/2).
func Canonical(p Point) bool { return privacy.Canonical(p) }

// XY is p's coordinates as circuit fields ((0,0) for infinity).
func XY(p Point) (fr.Element, fr.Element) { return privacy.XY(p) }

// ErrNotOnCurve is returned for coordinates that are not a Grumpkin point.
var ErrNotOnCurve = privacy.ErrNotOnCurve

// PointFromXY parses circuit coordinates. (0,0) is infinity; anything else
// must satisfy y^2 = x^3 - 17.
func PointFromXY(x, y fr.Element) (Point, error) { return privacy.PointFromXY(x, y) }

// PointFromBytes parses 64 bytes: x || y, each a canonical 32-byte big-endian
// field element.
func PointFromBytes(b []byte) (Point, error) { return privacy.PointFromBytes(b) }

// PointBytes is x || y, 64 bytes.
func PointBytes(p Point) []byte { return privacy.PointBytes(p) }

// ScalarFromField lifts a circuit Field (< r) into the Grumpkin scalar field
// (size n > r), as EmbeddedCurveScalar::from_field does.
func ScalarFromField(e fr.Element) gfr.Element { return privacy.ScalarFromField(e) }

// ScalarU64 is v as a Grumpkin scalar.
func ScalarU64(v uint64) gfr.Element { return privacy.ScalarU64(v) }

// Mul is s*P.
func Mul(p Point, s gfr.Element) Point { return privacy.Mul(p, s) }

// Add is P+Q.
func Add(p, q Point) Point { return privacy.Add(p, q) }

// Sub is P-Q.
func Sub(p, q Point) Point { return privacy.Sub(p, q) }

// Neg is -P.
func Neg(p Point) Point { return privacy.Neg(p) }
