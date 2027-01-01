package privacy

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"io"
	"math/big"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/consensys/gnark-crypto/ecc/grumpkin"
	gfp "github.com/consensys/gnark-crypto/ecc/grumpkin/fp"
	gfr "github.com/consensys/gnark-crypto/ecc/grumpkin/fr"
	"golang.org/x/crypto/hkdf"
)

// Point is a Grumpkin point in affine coordinates: y^2 = x^3 - 17 over BN254
// Fr, prime order n (cofactor 1). Infinity is (0, 0).
type Point = grumpkin.G1Affine

var (
	// ErrNotOnCurve is returned for coordinates that are not a Grumpkin point.
	ErrNotOnCurve = errors.New("privacy: not a Grumpkin point")
	// ErrInfinity is returned where a non-infinity Grumpkin point is required.
	ErrInfinity = errors.New("privacy: Grumpkin point is infinity")
	// ErrBadCompressedPoint is returned for a non-canonical or off-curve 32-byte
	// compressed Grumpkin point.
	ErrBadCompressedPoint = errors.New("privacy: invalid compressed Grumpkin point")
	// ErrZeroIVK is returned when a zero incoming viewing key is supplied.
	ErrZeroIVK = errors.New("privacy: ivk must be non-zero")
	// ErrZeroMsgSK is returned when a zero message signing key is supplied.
	ErrZeroMsgSK = errors.New("privacy: msg_sk must be non-zero")
	// ErrBadMessageSig is returned when an earth.sign.v2 signature is invalid.
	ErrBadMessageSig = errors.New("privacy: invalid earth.sign.v2 signature")
)

var (
	// GSpend is the spend-authorization base: HashToPoint(TagSpendG, 0).
	GSpend        Point
	GSpendCounter uint32

	// GStake is the wallet stake ciphertext DH base: HashToPoint(TagStakeG, 0).
	GStake        Point
	GStakeCounter uint32

	// GMsg is the off-chain message signing base: HashToPoint(TagMsgG, 0).
	GMsg        Point
	GMsgCounter uint32
)

func init() {
	GSpend, GSpendCounter = HashToPoint(TagSpendG, fr.Element{})
	GStake, GStakeCounter = HashToPoint(TagStakeG, fr.Element{})
	GMsg, GMsgCounter = HashToPoint(TagMsgG, fr.Element{})
}

func toFp(e fr.Element) gfp.Element {
	b := e.Bytes()
	var out gfp.Element
	if err := out.SetBytesCanonical(b[:]); err != nil {
		panic(err) // identical modulus (BN254 Fr == Grumpkin Fp)
	}
	return out
}

func toFr(e gfp.Element) fr.Element {
	b := e.Bytes()
	var out fr.Element
	if err := out.SetBytesCanonical(b[:]); err != nil {
		panic(err)
	}
	return out
}

// XY returns p's coordinates as BN254 Fr elements ((0,0) for infinity).
func XY(p Point) (fr.Element, fr.Element) { return toFr(p.X), toFr(p.Y) }

// Canonical reports whether p's y is the canonical root (y <= (r-1)/2).
func Canonical(p Point) bool { return !p.Y.LexicographicallyLargest() }

// PointFromXY parses BN254 Fr coordinates into a Grumpkin point ((0,0) is infinity).
func PointFromXY(x, y fr.Element) (Point, error) {
	p := Point{X: toFp(x), Y: toFp(y)}
	if !p.IsOnCurve() {
		return Point{}, ErrNotOnCurve
	}
	return p, nil
}

// PointFromBytes parses 64 uncompressed big-endian coordinate bytes (x || y).
func PointFromBytes(b []byte) (Point, error) {
	if len(b) != 64 {
		return Point{}, ErrNotOnCurve
	}
	x, err := FieldFromBytes(b[:32])
	if err != nil {
		return Point{}, err
	}
	y, err := FieldFromBytes(b[32:])
	if err != nil {
		return Point{}, err
	}
	return PointFromXY(x, y)
}

// PointBytes encodes p as 64 big-endian bytes (x || y).
func PointBytes(p Point) []byte {
	x, y := XY(p)
	return append(FieldBytes(x), FieldBytes(y)...)
}

// CompressPoint encodes a non-infinity Grumpkin point in 32 canonical bytes:
// big-endian x with bit 255 set iff y > (r-1)/2. Because r < 2^254 and
// Grumpkin has odd prime order (no point has y == 0), this is a 1-to-1
// bijection with non-infinity Grumpkin points.
func CompressPoint(p Point) ([32]byte, error) {
	var out [32]byte
	if p.IsInfinity() {
		return out, ErrInfinity
	}
	if !p.IsOnCurve() {
		return out, ErrNotOnCurve
	}
	out = p.X.Bytes()
	if p.Y.LexicographicallyLargest() {
		out[0] |= 0x80
	}
	return out, nil
}

// DecompressPoint parses a 32-byte canonical compressed Grumpkin point.
// Refuses wrong length, set bit 254, non-canonical x >= r, and off-curve x.
func DecompressPoint(b []byte) (Point, error) {
	if len(b) != 32 {
		return Point{}, ErrBadCompressedPoint
	}
	if b[0]&0x40 != 0 {
		return Point{}, ErrBadCompressedPoint
	}
	negY := (b[0] & 0x80) != 0
	var xb [32]byte
	copy(xb[:], b)
	xb[0] &^= 0x80
	var x gfp.Element
	if err := x.SetBytesCanonical(xb[:]); err != nil {
		return Point{}, ErrBadCompressedPoint
	}
	var rhs, seventeen gfp.Element
	rhs.Square(&x).Mul(&rhs, &x)
	seventeen.SetUint64(17)
	rhs.Sub(&rhs, &seventeen)
	if rhs.Legendre() != 1 {
		return Point{}, ErrBadCompressedPoint
	}
	var y gfp.Element
	y.Sqrt(&rhs)
	if y.LexicographicallyLargest() {
		y.Neg(&y)
	}
	if negY {
		y.Neg(&y)
	}
	return Point{X: x, Y: y}, nil
}

// HashToPoint is try-and-increment onto Grumpkin (privacy_core::value::hash_to_point):
// least ctr >= 0 where x = H(t, input, ctr) has x^3 - 17 a quadratic residue,
// returning (x, y) with canonical y <= (r-1)/2.
func HashToPoint(t, input fr.Element) (Point, uint32) {
	for ctr := uint32(0); ; ctr++ {
		if p, ok := HashToPointAt(t, input, ctr); ok {
			return p, ctr
		}
	}
}

// HashToPointAt evaluates one counter step of HashToPoint.
func HashToPointAt(t, input fr.Element, ctr uint32) (Point, bool) {
	x := toFp(H(t, input, U64(uint64(ctr))))
	var rhs, seventeen gfp.Element
	rhs.Square(&x).Mul(&rhs, &x)
	seventeen.SetUint64(17)
	rhs.Sub(&rhs, &seventeen)
	if rhs.Legendre() != 1 {
		return Point{}, false
	}
	var y gfp.Element
	y.Sqrt(&rhs)
	if y.LexicographicallyLargest() {
		y.Neg(&y)
	}
	return Point{X: x, Y: y}, true
}

// ScalarFromField lifts a BN254 Fr element (< r) into the Grumpkin scalar field (n > r).
func ScalarFromField(e fr.Element) gfr.Element {
	var b big.Int
	e.BigInt(&b)
	var s gfr.Element
	s.SetBigInt(&b)
	return s
}

// ScalarU64 returns v as a Grumpkin scalar.
func ScalarU64(v uint64) gfr.Element {
	var s gfr.Element
	s.SetUint64(v)
	return s
}

// FrFromWideBytes reduces an unsigned big-endian byte string modulo r (BN254 Fr).
func FrFromWideBytes(b []byte) fr.Element {
	var e fr.Element
	e.SetBigInt(new(big.Int).SetBytes(b))
	return e
}

// ScalarFromWideBytes reduces an unsigned big-endian byte string modulo n (Grumpkin Fr).
func ScalarFromWideBytes(b []byte) gfr.Element {
	var s gfr.Element
	s.SetBigInt(new(big.Int).SetBytes(b))
	return s
}

// Mul computes [s] * p on Grumpkin.
func Mul(p Point, s gfr.Element) Point {
	var b big.Int
	s.BigInt(&b)
	var out Point
	out.ScalarMultiplication(&p, &b)
	return out
}

// Add computes p + q on Grumpkin.
func Add(p, q Point) Point {
	var out Point
	out.Add(&p, &q)
	return out
}

// Sub computes p - q on Grumpkin.
func Sub(p, q Point) Point {
	var out Point
	out.Sub(&p, &q)
	return out
}

// Neg computes -p on Grumpkin.
func Neg(p Point) Point {
	var out Point
	out.Neg(&p)
	return out
}

// DiversifyBase computes g_d = HashToPoint(TagDiv, Fr(d)).
func DiversifyBase(d [DiversifierBytes]byte) Point {
	p, _ := HashToPoint(TagDiv, DiversifierField(d))
	return p
}

// DiversifyPK computes pk_d = [ivk] * g_d, refusing infinity g_d or zero ivk.
func DiversifyPK(gD Point, ivk fr.Element) (Point, error) {
	if ivk.IsZero() {
		return Point{}, ErrZeroIVK
	}
	if gD.IsInfinity() {
		return Point{}, ErrInfinity
	}
	if !gD.IsOnCurve() {
		return Point{}, ErrNotOnCurve
	}
	return Mul(gD, ScalarFromField(ivk)), nil
}

// StakePK computes pk_stake = [ivk] * G_STAKE for wallet stake ciphertexts.
func StakePK(ivk fr.Element) (Point, error) {
	return DiversifyPK(GStake, ivk)
}

// ---- Orchard key derivation helpers (dk, ovk, diversifier families) ---------

var (
	dkSalt  = []byte("earth.dk.v1")
	ovkSalt = []byte("earth.ovk.v1")
)

func fvkHKDFInfo(ak Point, nk fr.Element) ([]byte, error) {
	if ak.IsInfinity() {
		return nil, ErrInfinity
	}
	if !ak.IsOnCurve() {
		return nil, ErrNotOnCurve
	}
	akX, akY := XY(ak)
	info := make([]byte, 0, 96)
	info = append(info, FieldBytes(akX)...)
	info = append(info, FieldBytes(akY)...)
	info = append(info, FieldBytes(nk)...)
	return info, nil
}

// DeriveDK derives the 32-byte diversifier key:
// HKDF-SHA256(ikm = FieldBytes(rivk), salt = "earth.dk.v1", info = ak.x || ak.y || nk, 32).
func DeriveDK(ak Point, nk, rivk fr.Element) ([32]byte, error) {
	var out [32]byte
	info, err := fvkHKDFInfo(ak, nk)
	if err != nil {
		return out, err
	}
	if _, err := io.ReadFull(hkdf.New(sha256.New, FieldBytes(rivk), dkSalt, info), out[:]); err != nil {
		return out, err
	}
	return out, nil
}

// DeriveOVK derives the 32-byte outgoing viewing key:
// HKDF-SHA256(ikm = FieldBytes(rivk), salt = "earth.ovk.v1", info = ak.x || ak.y || nk, 32).
func DeriveOVK(ak Point, nk, rivk fr.Element) ([32]byte, error) {
	var out [32]byte
	info, err := fvkHKDFInfo(ak, nk)
	if err != nil {
		return out, err
	}
	if _, err := io.ReadFull(hkdf.New(sha256.New, FieldBytes(rivk), ovkSalt, info), out[:]); err != nil {
		return out, err
	}
	return out, nil
}

func hmacDiversifier(dk [32]byte, msg []byte) [DiversifierBytes]byte {
	mac := hmac.New(sha256.New, dk[:])
	mac.Write(msg)
	var d [DiversifierBytes]byte
	copy(d[:], mac.Sum(nil)[:DiversifierBytes])
	return d
}

// HandleDiversifier returns the deterministic 11-byte diversifier for the
// wallet's public @handle address: HMAC-SHA256(dk, "earth.div.handle.v1" || be32(epoch))[:11].
func HandleDiversifier(dk [32]byte, epoch uint32) [DiversifierBytes]byte {
	msg := make([]byte, 0, len("earth.div.handle.v1")+4)
	msg = append(msg, "earth.div.handle.v1"...)
	msg = binary.BigEndian.AppendUint32(msg, epoch)
	return hmacDiversifier(dk, msg)
}

// IndexDiversifier returns the deterministic 11-byte diversifier for receive
// index i: HMAC-SHA256(dk, "earth.div.index.v1" || be64(index))[:11].
func IndexDiversifier(dk [32]byte, index uint64) [DiversifierBytes]byte {
	msg := make([]byte, 0, len("earth.div.index.v1")+8)
	msg = append(msg, "earth.div.index.v1"...)
	msg = binary.BigEndian.AppendUint64(msg, index)
	return hmacDiversifier(dk, msg)
}

// OriginDiversifier returns the deterministic 11-byte diversifier for a web
// origin: HMAC-SHA256(dk, "earth.div.origin.v1" || utf8(origin) || 0x00 || be32(epoch))[:11].
// Unconditionally appending 0x00 || be32(epoch) makes the mapping injective across
// all (origin, epoch) pairs, including origins with numeric ports such as :8080.
func OriginDiversifier(dk [32]byte, origin string, epoch uint32) [DiversifierBytes]byte {
	msg := make([]byte, 0, len("earth.div.origin.v1")+len(origin)+5)
	msg = append(msg, "earth.div.origin.v1"...)
	msg = append(msg, origin...)
	msg = append(msg, 0x00)
	msg = binary.BigEndian.AppendUint32(msg, epoch)
	return hmacDiversifier(dk, msg)
}

// ---- Off-chain message signing ("earth.sign.v2", additive-tweaked auth_d) ---
//
// Each wallet derives a dedicated signing secret msg_sk at
// m/2026'/118'/<account>'/4' with public key msg_pk = [msg_sk] * G_MSG.
// Viewing keys (erthfvk1..., erthivk1...) carry msg_pk (never msg_sk), so they
// are strictly read-only yet can still derive every unlinkable diversified
// receiving address via an additive BIP-32/Taproot-style tweak:
//
//	t_d    = ScalarFromWideBytes(HMAC-SHA512(dk, "earth.auth.tweak.v1" || d [|| ctr]))
//	auth_d = msg_pk + [t_d] * G_MSG      (watch-only derivable from dk + msg_pk)
//	sk_d   = (msg_sk + t_d) mod n        (full wallet only; [sk_d] * G_MSG == auth_d)

// MsgAuthKey computes msg_pk = [msgSK] * G_MSG, refusing zero msgSK.
func MsgAuthKey(msgSK gfr.Element) (Point, error) {
	if msgSK.IsZero() {
		return Point{}, ErrZeroMsgSK
	}
	return Mul(GMsg, msgSK), nil
}

func deriveAuthTweak(dk [32]byte, d [DiversifierBytes]byte, ctr byte) gfr.Element {
	mac := hmac.New(sha512.New, dk[:])
	mac.Write([]byte("earth.auth.tweak.v1"))
	mac.Write(d[:])
	if ctr > 0 {
		mac.Write([]byte{ctr})
	}
	return ScalarFromWideBytes(mac.Sum(nil))
}

// DiversifyAuthPK derives the diversified off-chain signing public key
// auth_d = msg_pk + [t_d] * G_MSG using only watch-only material (msg_pk, dk).
func DiversifyAuthPK(msgPK Point, dk [32]byte, d [DiversifierBytes]byte) (Point, error) {
	if msgPK.IsInfinity() {
		return Point{}, ErrInfinity
	}
	if !msgPK.IsOnCurve() {
		return Point{}, ErrNotOnCurve
	}
	for ctr := 0; ctr < 256; ctr++ {
		tD := deriveAuthTweak(dk, d, byte(ctr))
		authD := Add(msgPK, Mul(GMsg, tD))
		if !authD.IsInfinity() {
			return authD, nil
		}
	}
	panic("privacy: unreachable infinity auth_d after 256 attempts")
}

// DiversifyAuthKey derives the diversified off-chain signing keypair
// (sk_d = msg_sk + t_d mod n, auth_d = [sk_d] * G_MSG) for full wallets.
// Because G_MSG has prime order n and msg_pk = [msg_sk] * G_MSG, sk_d == 0
// iff msg_pk + [t_d] * G_MSG == infinity, so DiversifyAuthKey and
// DiversifyAuthPK always select the exact same counter and auth_d point.
func DiversifyAuthKey(msgSK gfr.Element, dk [32]byte, d [DiversifierBytes]byte) (gfr.Element, Point, error) {
	if msgSK.IsZero() {
		return gfr.Element{}, Point{}, ErrZeroMsgSK
	}
	for ctr := 0; ctr < 256; ctr++ {
		tD := deriveAuthTweak(dk, d, byte(ctr))
		var skD gfr.Element
		skD.Add(&msgSK, &tD)
		if !skD.IsZero() {
			return skD, Mul(GMsg, skD), nil
		}
	}
	panic("privacy: unreachable zero sk_d after 256 attempts")
}

// MessageSigSize is the byte length of an earth.sign.v2 signature:
// CompressPoint(R) (32) || BigEndian32(s) (32).
const MessageSigSize = 64

// SignMessageEnvelope builds the canonical earth.sign.v2 domain-separated message bytes:
//
//	earth.sign.v2\nchain_id:<chainID>\norigin:<origin>\nmessage:<message>
func SignMessageEnvelope(chainID, origin, message string) []byte {
	out := make([]byte, 0, len("earth.sign.v2\nchain_id:")+len(chainID)+len("\norigin:")+len(origin)+len("\nmessage:")+len(message))
	out = append(out, "earth.sign.v2\nchain_id:"...)
	out = append(out, chainID...)
	out = append(out, "\norigin:"...)
	out = append(out, origin...)
	out = append(out, "\nmessage:"...)
	out = append(out, message...)
	return out
}

func validEnvelopeField(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' || s[i] == '\r' {
			return false
		}
	}
	return true
}

func messageSigChallenge(gD, pkD, authD, rPt Point, msgHash fr.Element) gfr.Element {
	gx, gy := XY(gD)
	px, py := XY(pkD)
	ax, ay := XY(authD)
	rx, ry := XY(rPt)
	return ScalarFromField(H(TagMsig, gx, gy, px, py, ax, ay, rx, ry, msgHash))
}

func deterministicMessageNonce(skD gfr.Element, d [DiversifierBytes]byte, pkDComp [32]byte, env []byte) gfr.Element {
	skBytes := skD.Bytes()
	for ctr := 0; ctr < 256; ctr++ {
		h := sha512.New()
		h.Write([]byte("earth.sign.v2.nonce"))
		h.Write(skBytes[:])
		h.Write(d[:])
		h.Write(pkDComp[:])
		h.Write([]byte{byte(ctr)})
		h.Write(env)
		k := ScalarFromWideBytes(h.Sum(nil))
		if !k.IsZero() {
			return k
		}
	}
	panic("privacy: unreachable zero nonce after 256 attempts")
}

// SignMessage produces a deterministic 64-byte earth.sign.v2 Grumpkin Schnorr
// signature under diversified address (d, pk_d = [ivk] * g_d, auth_d = [sk_d] * G_MSG),
// bound to chainID and origin to prevent cross-chain and cross-origin replay.
// Requires msgSK (never present in any viewing key).
func SignMessage(msgSK gfr.Element, dk [32]byte, ivk fr.Element, d [DiversifierBytes]byte, chainID, origin, message string) ([MessageSigSize]byte, error) {
	var sig [MessageSigSize]byte
	if msgSK.IsZero() {
		return sig, ErrZeroMsgSK
	}
	if ivk.IsZero() {
		return sig, ErrZeroIVK
	}
	if !validEnvelopeField(chainID) || !validEnvelopeField(origin) {
		return sig, ErrBadMessageSig
	}
	gD := DiversifyBase(d)
	pkD, err := DiversifyPK(gD, ivk)
	if err != nil {
		return sig, err
	}
	pkDComp, err := CompressPoint(pkD)
	if err != nil {
		return sig, err
	}
	skD, authD, err := DiversifyAuthKey(msgSK, dk, d)
	if err != nil {
		return sig, err
	}
	env := SignMessageEnvelope(chainID, origin, message)
	msgHash := Bytes(env)
	k := deterministicMessageNonce(skD, d, pkDComp, env)
	rPt := Mul(GMsg, k)
	rComp, err := CompressPoint(rPt)
	if err != nil {
		return sig, err
	}
	e := messageSigChallenge(gD, pkD, authD, rPt, msgHash)
	var s gfr.Element
	s.Mul(&e, &skD).Add(&s, &k)
	sb := s.Bytes()
	copy(sig[:32], rComp[:])
	copy(sig[32:], sb[:])
	return sig, nil
}

// VerifyMessage checks a 64-byte earth.sign.v2 signature against addr, chainID, origin, and message.
func VerifyMessage(addr ShieldedAddress, chainID, origin, message string, sig []byte) error {
	if len(sig) != MessageSigSize || !validEnvelopeField(chainID) || !validEnvelopeField(origin) {
		return ErrBadMessageSig
	}
	pkD, err := DecompressPoint(addr.PkD[:])
	if err != nil {
		return ErrBadMessageSig
	}
	authD, err := DecompressPoint(addr.AuthD[:])
	if err != nil {
		return ErrBadMessageSig
	}
	rPt, err := DecompressPoint(sig[:32])
	if err != nil {
		return ErrBadMessageSig
	}
	var s gfr.Element
	if err := s.SetBytesCanonical(sig[32:64]); err != nil {
		return ErrBadMessageSig
	}
	gD := DiversifyBase(addr.Diversifier)
	msgHash := Bytes(SignMessageEnvelope(chainID, origin, message))
	e := messageSigChallenge(gD, pkD, authD, rPt, msgHash)
	lhs := Mul(GMsg, s)
	rhs := Add(rPt, Mul(authD, e))
	if !lhs.Equal(&rhs) {
		return ErrBadMessageSig
	}
	return nil
}
