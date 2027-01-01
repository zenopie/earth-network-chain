package types

import (
	"fmt"
	"math/big"

	"cosmossdk.io/core/address"
	errorsmod "cosmossdk.io/errors"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	sdk "github.com/cosmos/cosmos-sdk/types"

	allocationtypes "github.com/earth-network/earth/x/allocation/types"
	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
	"github.com/earth-network/earth/zk/privacy"
)

var (
	_ shieldedtypes.PrivateMsg = (*MsgRegister)(nil)
	_ shieldedtypes.PrivateMsg = (*MsgClaimAnml)(nil)
	_ shieldedtypes.PrivateMsg = (*MsgClaimAnmlDays)(nil)
	_ shieldedtypes.PrivateMsg = (*MsgSetCaretaker)(nil)
	_ shieldedtypes.PrivateMsg = (*MsgBindHandle)(nil)
	_ shieldedtypes.PrivateMsg = (*MsgMoveHandle)(nil)
	_ shieldedtypes.PrivateMsg = (*MsgMoveCaretaker)(nil)

	_ sdk.HasValidateBasic = (*MsgRegister)(nil)
	_ sdk.HasValidateBasic = (*MsgClaimAnml)(nil)
	_ sdk.HasValidateBasic = (*MsgClaimAnmlDays)(nil)
	_ sdk.HasValidateBasic = (*MsgSetCaretaker)(nil)
	_ sdk.HasValidateBasic = (*MsgBindHandle)(nil)
	_ sdk.HasValidateBasic = (*MsgMoveHandle)(nil)
	_ sdk.HasValidateBasic = (*MsgMoveCaretaker)(nil)
)

// MaxPublicSignals bounds a passport proof's public input count in
// ValidateBasic. checkRegistration requires exactly RegisterPublicInputs.
const MaxPublicSignals = 16

// The register (lean_poa) circuit's public inputs, in Noir's order: the pub
// parameters `current_date: pub u32, address: pub Field`, then the returned
// `(nullifier, dsc_key, idc)`. Code, not params: the positions decide which
// value the chain treats as the passport nullifier and which as the identity,
// and a governance swap of the two (which no validation can tell from a
// legitimate relayout) let one passport register any number of times (audit
// R3-C3). A circuit with another layout ships with a chain release.
const (
	RegisterCurrentDateInput = 0
	RegisterAddressInput     = 1
	RegisterNullifierInput   = 2
	RegisterDscKeyInput      = 3
	RegisterIdcInput         = 4
	RegisterPublicInputs     = 5
)

// MaxDscDerBytes bounds the Document Signer certificate a registration carries.
const MaxDscDerBytes = 8 * 1024

// Field parses a 32-byte canonical field element, wrapping the error.
func Field(what string, b []byte) (fr.Element, error) {
	e, err := privacy.FieldFromBytes(b)
	if err != nil {
		return e, errorsmod.Wrapf(ErrInvalidMsg, "%s: %v", what, err)
	}
	return e, nil
}

// OptionalField is Field for a value that may be absent (empty = 0).
func OptionalField(what string, b []byte) (fr.Element, error) {
	if len(b) == 0 {
		return fr.Element{}, nil
	}
	return Field(what, b)
}

// checkCiphertext checks a minted note's ciphertext: the amount-blind v2
// ciphertext every note the chain mints carries (registration rewards, ANML
// claims), exactly shieldedtypes.BlindCiphertextBytes.
func checkCiphertext(what string, b []byte) error {
	if err := shieldedtypes.CheckBlindCiphertext(what, b); err != nil {
		return errorsmod.Wrap(ErrInvalidMsg, err.Error())
	}
	return nil
}

// ValidateBasic checks a membership proof's shape.
func (m Membership) ValidateBasic() error {
	if err := shieldedtypes.CheckProofLength(m.Proof); err != nil {
		return errorsmod.Wrap(ErrInvalidMembership, err.Error())
	}
	if _, err := Field("membership root", m.Root); err != nil {
		return err
	}
	if _, err := Field("membership nullifier", m.Nullifier); err != nil {
		return err
	}
	return nil
}

// MembershipPublicInputs lays out the membership circuit's public inputs:
// root, scope, nullifier, signal, excluded_dsc, excluded_country,
// max_activation, max_predecessor.
func MembershipPublicInputs(m Membership, scope, signal, excludedDsc, excludedCountry fr.Element, maxActivation, maxPredecessor uint64) [][]byte {
	return [][]byte{
		m.Root,
		privacy.FieldBytes(scope),
		m.Nullifier,
		privacy.FieldBytes(signal),
		privacy.FieldBytes(excludedDsc),
		privacy.FieldBytes(excludedCountry),
		privacy.FieldBytes(privacy.U64(maxActivation)),
		privacy.FieldBytes(privacy.U64(maxPredecessor)),
	}
}

// ParseSignal parses one decimal passport public signal as a canonical field
// element. Anything at or above the modulus is refused: the verifier reduces
// mod p, so n and n+p would verify the same proof while differing byte for
// byte as dedup keys.
func ParseSignal(s string) (fr.Element, error) {
	n, ok := new(big.Int).SetString(s, 10)
	if !ok || n.Sign() < 0 || n.Cmp(fr.Modulus()) >= 0 || n.String() != s {
		return fr.Element{}, ErrBadPublicInputs.Wrapf("bad public signal %q", s)
	}
	var e fr.Element
	e.SetBigInt(n)
	return e, nil
}

// --- MsgRegister ---------------------------------------------------------

// PrivateBundles implements PrivateMsg: the fee bundle.
func (m *MsgRegister) PrivateBundles() []*shieldedtypes.Bundle {
	return []*shieldedtypes.Bundle{&m.Fee}
}

// PrivateFee implements PrivateMsg: the fee bundle's uerth balance.
func (m *MsgRegister) PrivateFee() uint64 { return shieldedtypes.FeeBundleFee(&m.Fee) }

// AffiliateField is the affiliate's place in the registration binding and
// signal: 0 when the registration names no referrer, and
// privacy.AffiliateField(affiliate_handle) = H(TAG_AFFILIATE,
// Bytes(affiliate_handle)) when it does. The referral note is the chain's to
// make (to the handle's registered address), so the handle is all it binds.
func (m *MsgRegister) AffiliateField() (fr.Element, error) {
	if m.AffiliateHandle == "" {
		return fr.Element{}, nil
	}
	if err := ValidateHandle(m.AffiliateHandle); err != nil {
		return fr.Element{}, errorsmod.Wrapf(ErrInvalidMsg, "affiliate_handle: %v", err)
	}
	return privacy.AffiliateField(m.AffiliateHandle), nil
}

// Binding is the value the passport proof's address input must carry on
// chain chainID: zk/privacy.RegistrationBinding(chain_id, idc, pc_anml,
// ciphertext_anml, pc_erth, ciphertext_erth, AffiliateField).
func (m *MsgRegister) Binding(ac address.Codec, chainID string) (fr.Element, error) {
	idc, err := Field("idc", m.Idc)
	if err != nil {
		return fr.Element{}, err
	}
	pcAnml, err := Field("pc_anml", m.PcAnml)
	if err != nil {
		return fr.Element{}, err
	}
	pcErth, err := Field("pc_erth", m.PcErth)
	if err != nil {
		return fr.Element{}, err
	}
	aff, err := m.AffiliateField()
	if err != nil {
		return fr.Element{}, err
	}
	return privacy.RegistrationBinding(chainID, idc, pcAnml, m.CiphertextAnml, pcErth, m.CiphertextErth, aff), nil
}

// SighashFields implements PrivateMsg: idc, pc_anml, Bytes(ciphertext_anml),
// pc_erth, Bytes(ciphertext_erth), AffiliateField, Bytes(signature_algorithm),
// then every public signal in order.
func (m *MsgRegister) SighashFields(ac address.Codec) ([]fr.Element, error) {
	idc, err := Field("idc", m.Idc)
	if err != nil {
		return nil, err
	}
	pcAnml, err := Field("pc_anml", m.PcAnml)
	if err != nil {
		return nil, err
	}
	pcErth, err := Field("pc_erth", m.PcErth)
	if err != nil {
		return nil, err
	}
	aff, err := m.AffiliateField()
	if err != nil {
		return nil, err
	}
	extra := []fr.Element{
		idc, pcAnml, privacy.Bytes(m.CiphertextAnml), pcErth, privacy.Bytes(m.CiphertextErth),
		aff, privacy.Bytes([]byte(m.SignatureAlgorithm)),
	}
	for _, s := range m.PublicSignals {
		e, err := ParseSignal(s)
		if err != nil {
			return nil, err
		}
		extra = append(extra, e)
	}
	return extra, nil
}

// ValidateBasic checks everything that needs no state.
func (m *MsgRegister) ValidateBasic() error {
	if err := shieldedtypes.ValidateFeeOnly(m); err != nil {
		return err
	}
	if err := shieldedtypes.CheckProofLength(m.Proof); err != nil {
		return errorsmod.Wrap(ErrInvalidMsg, err.Error())
	}
	if len(m.PublicSignals) == 0 || len(m.PublicSignals) > MaxPublicSignals {
		return errorsmod.Wrapf(ErrInvalidMsg, "need 1..%d public signals", MaxPublicSignals)
	}
	for _, s := range m.PublicSignals {
		if _, err := ParseSignal(s); err != nil {
			return err
		}
	}
	if len(m.DscDer) > MaxDscDerBytes {
		return errorsmod.Wrapf(ErrInvalidMsg, "dsc_der exceeds %d bytes", MaxDscDerBytes)
	}
	for what, b := range map[string][]byte{"idc": m.Idc, "pc_anml": m.PcAnml, "pc_erth": m.PcErth} {
		if _, err := Field(what, b); err != nil {
			return err
		}
	}
	if _, err := m.AffiliateField(); err != nil {
		return err
	}
	for what, ct := range map[string][]byte{
		"ciphertext_anml": m.CiphertextAnml, "ciphertext_erth": m.CiphertextErth,
	} {
		if err := checkCiphertext(what, ct); err != nil {
			return err
		}
	}
	return nil
}

// --- MsgClaimAnml --------------------------------------------------------

// PrivateBundles implements PrivateMsg: the fee bundle.
func (m *MsgClaimAnml) PrivateBundles() []*shieldedtypes.Bundle {
	return []*shieldedtypes.Bundle{&m.Fee}
}

// PrivateFee implements PrivateMsg: the fee bundle's uerth balance.
func (m *MsgClaimAnml) PrivateFee() uint64 { return shieldedtypes.FeeBundleFee(&m.Fee) }

// SighashFields implements PrivateMsg: day, pc, Bytes(ciphertext).
func (m *MsgClaimAnml) SighashFields(address.Codec) ([]fr.Element, error) {
	pc, err := Field("pc", m.Pc)
	if err != nil {
		return nil, err
	}
	return []fr.Element{privacy.U64(m.Day), pc, privacy.Bytes(m.Ciphertext)}, nil
}

// ValidateBasic checks everything that needs no state.
// MsgClaimAnml is retired (v1.4.0): refused first, so an older wallet always
// learns why.
func (m *MsgClaimAnml) ValidateBasic() error {
	return ErrClaimRetired
}

// --- MsgClaimAnmlDays ----------------------------------------------------

// PrivateBundles implements PrivateMsg: the fee bundle.
func (m *MsgClaimAnmlDays) PrivateBundles() []*shieldedtypes.Bundle {
	return []*shieldedtypes.Bundle{&m.Fee}
}

// PrivateFee implements PrivateMsg: the fee bundle's uerth balance.
func (m *MsgClaimAnmlDays) PrivateFee() uint64 { return shieldedtypes.FeeBundleFee(&m.Fee) }

// SighashFields implements PrivateMsg: first_day, day, pc, Bytes(ciphertext),
// claim root, len(nullifiers), and each nullifier.
func (m *MsgClaimAnmlDays) SighashFields(address.Codec) ([]fr.Element, error) {
	pc, err := Field("pc", m.Pc)
	if err != nil {
		return nil, err
	}
	root, err := Field("claim root", m.Claim.Root)
	if err != nil {
		return nil, err
	}
	out := make([]fr.Element, 0, 6+len(m.Claim.Nullifiers))
	out = append(out, privacy.U64(m.FirstDay), privacy.U64(m.Day), pc, privacy.Bytes(m.Ciphertext), root, privacy.U64(uint64(len(m.Claim.Nullifiers))))
	for i, nf := range m.Claim.Nullifiers {
		e, err := Field(fmt.Sprintf("claim nullifier %d", i), nf)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

// Days is how many days the msg claims: first_day..day. 0 when first_day is
// after day.
func (m *MsgClaimAnmlDays) Days() uint64 {
	if m.FirstDay > m.Day {
		return 0
	}
	return m.Day - m.FirstDay + 1
}

// ValidateBasic checks everything that needs no state: a run of 1 to
// ClaimWindowDays days with a nullifier for each, distinct.
func (m *MsgClaimAnmlDays) ValidateBasic() error {
	if err := shieldedtypes.ValidateFeeOnly(m); err != nil {
		return err
	}
	n := m.Days()
	if n == 0 || n > ClaimWindowDays {
		return errorsmod.Wrapf(ErrInvalidMsg, "first_day %d to day %d is not a run of 1 to %d days", m.FirstDay, m.Day, ClaimWindowDays)
	}
	if err := m.Claim.ValidateBasic(int(n)); err != nil {
		return err
	}
	if _, err := Field("pc", m.Pc); err != nil {
		return err
	}
	return checkCiphertext("ciphertext", m.Ciphertext)
}

// ValidateBasic checks the proof's length and that it carries days distinct
// canonical, nonzero nullifiers (0 marks an unused slot in the circuit).
func (c ClaimProof) ValidateBasic(days int) error {
	if err := shieldedtypes.CheckProofLength(c.Proof); err != nil {
		return errorsmod.Wrap(ErrInvalidMembership, err.Error())
	}
	if _, err := Field("claim root", c.Root); err != nil {
		return err
	}
	if len(c.Nullifiers) != days {
		return errorsmod.Wrapf(ErrInvalidMsg, "%d nullifiers for %d days", len(c.Nullifiers), days)
	}
	seen := make(map[string]struct{}, days)
	for i, nf := range c.Nullifiers {
		e, err := Field(fmt.Sprintf("claim nullifier %d", i), nf)
		if err != nil {
			return err
		}
		if e.IsZero() {
			return errorsmod.Wrapf(ErrInvalidMsg, "claim nullifier %d is 0", i)
		}
		if _, dup := seen[string(nf)]; dup {
			return errorsmod.Wrapf(ErrInvalidMsg, "claim nullifier %d repeats an earlier one", i)
		}
		seen[string(nf)] = struct{}{}
	}
	return nil
}

// ClaimPublicInputs lays out the claim circuit's public inputs: root,
// scopes[ClaimSlots], nullifiers[ClaimSlots], signal, max_activation. scopes holds one scope per nullifier; the slots after
// them are 0 in both.
func ClaimPublicInputs(c ClaimProof, scopes []fr.Element, signal fr.Element, maxActivation uint64) [][]byte {
	var zero fr.Element
	out := make([][]byte, 0, 3+2*ClaimSlots)
	out = append(out, c.Root)
	for i := 0; i < ClaimSlots; i++ {
		s := zero
		if i < len(scopes) {
			s = scopes[i]
		}
		out = append(out, privacy.FieldBytes(s))
	}
	for i := 0; i < ClaimSlots; i++ {
		if i < len(c.Nullifiers) {
			out = append(out, c.Nullifiers[i])
		} else {
			out = append(out, privacy.FieldBytes(zero))
		}
	}
	return append(out, privacy.FieldBytes(signal), privacy.FieldBytes(privacy.U64(maxActivation)))
}

// --- MsgSetCaretaker -----------------------------------------------------

// PrivateBundles implements PrivateMsg: the fee bundle.
func (m *MsgSetCaretaker) PrivateBundles() []*shieldedtypes.Bundle {
	return []*shieldedtypes.Bundle{&m.Fee}
}

// PrivateFee implements PrivateMsg: the fee bundle's uerth balance.
func (m *MsgSetCaretaker) PrivateFee() uint64 { return shieldedtypes.FeeBundleFee(&m.Fee) }

// SighashFields implements PrivateMsg: option_id then percent per entry,
// followed by membership root, nullifier and max_predecessor.
func (m *MsgSetCaretaker) SighashFields(address.Codec) ([]fr.Element, error) {
	root, err := Field("membership root", m.Membership.Root)
	if err != nil {
		return nil, err
	}
	nf, err := Field("membership nullifier", m.Membership.Nullifier)
	if err != nil {
		return nil, err
	}
	extra := make([]fr.Element, 0, 2*len(m.Percentages)+3)
	for _, w := range m.Percentages {
		extra = append(extra, privacy.U64(w.OptionId), privacy.U64(w.Percent))
	}
	extra = append(extra, root, nf, privacy.U64(m.MaxPredecessor))
	return extra, nil
}

// ValidateBasic checks everything that needs no state. The split itself is
// checked by x/allocation, against the options as they stand.
func (m *MsgSetCaretaker) ValidateBasic() error {
	if err := shieldedtypes.ValidateFeeOnly(m); err != nil {
		return err
	}
	if len(m.Percentages) > allocationtypes.MaxVoterOptions {
		return errorsmod.Wrapf(ErrInvalidMsg, "split across %d options exceeds %d", len(m.Percentages), allocationtypes.MaxVoterOptions)
	}
	return m.Membership.ValidateBasic()
}

// --- MsgBindHandle -------------------------------------------------------

// PrivateBundles implements PrivateMsg: the fee bundle.
func (m *MsgBindHandle) PrivateBundles() []*shieldedtypes.Bundle {
	return []*shieldedtypes.Bundle{&m.Fee}
}

// PrivateFee implements PrivateMsg: the fee bundle's uerth balance.
func (m *MsgBindHandle) PrivateFee() uint64 { return shieldedtypes.FeeBundleFee(&m.Fee) }

// ShieldedAddress is the address the handle is bound to; ok false for a
// release (empty address).
func (m *MsgBindHandle) ShieldedAddress() (privacy.ShieldedAddress, bool, error) {
	if m.Address == "" {
		return privacy.ShieldedAddress{}, false, nil
	}
	a, err := privacy.DecodeShieldedAddress(m.Address)
	if err != nil {
		return a, false, errorsmod.Wrapf(ErrInvalidMsg, "address: %v", err)
	}
	if a.Encode() != m.Address {
		return a, false, errorsmod.Wrap(ErrInvalidMsg, "address is not in its canonical (lowercase) form")
	}
	return a, true, nil
}

// SighashFields implements PrivateMsg: Bytes(handle), Fr(diversifier),
// Bytes(pk_d), Bytes(auth_d) (Bytes of nothing, 0, Bytes of nothing and Bytes
// of nothing for a release), followed by membership root, nullifier and
// max_predecessor.
func (m *MsgBindHandle) SighashFields(address.Codec) ([]fr.Element, error) {
	a, ok, err := m.ShieldedAddress()
	if err != nil {
		return nil, err
	}
	root, err := Field("membership root", m.Membership.Root)
	if err != nil {
		return nil, err
	}
	nf, err := Field("membership nullifier", m.Membership.Nullifier)
	if err != nil {
		return nil, err
	}
	var dField fr.Element
	var pkD, authD []byte
	if ok {
		dField = privacy.DiversifierField(a.Diversifier)
		pkD = a.PkD[:]
		authD = a.AuthD[:]
	}
	return []fr.Element{privacy.Bytes([]byte(m.Handle)), dField, privacy.Bytes(pkD), privacy.Bytes(authD), root, nf, privacy.U64(m.MaxPredecessor)}, nil
}

// ValidateBasic checks everything that needs no state: a handle and an
// address (a bind), or neither (a release).
func (m *MsgBindHandle) ValidateBasic() error {
	if len(m.Address) > MaxShieldedAddressBytes {
		return errorsmod.Wrapf(ErrInvalidMsg, "address exceeds %d bytes", MaxShieldedAddressBytes)
	}
	if (m.Handle == "") != (m.Address == "") {
		return errorsmod.Wrap(ErrInvalidMsg, "a bind names a handle and an address; a release neither")
	}
	if m.Handle != "" {
		if err := ValidateHandle(m.Handle); err != nil {
			return errorsmod.Wrapf(ErrInvalidMsg, "handle: %v", err)
		}
		if _, _, err := m.ShieldedAddress(); err != nil {
			return err
		}
	}
	if err := shieldedtypes.ValidateFeeOnly(m); err != nil {
		return err
	}
	return m.Membership.ValidateBasic()
}

// --- move proofs ---------------------------------------------------------

// ValidateBasic checks the proof's length and that its root and nullifiers
// are canonical field elements, the two nullifiers distinct.
func (m MoveProof) ValidateBasic() error {
	if err := shieldedtypes.CheckProofLength(m.Proof); err != nil {
		return errorsmod.Wrap(ErrInvalidMove, err.Error())
	}
	if _, err := Field("move root", m.Root); err != nil {
		return err
	}
	if _, err := Field("move old_nullifier", m.OldNullifier); err != nil {
		return err
	}
	if _, err := Field("move new_nullifier", m.NewNullifier); err != nil {
		return err
	}
	if string(m.OldNullifier) == string(m.NewNullifier) {
		return errorsmod.Wrap(ErrInvalidMove, "old and new nullifier are the same")
	}
	return nil
}

// MovePublicInputs lays out the move circuit's public inputs: root, scope,
// old_nullifier, new_nullifier, signal.
func MovePublicInputs(m MoveProof, scope, signal fr.Element) [][]byte {
	return [][]byte{m.Root, privacy.FieldBytes(scope), m.OldNullifier, m.NewNullifier, privacy.FieldBytes(signal)}
}

// --- MsgMoveCaretaker ----------------------------------------------------

// PrivateBundles implements PrivateMsg: the fee bundle.
func (m *MsgMoveCaretaker) PrivateBundles() []*shieldedtypes.Bundle {
	return []*shieldedtypes.Bundle{&m.Fee}
}

// PrivateFee implements PrivateMsg: the fee bundle's uerth balance.
func (m *MsgMoveCaretaker) PrivateFee() uint64 { return shieldedtypes.FeeBundleFee(&m.Fee) }

// SighashFields implements PrivateMsg: move root, old_nullifier, new_nullifier.
func (m *MsgMoveCaretaker) SighashFields(address.Codec) ([]fr.Element, error) {
	root, err := Field("move root", m.Move.Root)
	if err != nil {
		return nil, err
	}
	oldNf, err := Field("move old_nullifier", m.Move.OldNullifier)
	if err != nil {
		return nil, err
	}
	newNf, err := Field("move new_nullifier", m.Move.NewNullifier)
	if err != nil {
		return nil, err
	}
	return []fr.Element{root, oldNf, newNf}, nil
}

// ValidateBasic checks everything that needs no state.
func (m *MsgMoveCaretaker) ValidateBasic() error {
	if err := shieldedtypes.ValidateFeeOnly(m); err != nil {
		return err
	}
	return m.Move.ValidateBasic()
}

// --- MsgMoveHandle -------------------------------------------------------

// PrivateBundles implements PrivateMsg: the fee bundle.
func (m *MsgMoveHandle) PrivateBundles() []*shieldedtypes.Bundle {
	return []*shieldedtypes.Bundle{&m.Fee}
}

// PrivateFee implements PrivateMsg: the fee bundle's uerth balance.
func (m *MsgMoveHandle) PrivateFee() uint64 { return shieldedtypes.FeeBundleFee(&m.Fee) }

// SighashFields implements PrivateMsg: Bytes(handle), move root, old_nullifier,
// new_nullifier.
func (m *MsgMoveHandle) SighashFields(address.Codec) ([]fr.Element, error) {
	root, err := Field("move root", m.Move.Root)
	if err != nil {
		return nil, err
	}
	oldNf, err := Field("move old_nullifier", m.Move.OldNullifier)
	if err != nil {
		return nil, err
	}
	newNf, err := Field("move new_nullifier", m.Move.NewNullifier)
	if err != nil {
		return nil, err
	}
	return []fr.Element{privacy.Bytes([]byte(m.Handle)), root, oldNf, newNf}, nil
}

// ValidateBasic checks everything that needs no state.
func (m *MsgMoveHandle) ValidateBasic() error {
	if err := ValidateHandle(m.Handle); err != nil {
		return errorsmod.Wrapf(ErrInvalidMsg, "handle: %v", err)
	}
	if err := shieldedtypes.ValidateFeeOnly(m); err != nil {
		return err
	}
	return m.Move.ValidateBasic()
}

// MaxShieldedAddressBytes bounds a shielded address string in a msg (one is
// 134 characters).
const MaxShieldedAddressBytes = 160

// MembershipStatement is what a membership proof must prove, beyond holding a
// leaf of the identity tree at its root: the chain fixes all of it from the
// msg and its own state, never from the prover.
type MembershipStatement struct {
	Scope       fr.Element
	Signal      fr.Element
	ExcludedDsc fr.Element
	// ExcludedCountry is CountryField of a country whose registrations may
	// not prove, or 0 for none.
	ExcludedCountry fr.Element
	// MaxActivation is the latest activated_at a leaf may carry, in unix
	// seconds. Negative clamps to 0: nobody qualifies. NoBound: any.
	MaxActivation int64
	// MaxPredecessor is the latest predecessor_at a leaf may carry (0: a
	// passport never registered before). Negative clamps to 0: only fresh
	// registrants qualify. NoBound: any.
	MaxPredecessor int64
}

// NoBound is the max_activation / max_predecessor that bounds nothing:
// 2^63 - 1, as a membership public input 0x7fffffffffffffff.
const NoBound int64 = 1<<63 - 1

// BoundInput is a statement bound as the circuit's u64 public input
// (negative: 0).
func BoundInput(b int64) uint64 {
	if b < 0 {
		return 0
	}
	return uint64(b)
}
