package privacy

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
)

// A shielded address is what a sender needs to pay a note to its owner:
// owner_pk (the note's pc commits to it) and ek_pub (the note's ciphertext is
// encrypted to it). The chain never parses one — it sees only pcs — but every
// wallet, tool and test must agree on the text form, so it is defined once,
// here:
//
//	bech32m(hrp "erthz", 8-to-5-bit(0x01 || owner_pk (32) || ek_pub (32)))
//
// with the BIP-350 checksum and without BIP-173's 90-character cap (the
// address is 116 characters; the cap exists for error *location*, and the
// checksum still detects errors at this length). owner_pk is a canonical
// BN254 scalar, big-endian; ek_pub an X25519 public key. 0x01 is the
// version byte: a decoder refuses any other.

const (
	// AddressHRP is the shielded address's human-readable part, distinct
	// from the transparent "earth".
	AddressHRP = "erthz"
	// AddressVersion is the one payload version defined.
	AddressVersion byte = 0x01

	// FVKHRP is the Orchard-grade full viewing key HRP:
	// bech32m("erthfvk", 8->5(0x01 || ak_x(32) || ak_y(32) || nk(32) || ek(32) || ovk(32))).
	FVKHRP = "erthfvk"
	// IVKHRP is the incoming viewing key HRP (sees incoming notes only, no nk/ovk):
	// bech32m("erthivk", 8->5(0x01 || owner_pk(32) || ek(32))).
	IVKHRP = "erthivk"
	// OVKHRP is the outgoing viewing key HRP (recovers sent notes only):
	// bech32m("erthovk", 8->5(0x01 || ovk(32))).
	OVKHRP = "erthovk"
	// PaymentDisclosureHRP is the per-transaction payment proof HRP:
	// bech32m("erthpay", 8->5(0x01 || tx_hash(32) || action_idx(u16 BE) || recipient_payload(65) || esk(32))).
	PaymentDisclosureHRP = "erthpay"
	// ViewingKeyVersion is the payload version for viewing keys and payment disclosures.
	ViewingKeyVersion byte = 0x01
)

// ShieldedAddress is an owner key and an encryption key.
type ShieldedAddress struct {
	OwnerPK fr.Element
	EKPub   [32]byte
}

// Encode is the address's canonical text form.
func (a ShieldedAddress) Encode() string {
	payload := make([]byte, 0, 65)
	payload = append(payload, AddressVersion)
	payload = append(payload, FieldBytes(a.OwnerPK)...)
	payload = append(payload, a.EKPub[:]...)
	data, _ := convertBits(payload, 8, 5, true)
	return bech32mEncode(AddressHRP, data)
}

func (a ShieldedAddress) String() string { return a.Encode() }

// DecodeShieldedAddress parses an address: hrp "erthz", a valid bech32m
// checksum, all one case, version 0x01, exactly 65 payload bytes with no
// stray padding, and a canonical owner_pk.
func DecodeShieldedAddress(s string) (ShieldedAddress, error) {
	hrp, data, err := bech32mDecode(s)
	if err != nil {
		return ShieldedAddress{}, err
	}
	if hrp != AddressHRP {
		return ShieldedAddress{}, fmt.Errorf("shielded address: hrp %q, want %q", hrp, AddressHRP)
	}
	payload, err := convertBits(data, 5, 8, false)
	if err != nil {
		return ShieldedAddress{}, fmt.Errorf("shielded address: %w", err)
	}
	if len(payload) != 65 {
		return ShieldedAddress{}, fmt.Errorf("shielded address: %d payload bytes, want 65", len(payload))
	}
	if payload[0] != AddressVersion {
		return ShieldedAddress{}, fmt.Errorf("shielded address: unknown version %#x", payload[0])
	}
	pk, err := FieldFromBytes(payload[1:33])
	if err != nil {
		return ShieldedAddress{}, fmt.Errorf("shielded address: owner_pk: %w", err)
	}
	var a ShieldedAddress
	a.OwnerPK = pk
	copy(a.EKPub[:], payload[33:])
	return a, nil
}

// isOnGrumpkinNonInfinity checks y^2 == x^3 - 17 over BN254 Fr and (x, y) != (0, 0).
func isOnGrumpkinNonInfinity(x, y fr.Element) bool {
	if x.IsZero() && y.IsZero() {
		return false
	}
	var lhs, rhs, b fr.Element
	lhs.Square(&y)
	rhs.Square(&x).Mul(&rhs, &x)
	b.SetUint64(17)
	rhs.Sub(&rhs, &b)
	return lhs.Equal(&rhs)
}

// ---- Viewing Keys (FVK / IVK / OVK) & Per-Tx Payment Disclosure -------------

// FullViewingKey grants full read-only visibility (incoming notes, spends via
// nullifiers, outgoing notes via ovk, and shielded address derivation) without
// spend authority (no ask).
type FullViewingKey struct {
	AkX fr.Element
	AkY fr.Element
	NK  fr.Element
	EK  [32]byte
	OVK [32]byte
}

// OwnerPK derives owner_pk = H(TAG_OWNER, ak_x, ak_y, nk).
func (k FullViewingKey) OwnerPK() fr.Element { return OwnerPK(k.AkX, k.AkY, k.NK) }

// Incoming returns the derived IncomingViewingKey (drops nk and ovk).
func (k FullViewingKey) Incoming() IncomingViewingKey {
	return IncomingViewingKey{OwnerPK: k.OwnerPK(), EK: k.EK}
}

// Outgoing returns the derived OutgoingViewingKey.
func (k FullViewingKey) Outgoing() OutgoingViewingKey {
	return OutgoingViewingKey{OVK: k.OVK}
}

// Address derives the shielded payment address for this viewing key.
func (k FullViewingKey) Address() (ShieldedAddress, error) {
	pub, err := EKPub(k.EK)
	if err != nil {
		return ShieldedAddress{}, err
	}
	return ShieldedAddress{OwnerPK: k.OwnerPK(), EKPub: pub}, nil
}

// Encode encodes k as bech32m("erthfvk", ...).
func (k FullViewingKey) Encode() string {
	payload := make([]byte, 0, 161)
	payload = append(payload, ViewingKeyVersion)
	payload = append(payload, FieldBytes(k.AkX)...)
	payload = append(payload, FieldBytes(k.AkY)...)
	payload = append(payload, FieldBytes(k.NK)...)
	payload = append(payload, k.EK[:]...)
	payload = append(payload, k.OVK[:]...)
	data, _ := convertBits(payload, 8, 5, true)
	return bech32mEncode(FVKHRP, data)
}

func (k FullViewingKey) String() string { return k.Encode() }

// DecodeFullViewingKey parses an "erthfvk1..." full viewing key.
func DecodeFullViewingKey(s string) (FullViewingKey, error) {
	hrp, data, err := bech32mDecode(s)
	if err != nil {
		return FullViewingKey{}, err
	}
	if hrp != FVKHRP {
		return FullViewingKey{}, fmt.Errorf("fvk: hrp %q, want %q", hrp, FVKHRP)
	}
	payload, err := convertBits(data, 5, 8, false)
	if err != nil {
		return FullViewingKey{}, fmt.Errorf("fvk: %w", err)
	}
	if len(payload) != 161 {
		return FullViewingKey{}, fmt.Errorf("fvk: %d payload bytes, want 161", len(payload))
	}
	if payload[0] != ViewingKeyVersion {
		return FullViewingKey{}, fmt.Errorf("fvk: unknown version %#x", payload[0])
	}
	akX, err := FieldFromBytes(payload[1:33])
	if err != nil {
		return FullViewingKey{}, fmt.Errorf("fvk: ak_x: %w", err)
	}
	akY, err := FieldFromBytes(payload[33:65])
	if err != nil {
		return FullViewingKey{}, fmt.Errorf("fvk: ak_y: %w", err)
	}
	if !isOnGrumpkinNonInfinity(akX, akY) {
		return FullViewingKey{}, errors.New("fvk: ak is not a non-infinity Grumpkin point")
	}
	nk, err := FieldFromBytes(payload[65:97])
	if err != nil {
		return FullViewingKey{}, fmt.Errorf("fvk: nk: %w", err)
	}
	var out FullViewingKey
	out.AkX, out.AkY, out.NK = akX, akY, nk
	copy(out.EK[:], payload[97:129])
	copy(out.OVK[:], payload[129:161])
	return out, nil
}

// IncomingViewingKey grants incoming note detection and address derivation
// without exposing nk (cannot detect spends) or ovk (cannot decrypt sends).
type IncomingViewingKey struct {
	OwnerPK fr.Element
	EK      [32]byte
}

// Address derives the shielded payment address for this IVK.
func (k IncomingViewingKey) Address() (ShieldedAddress, error) {
	pub, err := EKPub(k.EK)
	if err != nil {
		return ShieldedAddress{}, err
	}
	return ShieldedAddress{OwnerPK: k.OwnerPK, EKPub: pub}, nil
}

// Encode encodes k as bech32m("erthivk", ...).
func (k IncomingViewingKey) Encode() string {
	payload := make([]byte, 0, 65)
	payload = append(payload, ViewingKeyVersion)
	payload = append(payload, FieldBytes(k.OwnerPK)...)
	payload = append(payload, k.EK[:]...)
	data, _ := convertBits(payload, 8, 5, true)
	return bech32mEncode(IVKHRP, data)
}

func (k IncomingViewingKey) String() string { return k.Encode() }

// DecodeIncomingViewingKey parses an "erthivk1..." incoming viewing key.
func DecodeIncomingViewingKey(s string) (IncomingViewingKey, error) {
	hrp, data, err := bech32mDecode(s)
	if err != nil {
		return IncomingViewingKey{}, err
	}
	if hrp != IVKHRP {
		return IncomingViewingKey{}, fmt.Errorf("ivk: hrp %q, want %q", hrp, IVKHRP)
	}
	payload, err := convertBits(data, 5, 8, false)
	if err != nil {
		return IncomingViewingKey{}, fmt.Errorf("ivk: %w", err)
	}
	if len(payload) != 65 {
		return IncomingViewingKey{}, fmt.Errorf("ivk: %d payload bytes, want 65", len(payload))
	}
	if payload[0] != ViewingKeyVersion {
		return IncomingViewingKey{}, fmt.Errorf("ivk: unknown version %#x", payload[0])
	}
	pk, err := FieldFromBytes(payload[1:33])
	if err != nil {
		return IncomingViewingKey{}, fmt.Errorf("ivk: owner_pk: %w", err)
	}
	var out IncomingViewingKey
	out.OwnerPK = pk
	copy(out.EK[:], payload[33:65])
	return out, nil
}

// OutgoingViewingKey recovers outgoing payments via Action.OutCiphertext.
type OutgoingViewingKey struct {
	OVK [32]byte
}

// Encode encodes k as bech32m("erthovk", ...).
func (k OutgoingViewingKey) Encode() string {
	payload := make([]byte, 0, 33)
	payload = append(payload, ViewingKeyVersion)
	payload = append(payload, k.OVK[:]...)
	data, _ := convertBits(payload, 8, 5, true)
	return bech32mEncode(OVKHRP, data)
}

func (k OutgoingViewingKey) String() string { return k.Encode() }

// DecodeOutgoingViewingKey parses an "erthovk1..." outgoing viewing key.
func DecodeOutgoingViewingKey(s string) (OutgoingViewingKey, error) {
	hrp, data, err := bech32mDecode(s)
	if err != nil {
		return OutgoingViewingKey{}, err
	}
	if hrp != OVKHRP {
		return OutgoingViewingKey{}, fmt.Errorf("ovk: hrp %q, want %q", hrp, OVKHRP)
	}
	payload, err := convertBits(data, 5, 8, false)
	if err != nil {
		return OutgoingViewingKey{}, fmt.Errorf("ovk: %w", err)
	}
	if len(payload) != 33 {
		return OutgoingViewingKey{}, fmt.Errorf("ovk: %d payload bytes, want 33", len(payload))
	}
	if payload[0] != ViewingKeyVersion {
		return OutgoingViewingKey{}, fmt.Errorf("ovk: unknown version %#x", payload[0])
	}
	var out OutgoingViewingKey
	copy(out.OVK[:], payload[1:33])
	return out, nil
}

// PaymentDisclosure proves a single shielded payment (tx_hash, action_idx)
// to a specific recipient without disclosing any viewing key: revealing esk
// lets a verifier check epk == X25519(esk, G), decrypt the action's note
// ciphertext using X25519(esk, recipient.EKPub), and verify cm == CM(...).
type PaymentDisclosure struct {
	TxHash    [32]byte
	ActionIdx uint16
	Recipient ShieldedAddress
	Esk       [32]byte
}

// Encode encodes p as bech32m("erthpay", ...).
func (p PaymentDisclosure) Encode() string {
	payload := make([]byte, 0, 132)
	payload = append(payload, ViewingKeyVersion)
	payload = append(payload, p.TxHash[:]...)
	payload = binary.BigEndian.AppendUint16(payload, p.ActionIdx)
	payload = append(payload, AddressVersion)
	payload = append(payload, FieldBytes(p.Recipient.OwnerPK)...)
	payload = append(payload, p.Recipient.EKPub[:]...)
	payload = append(payload, p.Esk[:]...)
	data, _ := convertBits(payload, 8, 5, true)
	return bech32mEncode(PaymentDisclosureHRP, data)
}

func (p PaymentDisclosure) String() string { return p.Encode() }

// DecodePaymentDisclosure parses an "erthpay1..." per-tx payment disclosure.
func DecodePaymentDisclosure(s string) (PaymentDisclosure, error) {
	hrp, data, err := bech32mDecode(s)
	if err != nil {
		return PaymentDisclosure{}, err
	}
	if hrp != PaymentDisclosureHRP {
		return PaymentDisclosure{}, fmt.Errorf("payment disclosure: hrp %q, want %q", hrp, PaymentDisclosureHRP)
	}
	payload, err := convertBits(data, 5, 8, false)
	if err != nil {
		return PaymentDisclosure{}, fmt.Errorf("payment disclosure: %w", err)
	}
	if len(payload) != 132 {
		return PaymentDisclosure{}, fmt.Errorf("payment disclosure: %d payload bytes, want 132", len(payload))
	}
	if payload[0] != ViewingKeyVersion {
		return PaymentDisclosure{}, fmt.Errorf("payment disclosure: unknown version %#x", payload[0])
	}
	if payload[35] != AddressVersion {
		return PaymentDisclosure{}, fmt.Errorf("payment disclosure: unknown recipient address version %#x", payload[35])
	}
	pk, err := FieldFromBytes(payload[36:68])
	if err != nil {
		return PaymentDisclosure{}, fmt.Errorf("payment disclosure: recipient owner_pk: %w", err)
	}
	var out PaymentDisclosure
	copy(out.TxHash[:], payload[1:33])
	out.ActionIdx = binary.BigEndian.Uint16(payload[33:35])
	out.Recipient.OwnerPK = pk
	copy(out.Recipient.EKPub[:], payload[68:100])
	copy(out.Esk[:], payload[100:132])
	return out, nil
}

// ---- BIP-350 bech32m, no length cap -----------------------------------------

const bech32Charset = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"

const bech32mConst = 0x2bc830a3

func bech32Polymod(values []byte) uint32 {
	gen := [5]uint32{0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3}
	chk := uint32(1)
	for _, v := range values {
		top := chk >> 25
		chk = (chk&0x1ffffff)<<5 ^ uint32(v)
		for i := 0; i < 5; i++ {
			if (top>>i)&1 == 1 {
				chk ^= gen[i]
			}
		}
	}
	return chk
}

func bech32HRPExpand(hrp string) []byte {
	out := make([]byte, 0, 2*len(hrp)+1)
	for i := 0; i < len(hrp); i++ {
		out = append(out, hrp[i]>>5)
	}
	out = append(out, 0)
	for i := 0; i < len(hrp); i++ {
		out = append(out, hrp[i]&31)
	}
	return out
}

func bech32mEncode(hrp string, data []byte) string {
	values := append(bech32HRPExpand(hrp), data...)
	mod := bech32Polymod(append(values, 0, 0, 0, 0, 0, 0)) ^ bech32mConst
	var sb strings.Builder
	sb.WriteString(hrp)
	sb.WriteByte('1')
	for _, d := range data {
		sb.WriteByte(bech32Charset[d])
	}
	for i := 0; i < 6; i++ {
		sb.WriteByte(bech32Charset[(mod>>(5*(5-i)))&31])
	}
	return sb.String()
}

func bech32mDecode(s string) (string, []byte, error) {
	if strings.ToLower(s) != s && strings.ToUpper(s) != s {
		return "", nil, errors.New("bech32m: mixed case")
	}
	s = strings.ToLower(s)
	pos := strings.LastIndexByte(s, '1')
	if pos < 1 || pos+7 > len(s) {
		return "", nil, errors.New("bech32m: malformed separator or checksum")
	}
	hrp := s[:pos]
	for i := 0; i < len(hrp); i++ {
		if hrp[i] < 33 || hrp[i] > 126 {
			return "", nil, errors.New("bech32m: invalid hrp character")
		}
	}
	data := make([]byte, 0, len(s)-pos-1)
	for i := pos + 1; i < len(s); i++ {
		d := strings.IndexByte(bech32Charset, s[i])
		if d < 0 {
			return "", nil, fmt.Errorf("bech32m: invalid character %q", s[i])
		}
		data = append(data, byte(d))
	}
	if bech32Polymod(append(bech32HRPExpand(hrp), data...)) != bech32mConst {
		return "", nil, errors.New("bech32m: bad checksum")
	}
	return hrp, data[:len(data)-6], nil
}

// convertBits regroups data from fromBits-wide to toBits-wide values. Without
// pad, leftover bits must be fewer than fromBits and all zero.
func convertBits(data []byte, fromBits, toBits uint, pad bool) ([]byte, error) {
	var acc, bits uint
	maxv := uint(1)<<toBits - 1
	out := make([]byte, 0, len(data)*int(fromBits)/int(toBits)+1)
	for _, b := range data {
		if uint(b)>>fromBits != 0 {
			return nil, errors.New("invalid data range")
		}
		acc = acc<<fromBits | uint(b)
		bits += fromBits
		for bits >= toBits {
			bits -= toBits
			out = append(out, byte(acc>>bits&maxv))
		}
	}
	if pad {
		if bits > 0 {
			out = append(out, byte(acc<<(toBits-bits)&maxv))
		}
	} else if bits >= fromBits || acc<<(toBits-bits)&maxv != 0 {
		return nil, errors.New("invalid padding")
	}
	return out, nil
}
