package privacy

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	gfr "github.com/consensys/gnark-crypto/ecc/grumpkin/fr"
)

// Orchard-style diversified shielded addresses & strictly read-only viewing keys (version 0x02).
//
// A shielded address carries an 11-byte diversifier d, a 32-byte compressed
// Grumpkin diversified transmission key pk_d = [ivk] * g_d (where
// g_d = HashToPoint(TagDiv, Fr(d))), and a 32-byte compressed Grumpkin
// diversified message-signing key auth_d = msg_pk + [t_d] * G_MSG:
//
//	bech32m(hrp "erthz", 8-to-5-bit(0x02 || d (11) || CompressPoint(pk_d) (32) || CompressPoint(auth_d) (32)))
//
// 76 payload bytes -> 134 Bech32m characters (no BIP-173 90-char cap).
// Version 0x02 is the sole accepted version on genesis.

const (
	// AddressHRP is the shielded address's human-readable part, distinct
	// from the transparent "earth".
	AddressHRP = "erthz"
	// AddressVersion is the sole accepted shielded address payload version.
	AddressVersion byte = 0x02
	// DiversifierBytes is the byte length of an Orchard diversifier (88 bits).
	DiversifierBytes = 11
	// AddressPayloadBytes is 1 (version) + 11 (d) + 32 (compressed pk_d) + 32 (compressed auth_d) = 76.
	AddressPayloadBytes = 1 + DiversifierBytes + 32 + 32

	// FVKHRP is the Orchard full viewing key HRP (100% read-only; cannot spend or sign):
	// bech32m("erthfvk", 8->5(0x02 || CompressPoint(ak)(32) || nk(32) || rivk(32) || CompressPoint(msg_pk)(32))) = 129B (221 chars).
	FVKHRP = "erthfvk"
	// FVKPayloadBytes is the byte length of an encoded FullViewingKey payload.
	FVKPayloadBytes = 1 + 32 + 32 + 32 + 32
	// IVKHRP is the incoming viewing key HRP (100% read-only; O(1) incoming note scanning + full address derivation):
	// bech32m("erthivk", 8->5(0x02 || dk(32) || ivk(32) || CompressPoint(msg_pk)(32))) = 97B (170 chars).
	IVKHRP = "erthivk"
	// IVKPayloadBytes is the byte length of an encoded IncomingViewingKey payload.
	IVKPayloadBytes = 1 + 32 + 32 + 32
	// OVKHRP is the outgoing viewing key HRP (recovers sent notes only):
	// bech32m("erthovk", 8->5(0x02 || ovk(32))) = 33B (67 chars).
	OVKHRP = "erthovk"
	// PaymentDisclosureHRP is the per-transaction payment proof HRP:
	// bech32m("erthpay", 8->5(0x02 || tx_hash(32) || action_idx(u16 BE) || recipient_payload(76) || esk(32))) = 143B (243 chars).
	PaymentDisclosureHRP = "erthpay"
	// PaymentDisclosurePayloadBytes is the byte length of an encoded PaymentDisclosure payload.
	PaymentDisclosurePayloadBytes = 1 + 32 + 2 + AddressPayloadBytes + 32
	// ViewingKeyVersion is the sole accepted version for viewing keys and disclosures.
	ViewingKeyVersion byte = 0x02
)

// ShieldedAddress is a diversified shielded receiving address (d, pk_d, auth_d).
type ShieldedAddress struct {
	Diversifier [DiversifierBytes]byte
	PkD         [32]byte // CompressPoint(pk_d), canonical non-infinity Grumpkin point
	AuthD       [32]byte // CompressPoint(auth_d), canonical non-infinity Grumpkin point
}

// NewShieldedAddress builds a ShieldedAddress from (d, pk_d point, auth_d point).
func NewShieldedAddress(d [DiversifierBytes]byte, pkD, authD Point) (ShieldedAddress, error) {
	pkComp, err := CompressPoint(pkD)
	if err != nil {
		return ShieldedAddress{}, fmt.Errorf("pk_d: %w", err)
	}
	authComp, err := CompressPoint(authD)
	if err != nil {
		return ShieldedAddress{}, fmt.Errorf("auth_d: %w", err)
	}
	return ShieldedAddress{Diversifier: d, PkD: pkComp, AuthD: authComp}, nil
}

// DiversifiedOwnerPK returns dpk = H(TAG_DPK, g_d.x, g_d.y, pk_d.x, pk_d.y)
// after validating that PkD decompresses to a canonical non-infinity point.
func (a ShieldedAddress) DiversifiedOwnerPK() (fr.Element, error) {
	pkDPt, err := DecompressPoint(a.PkD[:])
	if err != nil {
		return fr.Element{}, fmt.Errorf("shielded address: pk_d: %w", err)
	}
	gD := DiversifyBase(a.Diversifier)
	gx, gy := XY(gD)
	px, py := XY(pkDPt)
	return DiversifiedOwnerPK(gx, gy, px, py), nil
}

// Payload returns the 76-byte raw address payload: 0x02 || d (11) || pk_d (32) || auth_d (32).
func (a ShieldedAddress) Payload() []byte {
	payload := make([]byte, 0, AddressPayloadBytes)
	payload = append(payload, AddressVersion)
	payload = append(payload, a.Diversifier[:]...)
	payload = append(payload, a.PkD[:]...)
	payload = append(payload, a.AuthD[:]...)
	return payload
}

// Encode is the address's canonical lowercase bech32m text form (134 chars).
func (a ShieldedAddress) Encode() string {
	data, _ := convertBits(a.Payload(), 8, 5, true)
	return bech32mEncode(AddressHRP, data)
}

func (a ShieldedAddress) String() string { return a.Encode() }

func decodeAddressPayload(payload []byte) (ShieldedAddress, error) {
	if len(payload) != AddressPayloadBytes {
		return ShieldedAddress{}, fmt.Errorf("%d payload bytes, want %d", len(payload), AddressPayloadBytes)
	}
	if payload[0] != AddressVersion {
		return ShieldedAddress{}, fmt.Errorf("unknown version %#x", payload[0])
	}
	const pkStart = 1 + DiversifierBytes
	const authStart = pkStart + 32
	if _, err := DecompressPoint(payload[pkStart:authStart]); err != nil {
		return ShieldedAddress{}, fmt.Errorf("pk_d: %w", err)
	}
	if _, err := DecompressPoint(payload[authStart:AddressPayloadBytes]); err != nil {
		return ShieldedAddress{}, fmt.Errorf("auth_d: %w", err)
	}
	var a ShieldedAddress
	copy(a.Diversifier[:], payload[1:pkStart])
	copy(a.PkD[:], payload[pkStart:authStart])
	copy(a.AuthD[:], payload[authStart:AddressPayloadBytes])
	return a, nil
}

// DecodeShieldedAddress parses a canonical diversified shielded address:
// hrp "erthz", valid bech32m checksum, all one case, version 0x02, 76 payload
// bytes with no stray padding, and canonical compressed non-infinity pk_d and auth_d.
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
	a, err := decodeAddressPayload(payload)
	if err != nil {
		return ShieldedAddress{}, fmt.Errorf("shielded address: %w", err)
	}
	return a, nil
}

// ---- Viewing Keys (FVK / IVK / OVK) & Per-Tx Payment Disclosure -------------

// FullViewingKey grants full strictly read-only visibility (incoming notes
// across all diversifiers, spends via nullifiers, outgoing notes via ovk,
// stake notes, and full diversified address derivation) with neither spend
// authority (no ask) nor off-chain signing authority (no msg_sk).
type FullViewingKey struct {
	AK    Point
	NK    fr.Element
	RIVK  fr.Element
	MsgPK Point
}

// OwnerPK derives owner_pk = H(TAG_OWNER, ak.x, ak.y, nk).
func (k FullViewingKey) OwnerPK() fr.Element {
	akX, akY := XY(k.AK)
	return OwnerPK(akX, akY, k.NK)
}

// IVK derives ivk = H(TAG_IVK, owner_pk, rivk).
func (k FullViewingKey) IVK() fr.Element { return DeriveIVK(k.OwnerPK(), k.RIVK) }

// DK derives the 32-byte diversifier key from (ak, nk, rivk).
func (k FullViewingKey) DK() ([32]byte, error) { return DeriveDK(k.AK, k.NK, k.RIVK) }

// OVK derives the 32-byte outgoing viewing key from (ak, nk, rivk).
func (k FullViewingKey) OVK() ([32]byte, error) { return DeriveOVK(k.AK, k.NK, k.RIVK) }

// Incoming returns the derived IncomingViewingKey (drops ak, nk, ovk).
func (k FullViewingKey) Incoming() (IncomingViewingKey, error) {
	ivk := k.IVK()
	if ivk.IsZero() {
		return IncomingViewingKey{}, ErrZeroIVK
	}
	if _, err := CompressPoint(k.MsgPK); err != nil {
		return IncomingViewingKey{}, fmt.Errorf("fvk: msg_pk: %w", err)
	}
	dk, err := k.DK()
	if err != nil {
		return IncomingViewingKey{}, err
	}
	return IncomingViewingKey{DK: dk, IVK: ivk, MsgPK: k.MsgPK}, nil
}

// Outgoing returns the derived OutgoingViewingKey.
func (k FullViewingKey) Outgoing() (OutgoingViewingKey, error) {
	ovk, err := k.OVK()
	if err != nil {
		return OutgoingViewingKey{}, err
	}
	return OutgoingViewingKey{OVK: ovk}, nil
}

// Address derives the diversified shielded address for diversifier d.
func (k FullViewingKey) Address(d [DiversifierBytes]byte) (ShieldedAddress, error) {
	in, err := k.Incoming()
	if err != nil {
		return ShieldedAddress{}, err
	}
	return in.Address(d)
}

// HandleAddress derives the wallet's @handle receiving address for epoch.
func (k FullViewingKey) HandleAddress(epoch uint32) (ShieldedAddress, error) {
	in, err := k.Incoming()
	if err != nil {
		return ShieldedAddress{}, err
	}
	return in.HandleAddress(epoch)
}

// ReceiveAddress derives the wallet's sequential receive address at index.
func (k FullViewingKey) ReceiveAddress(index uint64) (ShieldedAddress, error) {
	in, err := k.Incoming()
	if err != nil {
		return ShieldedAddress{}, err
	}
	return in.ReceiveAddress(index)
}

// OriginAddress derives the per-origin diversified address for a web app.
func (k FullViewingKey) OriginAddress(origin string, epoch uint32) (ShieldedAddress, error) {
	in, err := k.Incoming()
	if err != nil {
		return ShieldedAddress{}, err
	}
	return in.OriginAddress(origin, epoch)
}

// Encode encodes k as bech32m("erthfvk", 0x02 || CompressPoint(ak) || nk || rivk || CompressPoint(msg_pk)).
func (k FullViewingKey) Encode() (string, error) {
	akComp, err := CompressPoint(k.AK)
	if err != nil {
		return "", fmt.Errorf("fvk: ak: %w", err)
	}
	msgPKComp, err := CompressPoint(k.MsgPK)
	if err != nil {
		return "", fmt.Errorf("fvk: msg_pk: %w", err)
	}
	ivk := k.IVK()
	if ivk.IsZero() {
		return "", fmt.Errorf("fvk: %w", ErrZeroIVK)
	}
	payload := make([]byte, 0, FVKPayloadBytes)
	payload = append(payload, ViewingKeyVersion)
	payload = append(payload, akComp[:]...)
	payload = append(payload, FieldBytes(k.NK)...)
	payload = append(payload, FieldBytes(k.RIVK)...)
	payload = append(payload, msgPKComp[:]...)
	data, _ := convertBits(payload, 8, 5, true)
	return bech32mEncode(FVKHRP, data), nil
}

// DecodeFullViewingKey parses an "erthfvk1..." full viewing key (129 payload bytes).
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
	if len(payload) != FVKPayloadBytes {
		return FullViewingKey{}, fmt.Errorf("fvk: %d payload bytes, want %d", len(payload), FVKPayloadBytes)
	}
	if payload[0] != ViewingKeyVersion {
		return FullViewingKey{}, fmt.Errorf("fvk: unknown version %#x", payload[0])
	}
	ak, err := DecompressPoint(payload[1:33])
	if err != nil {
		return FullViewingKey{}, fmt.Errorf("fvk: ak: %w", err)
	}
	nk, err := FieldFromBytes(payload[33:65])
	if err != nil {
		return FullViewingKey{}, fmt.Errorf("fvk: nk: %w", err)
	}
	rivk, err := FieldFromBytes(payload[65:97])
	if err != nil {
		return FullViewingKey{}, fmt.Errorf("fvk: rivk: %w", err)
	}
	msgPK, err := DecompressPoint(payload[97:129])
	if err != nil {
		return FullViewingKey{}, fmt.Errorf("fvk: msg_pk: %w", err)
	}
	out := FullViewingKey{AK: ak, NK: nk, RIVK: rivk, MsgPK: msgPK}
	ivk := out.IVK()
	if ivk.IsZero() {
		return FullViewingKey{}, fmt.Errorf("fvk: %w", ErrZeroIVK)
	}
	return out, nil
}

// IncomingViewingKey grants strictly read-only O(1) incoming note detection
// across all diversifiers and unlimited full diversified address derivation
// without exposing nk, ovk, ask, or msg_sk.
type IncomingViewingKey struct {
	DK    [32]byte
	IVK   fr.Element
	MsgPK Point
}

// Address derives the diversified shielded address for diversifier d.
func (k IncomingViewingKey) Address(d [DiversifierBytes]byte) (ShieldedAddress, error) {
	pkD, err := DiversifyPK(DiversifyBase(d), k.IVK)
	if err != nil {
		return ShieldedAddress{}, err
	}
	authD, err := DiversifyAuthPK(k.MsgPK, k.DK, d)
	if err != nil {
		return ShieldedAddress{}, err
	}
	return NewShieldedAddress(d, pkD, authD)
}

// HandleAddress derives the wallet's @handle receiving address for epoch.
func (k IncomingViewingKey) HandleAddress(epoch uint32) (ShieldedAddress, error) {
	return k.Address(HandleDiversifier(k.DK, epoch))
}

// ReceiveAddress derives the wallet's sequential receive address at index.
func (k IncomingViewingKey) ReceiveAddress(index uint64) (ShieldedAddress, error) {
	return k.Address(IndexDiversifier(k.DK, index))
}

// OriginAddress derives the per-origin diversified address for a web app.
func (k IncomingViewingKey) OriginAddress(origin string, epoch uint32) (ShieldedAddress, error) {
	return k.Address(OriginDiversifier(k.DK, origin, epoch))
}

// OwnsAddress reports whether addr belongs to this incoming viewing key
// (checking both CompressPoint([ivk] * g_d) == addr.PkD and
// CompressPoint(msg_pk + [t_d] * G_MSG) == addr.AuthD) in O(1) without a lookup table.
func (k IncomingViewingKey) OwnsAddress(addr ShieldedAddress) bool {
	if k.IVK.IsZero() {
		return false
	}
	derived, err := k.Address(addr.Diversifier)
	return err == nil && derived == addr
}

// Encode encodes k as bech32m("erthivk", 0x02 || dk(32) || ivk(32) || CompressPoint(msg_pk)(32)).
func (k IncomingViewingKey) Encode() (string, error) {
	if k.IVK.IsZero() {
		return "", fmt.Errorf("ivk: %w", ErrZeroIVK)
	}
	msgPKComp, err := CompressPoint(k.MsgPK)
	if err != nil {
		return "", fmt.Errorf("ivk: msg_pk: %w", err)
	}
	payload := make([]byte, 0, IVKPayloadBytes)
	payload = append(payload, ViewingKeyVersion)
	payload = append(payload, k.DK[:]...)
	payload = append(payload, FieldBytes(k.IVK)...)
	payload = append(payload, msgPKComp[:]...)
	data, _ := convertBits(payload, 8, 5, true)
	return bech32mEncode(IVKHRP, data), nil
}

// DecodeIncomingViewingKey parses an "erthivk1..." incoming viewing key (97 payload bytes).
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
	if len(payload) != IVKPayloadBytes {
		return IncomingViewingKey{}, fmt.Errorf("ivk: %d payload bytes, want %d", len(payload), IVKPayloadBytes)
	}
	if payload[0] != ViewingKeyVersion {
		return IncomingViewingKey{}, fmt.Errorf("ivk: unknown version %#x", payload[0])
	}
	ivk, err := FieldFromBytes(payload[33:65])
	if err != nil {
		return IncomingViewingKey{}, fmt.Errorf("ivk: %w", err)
	}
	if ivk.IsZero() {
		return IncomingViewingKey{}, fmt.Errorf("ivk: %w", ErrZeroIVK)
	}
	msgPK, err := DecompressPoint(payload[65:97])
	if err != nil {
		return IncomingViewingKey{}, fmt.Errorf("ivk: msg_pk: %w", err)
	}
	var out IncomingViewingKey
	copy(out.DK[:], payload[1:33])
	out.IVK = ivk
	out.MsgPK = msgPK
	return out, nil
}

// OutgoingViewingKey recovers outgoing payments via Action.OutCiphertext.
type OutgoingViewingKey struct {
	OVK [32]byte
}

// Encode encodes k as bech32m("erthovk", 0x02 || ovk(32)).
func (k OutgoingViewingKey) Encode() string {
	payload := make([]byte, 0, 33)
	payload = append(payload, ViewingKeyVersion)
	payload = append(payload, k.OVK[:]...)
	data, _ := convertBits(payload, 8, 5, true)
	return bech32mEncode(OVKHRP, data)
}

func (k OutgoingViewingKey) String() string { return k.Encode() }

// DecodeOutgoingViewingKey parses an "erthovk1..." outgoing viewing key (33 payload bytes).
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
// to a specific diversified recipient without disclosing any viewing key:
// revealing esk lets a verifier compute shared = CompressPoint([esk] * pk_d),
// decrypt the action's 676B note ciphertext, check DeriveEsk(rseed, d, rho) == esk,
// check CompressPoint([esk] * g_d) == epk, check d == recipient.Diversifier,
// and check cm == CM(...).
type PaymentDisclosure struct {
	TxHash    [32]byte
	ActionIdx uint16
	Recipient ShieldedAddress
	Esk       gfr.Element
}

// VerifyNote decrypts ct using p.Esk and p.Recipient.(PkD, AuthD), and checks
// that the recovered address equals p.Recipient.
func (p PaymentDisclosure) VerifyNote(ct []byte, cm fr.Element) (NotePlaintext, error) {
	n, gotAddr, err := DecryptNoteWithEsk(ct, cm, p.Recipient.PkD, p.Recipient.AuthD, p.Esk)
	if err != nil {
		return NotePlaintext{}, err
	}
	if gotAddr != p.Recipient {
		return NotePlaintext{}, errors.New("payment disclosure: recipient address mismatch")
	}
	return n, nil
}

// Encode encodes p as bech32m("erthpay", 0x02 || tx_hash(32) || action_idx(2) || recipient_payload(76) || esk(32)).
func (p PaymentDisclosure) Encode() (string, error) {
	if _, err := DecompressPoint(p.Recipient.PkD[:]); err != nil {
		return "", fmt.Errorf("payment disclosure: recipient pk_d: %w", err)
	}
	if _, err := DecompressPoint(p.Recipient.AuthD[:]); err != nil {
		return "", fmt.Errorf("payment disclosure: recipient auth_d: %w", err)
	}
	if p.Esk.IsZero() {
		return "", errors.New("payment disclosure: zero esk")
	}
	eskBytes := p.Esk.Bytes()
	payload := make([]byte, 0, PaymentDisclosurePayloadBytes)
	payload = append(payload, ViewingKeyVersion)
	payload = append(payload, p.TxHash[:]...)
	payload = binary.BigEndian.AppendUint16(payload, p.ActionIdx)
	payload = append(payload, p.Recipient.Payload()...)
	payload = append(payload, eskBytes[:]...)
	data, _ := convertBits(payload, 8, 5, true)
	return bech32mEncode(PaymentDisclosureHRP, data), nil
}

// DecodePaymentDisclosure parses an "erthpay1..." per-tx payment disclosure (143 payload bytes).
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
	if len(payload) != PaymentDisclosurePayloadBytes {
		return PaymentDisclosure{}, fmt.Errorf("payment disclosure: %d payload bytes, want %d", len(payload), PaymentDisclosurePayloadBytes)
	}
	if payload[0] != ViewingKeyVersion {
		return PaymentDisclosure{}, fmt.Errorf("payment disclosure: unknown version %#x", payload[0])
	}
	const recipientStart = 35
	const eskStart = recipientStart + AddressPayloadBytes
	recipient, err := decodeAddressPayload(payload[recipientStart:eskStart])
	if err != nil {
		return PaymentDisclosure{}, fmt.Errorf("payment disclosure: recipient: %w", err)
	}
	var esk gfr.Element
	if err := esk.SetBytesCanonical(payload[eskStart:PaymentDisclosurePayloadBytes]); err != nil || esk.IsZero() {
		return PaymentDisclosure{}, errors.New("payment disclosure: invalid esk scalar")
	}
	var out PaymentDisclosure
	copy(out.TxHash[:], payload[1:33])
	out.ActionIdx = binary.BigEndian.Uint16(payload[33:35])
	out.Recipient = recipient
	out.Esk = esk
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
