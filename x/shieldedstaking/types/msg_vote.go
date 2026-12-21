package types

import (
	"encoding/binary"

	"cosmossdk.io/core/address"
	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	v1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"

	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
	"github.com/earth-network/earth/zk/orchard"
	"github.com/earth-network/earth/zk/privacy"
)

// OptionsBytes is, per option: the option as a big-endian u64, then the
// weight's canonical decimal string (math.LegacyDec.String, 18 places)
// prefixed by its length as a big-endian u32. Call after ValidateOptions.
func OptionsBytes(opts []*v1.WeightedVoteOption) []byte {
	var out []byte
	for _, o := range opts {
		w, _ := math.LegacyNewDecFromStr(o.Weight)
		ws := w.String()
		out = binary.BigEndian.AppendUint64(out, uint64(o.Option))
		out = binary.BigEndian.AppendUint32(out, uint32(len(ws)))
		out = append(out, ws...)
	}
	return out
}

// ValidateOptions checks a weighted vote: 1..4 distinct valid options, each
// weight in (0, 1], summing to exactly 1.
func ValidateOptions(opts []*v1.WeightedVoteOption) error {
	if len(opts) == 0 || len(opts) > MaxOptionsPerVote {
		return errorsmod.Wrapf(ErrInvalidMsg, "need 1..%d vote options", MaxOptionsPerVote)
	}
	seen := map[v1.VoteOption]bool{}
	sum := math.LegacyZeroDec()
	for _, o := range opts {
		if o == nil || !v1.ValidVoteOption(o.Option) {
			return errorsmod.Wrap(ErrInvalidMsg, "invalid vote option")
		}
		if seen[o.Option] {
			return errorsmod.Wrap(ErrInvalidMsg, "duplicate vote option")
		}
		seen[o.Option] = true
		w, err := math.LegacyNewDecFromStr(o.Weight)
		if err != nil || !w.IsPositive() || w.GT(math.LegacyOneDec()) {
			return errorsmod.Wrapf(ErrInvalidMsg, "invalid vote weight %q", o.Weight)
		}
		// Only the canonical spelling (LegacyDec.String(): 18 decimals) is
		// accepted. OptionsBytes binds the canonical form, so any other
		// spelling would let a relayer re-encode a vote under a new tx hash
		// without touching its proofs.
		if w.String() != o.Weight {
			return errorsmod.Wrapf(ErrInvalidMsg, "vote weight %q is not canonical (want %q)", o.Weight, w.String())
		}
		sum = sum.Add(w)
	}
	if !sum.Equal(math.LegacyOneDec()) {
		return errorsmod.Wrap(ErrInvalidMsg, "vote weights must sum to 1")
	}
	return nil
}

// VoteWeightSigFigs is how many significant decimal digits a stake vote's
// weight may have. Credited amounts are public (delegate, unlock and
// redelegate events), and a note's amount is one of them when the note holds
// nothing else, so an exact weight could link a vote to the txs that made
// its note, and the same note's votes across proposals. Every wallet rounds
// the weight down to this many digits, and the chain refuses any other, so
// all weights fall in the same buckets (audit 6 C-L3). The circuit asks only
// 0 < weight <= the voted notes' value (a labelled note at amount - exposed +
// retained).
const VoteWeightSigFigs = 3

// RoundVoteWeight rounds w down to VoteWeightSigFigs significant digits.
func RoundVoteWeight(w uint64) uint64 {
	scale := uint64(1)
	for w/scale >= 1000 {
		scale *= 10
	}
	return w / scale * scale
}

// CheckVoteWeight refuses a weight with more than VoteWeightSigFigs
// significant digits.
func CheckVoteWeight(w uint64) error {
	if RoundVoteWeight(w) != w {
		return errorsmod.Wrapf(ErrInvalidMsg, "weight %d has more than %d significant digits (round it down: %d)",
			w, VoteWeightSigFigs, RoundVoteWeight(w))
	}
	return nil
}

// ---- MsgStakeVote ---------------------------------------------------------

// MaxVoteNotes is how many stake notes one vote proof carries (circuits/vote
// MAX_NOTES): every MsgStakeVote has exactly this many vote nullifier slots.
// One note per validator (ORCHARD_DESIGN.md 8.1) needs one; the second
// covers a note made beside a labelled one.
const MaxVoteNotes = 2

func (m *MsgStakeVote) PrivateBundles() []*shieldedtypes.Bundle { return bundle(&m.Bundle) }
func (m *MsgStakeVote) PrivateFee() uint64                      { return shieldedtypes.FeeAfter(m, 0) }

// SighashFields: proposal_id, Bytes(validator), Bytes(OptionsBytes(options)),
// weight, vote_nullifiers[0..MaxVoteNotes-1], debt_root, rk_x, rk_y, then
// U64(vintage) when non-zero.
func (m *MsgStakeVote) SighashFields(address.Codec) ([]fr.Element, error) {
	if len(m.VoteNullifiers) != MaxVoteNotes {
		return nil, errorsmod.Wrapf(ErrInvalidMsg, "a stake vote carries exactly %d vote nullifiers", MaxVoteNotes)
	}
	out := []fr.Element{privacy.U64(m.ProposalId), privacy.Bytes([]byte(m.Validator)),
		privacy.Bytes(OptionsBytes(m.Options)), privacy.U64(m.Weight)}
	for _, b := range m.VoteNullifiers {
		vnf, err := field("vote_nullifier", b)
		if err != nil {
			return nil, err
		}
		out = append(out, vnf)
	}
	root, err := field("debt_root", m.DebtRoot)
	if err != nil {
		return nil, err
	}
	if len(m.Rk) != shieldedtypes.CvBytes {
		return nil, errorsmod.Wrapf(ErrInvalidMsg, "vote rk must be %d bytes", shieldedtypes.CvBytes)
	}
	rkX, err := field("vote rk_x", m.Rk[:32])
	if err != nil {
		return nil, err
	}
	rkY, err := field("vote rk_y", m.Rk[32:])
	if err != nil {
		return nil, err
	}
	return withVintage(append(out, root, rkX, rkY), m.Vintage), nil
}

// ValidateBasic: exactly MaxVoteNotes vote nullifiers, canonical, non-zero
// and distinct (an unused slot carries a padding nullifier, so every vote
// looks the same); a positive weight of at most three significant digits.
func (m *MsgStakeVote) ValidateBasic() error {
	if err := checkValidator(m.Validator); err != nil {
		return err
	}
	if err := positive("weight", m.Weight); err != nil {
		return err
	}
	if err := CheckVoteWeight(m.Weight); err != nil {
		return err
	}
	if err := checkMsgVintage(m.Vintage); err != nil {
		return err
	}
	if err := checkMoves(m, ""); err != nil {
		return err
	}
	if err := shieldedtypes.CheckProofLength(m.Proof); err != nil {
		return errorsmod.Wrapf(ErrInvalidMsg, "vote proof: %v", err)
	}
	if len(m.Rk) != shieldedtypes.CvBytes {
		return errorsmod.Wrapf(ErrInvalidMsg, "vote rk must be %d bytes", shieldedtypes.CvBytes)
	}
	if rk, err := orchard.PointFromBytes(m.Rk); err != nil || rk.IsInfinity() {
		return errorsmod.Wrap(ErrInvalidMsg, "vote rk: invalid spend authorization key")
	}
	if len(m.SpendAuthSig) != orchard.SpendAuthSigSize {
		return errorsmod.Wrapf(ErrInvalidMsg, "vote spend_auth_sig must be %d bytes", orchard.SpendAuthSigSize)
	}
	if _, err := field("debt_root", m.DebtRoot); err != nil {
		return err
	}
	if err := CheckVoteNullifiers(m.VoteNullifiers); err != nil {
		return err
	}
	return ValidateOptions(m.Options)
}

// CheckVoteNullifiers: exactly MaxVoteNotes, each a canonical non-zero field
// element, distinct. A note's vote nullifier and an unused slot's padding
// nullifier look alike (circuits/vote); neither is ever zero.
func CheckVoteNullifiers(vnfs [][]byte) error {
	if len(vnfs) != MaxVoteNotes {
		return errorsmod.Wrapf(ErrInvalidMsg, "a stake vote carries exactly %d vote nullifiers (a padding nullifier for an unused slot)", MaxVoteNotes)
	}
	seen := map[string]bool{}
	for i, b := range vnfs {
		vnf, err := field("vote_nullifier", b)
		if err != nil {
			return err
		}
		if vnf.IsZero() {
			return errorsmod.Wrapf(ErrInvalidMsg, "vote nullifier %d is zero: an unused slot carries a padding nullifier", i)
		}
		if seen[string(b)] {
			return errorsmod.Wrap(ErrInvalidMsg, "repeated vote nullifier: a note votes once")
		}
		seen[string(b)] = true
	}
	return nil
}

// VotePublicInputs lays out the vote circuit's public inputs: note_root,
// nf_root (the proposal's snapshot roots), debt_root (the msg's, checked to
// be the current one), asset = AssetID of the vintage's derth/<validator>
// denom, weight, proposal_id, vote_nullifiers[0..MaxVoteNotes-1], rk_x, rk_y,
// sighash. Call after ValidateBasic.
func (m *MsgStakeVote) VotePublicInputs(vc VintageCtx, noteRoot, nfRoot []byte, sighash fr.Element) [][]byte {
	out := [][]byte{
		noteRoot, nfRoot, m.DebtRoot, privacy.FieldBytes(privacy.AssetID(vc.Denom(m.Validator, m.Vintage))),
		privacy.FieldBytes(privacy.U64(m.Weight)), privacy.FieldBytes(privacy.U64(m.ProposalId)),
	}
	out = append(out, m.VoteNullifiers...)
	return append(out, m.Rk[:32], m.Rk[32:], privacy.FieldBytes(sighash))
}
