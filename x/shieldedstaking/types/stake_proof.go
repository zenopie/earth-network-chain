package types

import (
	"bytes"

	errorsmod "cosmossdk.io/errors"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
	"github.com/earth-network/earth/zk/orchard"
	"github.com/earth-network/earth/zk/privacy"
)

// ---- the stake proof -------------------------------------------------------

// StakeProofInputs is the stake circuit's public input count.
const StakeProofInputs = 27

var zero32 = make([]byte, 32)

func isZero(b []byte) bool { return bytes.Equal(b, zero32) }

// StakeAsset is a stake denom's asset id (zk/privacy.AssetID): the stake
// circuit's public asset. 0 for no stake denom (the credit lane of a msg
// crediting no second asset).
func StakeAsset(denom string) fr.Element {
	if denom == "" {
		return fr.Element{}
	}
	return privacy.AssetID(denom)
}

// StakeLanes is what the chain supplies to a stake proof for a msg: lane A's
// denom, the derth it credits (v_in) and the derth leaving (v_out); the
// credit lane's denom, the derth it credits there (cr_v_in) and the move
// time labelling it (cr_move_time), "", 0 and 0 when the msg credits no
// second asset.
type StakeLanes struct {
	Denom          string
	VIn, VOut      uint64
	CreditDenom    string
	CreditIn       uint64
	CreditMoveTime uint64
}

// ValidateBasic checks a stake proof's form: a proof, every field a canonical
// 32-byte element, exactly two lane A nullifiers and Groundworks tags, the
// non-zero nullifiers distinct, a zero debt_root with a zero clear_before, a
// 201-byte (privacy.WalletStakeCiphertextBytes) wallet stake ciphertext
// exactly for each non-zero commitment, each output's vote whole (lane A's:
// a tag with a positive weight or a pending exposure, or neither; the credit
// lane's: a positive weight only with a tag, a tag with weight 0 voting its
// credit pending), lane A's pending exposure whole (key, time and amount, or
// none) and only with its vote, and the two votes' tags distinct. Which slots a msg must use is shape's; that
// clear_before and debt_root are the current ones, the keeper's
// (checkStakeClear).
func (p *StakeProof) ValidateBasic() error {
	if err := shieldedtypes.CheckProofLength(p.Proof); err != nil {
		return errorsmod.Wrapf(ErrInvalidMsg, "stake proof: %v", err)
	}
	if len(p.Rk) != shieldedtypes.CvBytes {
		return errorsmod.Wrapf(ErrInvalidMsg, "stake rk must be %d bytes", shieldedtypes.CvBytes)
	}
	if rk, err := orchard.PointFromBytes(p.Rk); err != nil || rk.IsInfinity() {
		return errorsmod.Wrap(ErrInvalidMsg, "stake rk: invalid spend authorization key")
	}
	if len(p.SpendAuthSig) != orchard.SpendAuthSigSize {
		return errorsmod.Wrapf(ErrInvalidMsg, "stake spend_auth_sig must be %d bytes", orchard.SpendAuthSigSize)
	}
	for _, f := range []struct {
		name string
		b    []byte
	}{
		{"stake anchor", p.Anchor}, {"stake commitment", p.Commitment},
		{"stake credit_nullifier", p.CreditNullifier}, {"stake credit_commitment", p.CreditCommitment},
		{"stake debt_root", p.DebtRoot}, {"stake credit_groundworks_tag", p.CreditGroundworksTag},
		{"stake vote_tag", p.VoteTag}, {"stake credit_vote_tag", p.CreditVoteTag},
		{"stake pending_key", p.PendingKey},
	} {
		if _, err := field(f.name, f.b); err != nil {
			return err
		}
	}
	if len(p.Nullifiers) != 2 {
		return errorsmod.Wrap(ErrInvalidMsg, "a stake proof carries exactly two nullifiers")
	}
	for _, nf := range p.Nullifiers {
		if _, err := field("stake nullifier", nf); err != nil {
			return err
		}
	}
	if len(p.GroundworksTags) != 2 {
		return errorsmod.Wrap(ErrInvalidMsg, "a stake proof carries exactly two groundworks tags")
	}
	for _, t := range p.GroundworksTags {
		if _, err := field("stake groundworks tag", t); err != nil {
			return err
		}
	}
	pending := !isZero(p.PendingKey)
	if pending != (p.PendingTime != 0) || pending != (p.PendingExposed != 0) {
		return errorsmod.Wrap(ErrInvalidMsg, "a pending exposure names its move key, move time and amount, or none of them")
	}
	if isZero(p.VoteTag) != (p.VoteWeight == 0 && !pending) {
		return errorsmod.Wrap(ErrInvalidMsg, "a vote names a tag and a positive weight or a pending exposure, or neither")
	}
	if isZero(p.CreditVoteTag) && p.CreditVoteWeight != 0 {
		return errorsmod.Wrap(ErrInvalidMsg, "a credit vote's weight without its tag")
	}
	if !isZero(p.VoteTag) && bytes.Equal(p.VoteTag, p.CreditVoteTag) {
		return errorsmod.Wrap(ErrInvalidMsg, "the two outputs vote under one tag")
	}
	// clear_before 0 (a chain younger than the label window) reads no debt
	// root: one encoding, the zero root.
	if p.ClearBefore == 0 && !isZero(p.DebtRoot) {
		return errorsmod.Wrap(ErrInvalidMsg, "debt_root is zero when clear_before is 0")
	}
	seen := map[string]bool{}
	for _, nf := range p.SpentNullifiers() {
		if seen[string(nf)] {
			return errorsmod.Wrap(ErrInvalidMsg, "duplicate stake nullifier")
		}
		seen[string(nf)] = true
	}
	// One encoding per msg: a ciphertext exactly for a created note.
	for _, o := range []struct {
		name   string
		cm, ct []byte
	}{{"ciphertext", p.Commitment, p.Ciphertext}, {"credit_ciphertext", p.CreditCommitment, p.CreditCiphertext}} {
		if isZero(o.cm) != (len(o.ct) == 0) {
			return errorsmod.Wrapf(ErrInvalidMsg, "%s must be present iff its commitment is non-zero", o.name)
		}
		if len(o.ct) != 0 && len(o.ct) != privacy.WalletStakeCiphertextBytes {
			return errorsmod.Wrapf(ErrInvalidMsg, "%s must be exactly %d bytes (wallet stake note), got %d",
				o.name, privacy.WalletStakeCiphertextBytes, len(o.ct))
		}
	}
	return nil
}

// SpentNullifiers is the proof's non-zero nullifiers, in order: lane A's,
// then the credit lane's. Each is spent (inserted); the chain cannot tell a
// padding nullifier from a real one, and need not.
func (p *StakeProof) SpentNullifiers() [][]byte {
	var out [][]byte
	for _, nf := range append(append([][]byte{}, p.Nullifiers...), p.CreditNullifier) {
		if len(nf) != 0 && !isZero(nf) {
			out = append(out, nf)
		}
	}
	return out
}

// Outputs is the proof's non-zero commitments, in append order (lane A's,
// then the credit lane's), each with its ciphertext.
func (p *StakeProof) Outputs() (cms, cts [][]byte) {
	if len(p.Commitment) != 0 && !isZero(p.Commitment) {
		cms, cts = append(cms, p.Commitment), append(cts, p.Ciphertext)
	}
	if len(p.CreditCommitment) != 0 && !isZero(p.CreditCommitment) {
		cms, cts = append(cms, p.CreditCommitment), append(cts, p.CreditCiphertext)
	}
	return cms, cts
}

// shape checks the slots a msg uses, so that every msg of a kind looks the
// same. Lane A spends in both slots (nf_0 and nf_1 non-zero: the owner's
// notes, or padding publishing its own would-be nullifier, so a second note
// merged looks like none), publishes a Groundworks tag in both (padding its
// own, likewise) and creates (the merged note, the change, or a padding zero
// note). credit: the credit lane spends (the owner's note of the credited
// asset, or padding, with its tag) and creates the merged note; else it is
// zero, its vote included. split: whether the msg names a Groundworks split,
// which it must exactly when an output votes.
func (p *StakeProof) shape(credit, split bool) error {
	if err := p.ValidateBasic(); err != nil {
		return err
	}
	if isZero(p.Nullifiers[0]) || isZero(p.Nullifiers[1]) {
		// Audit C-2 (circuits): a zero nf_1 told an observer that
		// only one note was spent, and a second note at a validator
		// mostly sits beside a labelled redelegation credit.
		return errorsmod.Wrap(ErrInvalidMsg, "the stake proof spends a note (or pads with its own nullifier) in both slots")
	}
	if isZero(p.GroundworksTags[0]) || isZero(p.GroundworksTags[1]) {
		return errorsmod.Wrap(ErrInvalidMsg, "the stake proof publishes a groundworks tag (or pads with its own) in both slots")
	}
	if isZero(p.Commitment) {
		return errorsmod.Wrap(ErrInvalidMsg, "the stake proof creates a note (the merged note, the change or a zero note)")
	}
	if credit {
		if isZero(p.CreditNullifier) || isZero(p.CreditCommitment) || isZero(p.CreditGroundworksTag) {
			return errorsmod.Wrap(ErrInvalidMsg, "the stake proof's credit lane spends a note (or pads) with its tag and creates the merged note")
		}
	} else if !isZero(p.CreditNullifier) || !isZero(p.CreditCommitment) || !isZero(p.CreditGroundworksTag) || !isZero(p.CreditVoteTag) || p.CreditVoteWeight != 0 {
		return errorsmod.Wrap(ErrInvalidMsg, "this msg credits no second asset: the credit lane is zero")
	}
	if votes := !isZero(p.VoteTag) || !isZero(p.CreditVoteTag); votes != split {
		return errorsmod.Wrap(ErrInvalidMsg, "a msg names a groundworks split exactly when an output votes")
	}
	return nil
}

// InputTags is the proof's non-zero Groundworks tags of its inputs: lane
// A's, then the credit lane's. The vote stored under each is cancelled; the
// chain cannot tell a padding tag from a real one, and need not.
func (p *StakeProof) InputTags() [][]byte {
	var out [][]byte
	for _, t := range append(append([][]byte{}, p.GroundworksTags...), p.CreditGroundworksTag) {
		if len(t) != 0 && !isZero(t) {
			out = append(out, t)
		}
	}
	return out
}

func fieldOrZero(b []byte) fr.Element {
	e, _ := privacy.FieldFromBytes(b)
	return e
}

// StakeFields are the stake proof's values every staking msg's sighash binds
// first: anchor, nf_0, nf_1, cm, Bytes(ct), credit_nf, credit_cm,
// Bytes(credit_ct), clear_before, debt_root, gw_0, gw_1, credit_gw,
// vote_tag, vote_weight, credit_vote_tag, credit_vote_weight, pending_key,
// pending_time, pending_exposed, rk_x, rk_y (an absent ciphertext is Bytes
// of nothing).
func (p *StakeProof) StakeFields() []fr.Element {
	at := func(xs [][]byte, i int) []byte {
		if i < len(xs) {
			return xs[i]
		}
		return nil
	}
	var rkX, rkY fr.Element
	if len(p.Rk) == shieldedtypes.CvBytes {
		rkX = fieldOrZero(p.Rk[:32])
		rkY = fieldOrZero(p.Rk[32:])
	}
	return []fr.Element{
		fieldOrZero(p.Anchor), fieldOrZero(at(p.Nullifiers, 0)), fieldOrZero(at(p.Nullifiers, 1)),
		fieldOrZero(p.Commitment), privacy.Bytes(p.Ciphertext),
		fieldOrZero(p.CreditNullifier), fieldOrZero(p.CreditCommitment), privacy.Bytes(p.CreditCiphertext),
		privacy.U64(p.ClearBefore), fieldOrZero(p.DebtRoot),
		fieldOrZero(at(p.GroundworksTags, 0)), fieldOrZero(at(p.GroundworksTags, 1)), fieldOrZero(p.CreditGroundworksTag),
		fieldOrZero(p.VoteTag), privacy.U64(p.VoteWeight), fieldOrZero(p.CreditVoteTag), privacy.U64(p.CreditVoteWeight),
		fieldOrZero(p.PendingKey), privacy.U64(p.PendingTime), privacy.U64(p.PendingExposed),
		rkX, rkY,
	}
}

// PublicInputs lays out the stake circuit's public inputs: anchor, asset,
// nf_0, nf_1, cm_out, v_in, v_out, clear_before, debt_root, cr_asset, cr_nf,
// cr_cm, cr_v_in, cr_move_time, gw_0, gw_1, cr_gw, gw_out, w_out, cr_gw_out,
// cr_w_out, p_key, p_time, p_ex, rk_x, rk_y, sighash. Call after ValidateBasic.
func (p *StakeProof) PublicInputs(l StakeLanes, sighash fr.Element) [][]byte {
	u := func(v uint64) []byte { return privacy.FieldBytes(privacy.U64(v)) }
	return [][]byte{
		p.Anchor, privacy.FieldBytes(StakeAsset(l.Denom)), p.Nullifiers[0], p.Nullifiers[1], p.Commitment,
		u(l.VIn), u(l.VOut), u(p.ClearBefore), p.DebtRoot,
		privacy.FieldBytes(StakeAsset(l.CreditDenom)), p.CreditNullifier, p.CreditCommitment, u(l.CreditIn),
		u(l.CreditMoveTime), p.GroundworksTags[0], p.GroundworksTags[1], p.CreditGroundworksTag,
		p.VoteTag, u(p.VoteWeight), p.CreditVoteTag, u(p.CreditVoteWeight),
		p.PendingKey, u(p.PendingTime), u(p.PendingExposed), p.Rk[:32], p.Rk[32:], privacy.FieldBytes(sighash),
	}
}
