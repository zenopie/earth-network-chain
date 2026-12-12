package types

import (
	"encoding/binary"

	"cosmossdk.io/core/address"
	errorsmod "cosmossdk.io/errors"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	allocationtypes "github.com/earth-network/earth/x/allocation/types"
	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
	"github.com/earth-network/earth/zk/privacy"
)

// Msg type URLs: the kind every sighash binds first.
const (
	TypeMsgDelegate   = "/earth.shieldedstaking.v1.MsgDelegate"
	TypeMsgRestake    = "/earth.shieldedstaking.v1.MsgRestake"
	TypeMsgUndelegate = "/earth.shieldedstaking.v1.MsgUndelegate"
	TypeMsgStakeVote  = "/earth.shieldedstaking.v1.MsgStakeVote"
	TypeMsgRedelegate = "/earth.shieldedstaking.v1.MsgRedelegate"
	TypeMsgCheckIn    = "/earth.shieldedstaking.v1.MsgCheckIn"
)

var (
	_ shieldedtypes.PrivateMsg = (*MsgDelegate)(nil)
	_ shieldedtypes.PrivateMsg = (*MsgRestake)(nil)
	_ shieldedtypes.PrivateMsg = (*MsgUndelegate)(nil)
	_ shieldedtypes.PrivateMsg = (*MsgStakeVote)(nil)
	_ shieldedtypes.PrivateMsg = (*MsgRedelegate)(nil)
	_ shieldedtypes.PrivateMsg = (*MsgCheckIn)(nil)
)

// ---- field encodings the sighashes bind -----------------------------------
//
// Wallets must reproduce these byte for byte.

// SplitsBytes is 16 bytes per entry: option_id then percent, big-endian u64.
func SplitsBytes(splits []allocationtypes.AllocationWeight) []byte {
	out := make([]byte, 0, 16*len(splits))
	for _, w := range splits {
		out = binary.BigEndian.AppendUint64(out, w.OptionId)
		out = binary.BigEndian.AppendUint64(out, w.Percent)
	}
	return out
}

func field(name string, b []byte) (fr.Element, error) {
	e, err := privacy.FieldFromBytes(b)
	if err != nil {
		return e, errorsmod.Wrapf(ErrInvalidMsg, "%s: %v", name, err)
	}
	return e, nil
}

// checkNoteOut checks a pool note the chain will mint: a pc and its
// amount-blind ciphertext.
func checkNoteOut(pc, ct []byte) error {
	if _, err := field("pc", pc); err != nil {
		return err
	}
	if err := shieldedtypes.CheckBlindCiphertext("ciphertext", ct); err != nil {
		return errorsmod.Wrap(ErrInvalidMsg, err.Error())
	}
	return nil
}

// checkMoves checks msg's release map: a positive fee, and exactly denom
// released beyond it (a positive amount), or nothing when denom is "". Under
// the fee rule (shieldedtypes.FeeAfter) a msg moving no uerth pays its whole
// uerth balance as the fee.
func checkMoves(msg shieldedtypes.PrivateMsg, denom string) error {
	if err := shieldedtypes.ValidateBundles(msg); err != nil {
		return err
	}
	if msg.PrivateFee() == 0 {
		return errorsmod.Wrap(ErrInvalidMsg, "the bundle must pay a positive fee")
	}
	rem, err := shieldedtypes.Remainders(msg)
	if err != nil {
		return err
	}
	if denom == "" {
		if len(rem) != 0 {
			return errorsmod.Wrap(ErrInvalidMsg, "this msg moves no value: the bundle's only balance is its uerth fee")
		}
		return nil
	}
	if len(rem) != 1 || rem[0].Denom != denom {
		return errorsmod.Wrapf(ErrInvalidMsg, "the bundle must release a positive amount of %s and nothing else beyond its fee", denom)
	}
	return nil
}

// released is what msg releases of denom beyond its fee (0 if nothing).
func released(msg shieldedtypes.PrivateMsg, denom string) uint64 {
	rem, err := shieldedtypes.Remainders(msg)
	if err != nil {
		return 0
	}
	for _, r := range rem {
		if r.Denom == denom {
			return r.Amount
		}
	}
	return 0
}

func checkValidator(v string) error { return CanonicalValoper(v) }

func bundle(b *shieldedtypes.Bundle) []*shieldedtypes.Bundle { return []*shieldedtypes.Bundle{b} }

// StakeMsg is a staking msg with a stake proof and what the chain supplies
// to it (StakeLanes, given the base vintage and the current month), and the
// Groundworks split its voting outputs carry: lane A's at Validators' first
// in vintage LaneVintages' first, the credit lane's at their second ("" and
// 0 when it credits no second asset).
type StakeMsg interface {
	shieldedtypes.PrivateMsg
	StakeProofOf() *StakeProof
	StakeLanes(vc VintageCtx) StakeLanes
	GroundworksSplitOf() []allocationtypes.AllocationWeight
	Validators() (laneA, credit string)
	LaneVintages(vc VintageCtx) (laneA, credit uint32)
	// HasCreditLane: the msg credits a second asset (lane B).
	HasCreditLane() bool
}

var (
	_ StakeMsg = (*MsgDelegate)(nil)
	_ StakeMsg = (*MsgRestake)(nil)
	_ StakeMsg = (*MsgUndelegate)(nil)
	_ StakeMsg = (*MsgRedelegate)(nil)
	_ StakeMsg = (*MsgCheckIn)(nil)
)

func (m *MsgDelegate) HasCreditLane() bool   { return false }
func (m *MsgRestake) HasCreditLane() bool    { return false }
func (m *MsgUndelegate) HasCreditLane() bool { return false }
func (m *MsgRedelegate) HasCreditLane() bool { return true }
func (m *MsgCheckIn) HasCreditLane() bool    { return true }

func (m *MsgDelegate) LaneVintages(vc VintageCtx) (uint32, uint32) { return vc.Resolve(m.Vintage), 0 }
func (m *MsgRestake) LaneVintages(vc VintageCtx) (uint32, uint32)  { return vc.Resolve(m.Vintage), 0 }
func (m *MsgUndelegate) LaneVintages(vc VintageCtx) (uint32, uint32) {
	return vc.Resolve(m.Vintage), 0
}
func (m *MsgRedelegate) LaneVintages(vc VintageCtx) (uint32, uint32) {
	return vc.Resolve(m.Vintage), vc.Credit(m.CreditVintage)
}
func (m *MsgCheckIn) LaneVintages(vc VintageCtx) (uint32, uint32) {
	return m.FromVintage, vc.Credit(m.CreditVintage)
}

// withVintage appends U64(vintage) to a pre-v1.3.0 msg's sighash fields when
// the msg names a vintage: a msg with vintage 0 (the base vintage) hashes as
// before, so a wallet that predates vintages still signs it, and the two
// encodings of the base vintage never share a sighash.
func withVintage(fields []fr.Element, vintage uint32) []fr.Element {
	if vintage == 0 {
		return fields
	}
	return append(fields, privacy.U64(uint64(vintage)))
}

func (m *MsgDelegate) GroundworksSplitOf() []allocationtypes.AllocationWeight {
	return m.GroundworksSplit
}
func (m *MsgRestake) GroundworksSplitOf() []allocationtypes.AllocationWeight {
	return m.GroundworksSplit
}
func (m *MsgUndelegate) GroundworksSplitOf() []allocationtypes.AllocationWeight {
	return m.GroundworksSplit
}
func (m *MsgRedelegate) GroundworksSplitOf() []allocationtypes.AllocationWeight {
	return m.GroundworksSplit
}
func (m *MsgCheckIn) GroundworksSplitOf() []allocationtypes.AllocationWeight {
	return m.GroundworksSplit
}
func (m *MsgDelegate) Validators() (string, string)   { return m.Validator, "" }
func (m *MsgRestake) Validators() (string, string)    { return m.Validator, "" }
func (m *MsgUndelegate) Validators() (string, string) { return m.Validator, "" }
func (m *MsgRedelegate) Validators() (string, string) { return m.SrcValidator, m.DstValidator }
func (m *MsgCheckIn) Validators() (string, string)    { return m.Validator, m.Validator }

func withStake(p *StakeProof, fields ...fr.Element) []fr.Element {
	return append(p.StakeFields(), fields...)
}

func positive(what string, v uint64) error {
	if v == 0 {
		return errorsmod.Wrapf(ErrInvalidMsg, "%s must be positive", what)
	}
	return nil
}

// ---- MsgDelegate ----------------------------------------------------------

func (m *MsgDelegate) PrivateBundles() []*shieldedtypes.Bundle { return bundle(&m.Bundle) }
func (m *MsgDelegate) PrivateFee() uint64                      { return shieldedtypes.FeeAfter(m, m.Amount) }
func (m *MsgDelegate) StakeProofOf() *StakeProof               { return &m.Stake }

// StakeLanes: the vintage's derth/<validator> asset (the chain refuses any
// vintage but the current one), crediting derth.
func (m *MsgDelegate) StakeLanes(vc VintageCtx) StakeLanes {
	return StakeLanes{Denom: vc.Denom(m.Validator, m.Vintage), VIn: m.Derth}
}

// Delegated is the uerth delegated: what the bundle releases beyond the fee
// (amount, once ValidateBasic passed).
func (m *MsgDelegate) Delegated() uint64 { return released(m, BondDenom) }

// SighashFields: StakeFields, Bytes(validator), amount, derth,
// Bytes(SplitsBytes(groundworks_split)), then U64(vintage) when non-zero.
func (m *MsgDelegate) SighashFields(address.Codec) ([]fr.Element, error) {
	return withVintage(withStake(&m.Stake, privacy.Bytes([]byte(m.Validator)), privacy.U64(m.Amount), privacy.U64(m.Derth),
		privacy.Bytes(SplitsBytes(m.GroundworksSplit))), m.Vintage), nil
}

// ValidateBasic: a positive amount released by the bundle, a positive derth,
// and a proof merging into the owner's derth/<validator> note.
func (m *MsgDelegate) ValidateBasic() error {
	if err := checkValidator(m.Validator); err != nil {
		return err
	}
	if err := positive("amount", m.Amount); err != nil {
		return err
	}
	if err := positive("derth", m.Derth); err != nil {
		return err
	}
	if err := checkMsgVintage(m.Vintage); err != nil {
		return err
	}
	if err := checkMoves(m, BondDenom); err != nil {
		return err
	}
	if released(m, BondDenom) != m.Amount {
		return errorsmod.Wrap(ErrInvalidMsg, "the bundle must release amount uerth beyond its fee")
	}
	return m.Stake.shape(false, len(m.GroundworksSplit) > 0)
}

// ---- MsgRestake -----------------------------------------------------------

func (m *MsgRestake) PrivateBundles() []*shieldedtypes.Bundle { return bundle(&m.Bundle) }
func (m *MsgRestake) PrivateFee() uint64                      { return shieldedtypes.FeeAfter(m, 0) }
func (m *MsgRestake) StakeProofOf() *StakeProof               { return &m.Stake }

// StakeLanes: the vintage's derth/<validator> asset, nothing in or out.
func (m *MsgRestake) StakeLanes(vc VintageCtx) StakeLanes {
	return StakeLanes{Denom: vc.Denom(m.Validator, m.Vintage)}
}

// SighashFields: StakeFields, Bytes(validator),
// Bytes(SplitsBytes(groundworks_split)), then U64(vintage) when non-zero.
func (m *MsgRestake) SighashFields(address.Codec) ([]fr.Element, error) {
	return withVintage(withStake(&m.Stake, privacy.Bytes([]byte(m.Validator)), privacy.Bytes(SplitsBytes(m.GroundworksSplit))), m.Vintage), nil
}

func (m *MsgRestake) ValidateBasic() error {
	if err := checkValidator(m.Validator); err != nil {
		return err
	}
	if err := checkMsgVintage(m.Vintage); err != nil {
		return err
	}
	if err := checkMoves(m, ""); err != nil {
		return err
	}
	return m.Stake.shape(false, len(m.GroundworksSplit) > 0)
}

// ---- MsgUndelegate --------------------------------------------------------

func (m *MsgUndelegate) PrivateBundles() []*shieldedtypes.Bundle { return bundle(&m.Bundle) }
func (m *MsgUndelegate) PrivateFee() uint64                      { return shieldedtypes.FeeAfter(m, 0) }
func (m *MsgUndelegate) StakeProofOf() *StakeProof               { return &m.Stake }

// StakeLanes: the vintage's derth/<validator> asset, amount leaving.
func (m *MsgUndelegate) StakeLanes(vc VintageCtx) StakeLanes {
	return StakeLanes{Denom: vc.Denom(m.Validator, m.Vintage), VOut: m.Amount}
}

// SighashFields: StakeFields, Bytes(validator), amount, pc,
// Bytes(ciphertext), Bytes(SplitsBytes(groundworks_split)), then
// U64(vintage) when non-zero.
func (m *MsgUndelegate) SighashFields(address.Codec) ([]fr.Element, error) {
	pc, err := field("pc", m.Pc)
	if err != nil {
		return nil, err
	}
	return withVintage(withStake(&m.Stake, privacy.Bytes([]byte(m.Validator)), privacy.U64(m.Amount), pc,
		privacy.Bytes(m.Ciphertext), privacy.Bytes(SplitsBytes(m.GroundworksSplit))), m.Vintage), nil
}

// ValidateBasic: the proof spends derth and creates the change (or a zero
// note); pc and ciphertext name the payout notes.
func (m *MsgUndelegate) ValidateBasic() error {
	if err := checkValidator(m.Validator); err != nil {
		return err
	}
	if err := positive("amount", m.Amount); err != nil {
		return err
	}
	if err := checkMsgVintage(m.Vintage); err != nil {
		return err
	}
	if err := checkMoves(m, ""); err != nil {
		return err
	}
	if err := checkNoteOut(m.Pc, m.Ciphertext); err != nil {
		return err
	}
	return m.Stake.shape(false, len(m.GroundworksSplit) > 0)
}

// ---- MsgRedelegate --------------------------------------------------------

func (m *MsgRedelegate) PrivateBundles() []*shieldedtypes.Bundle { return bundle(&m.Bundle) }
func (m *MsgRedelegate) PrivateFee() uint64                      { return shieldedtypes.FeeAfter(m, 0) }
func (m *MsgRedelegate) StakeProofOf() *StakeProof               { return &m.Stake }

// StakeLanes: the vintage's derth/<src> asset, amount leaving; the credit
// lane dst's credit vintage's asset (the current month unless
// credit_vintage names another), crediting dst_derth labelled with
// move_time.
func (m *MsgRedelegate) StakeLanes(vc VintageCtx) StakeLanes {
	return StakeLanes{Denom: vc.Denom(m.SrcValidator, m.Vintage), VOut: m.Amount,
		CreditDenom: VintageDenom(m.DstValidator, vc.Credit(m.CreditVintage), vc.Base), CreditIn: m.DstDerth, CreditMoveTime: m.MoveTime}
}

// MoveKey is the move's key: its credit nullifier (the label's move_key).
func (m *MsgRedelegate) MoveKey() []byte { return m.Stake.CreditNullifier }

// SighashFields: StakeFields, Bytes(src_validator), Bytes(dst_validator),
// amount, dst_derth, move_time, Bytes(SplitsBytes(groundworks_split)), then
// U64(vintage) when non-zero, then U64(credit_vintage) when non-zero (it
// requires a non-zero vintage, so the two never hash alike).
func (m *MsgRedelegate) SighashFields(address.Codec) ([]fr.Element, error) {
	f := withVintage(withStake(&m.Stake, privacy.Bytes([]byte(m.SrcValidator)), privacy.Bytes([]byte(m.DstValidator)),
		privacy.U64(m.Amount), privacy.U64(m.DstDerth), privacy.U64(m.MoveTime), privacy.Bytes(SplitsBytes(m.GroundworksSplit))), m.Vintage)
	if m.CreditVintage != 0 {
		f = append(f, privacy.U64(uint64(m.CreditVintage)))
	}
	return f, nil
}

// ValidateBasic: two different canonical validators; the proof spends
// derth/<src> (amount leaving, the change or a zero note back to the owner)
// and merges dst_derth into the owner's derth/<dst> note.
func (m *MsgRedelegate) ValidateBasic() error {
	if err := checkValidator(m.SrcValidator); err != nil {
		return err
	}
	if err := checkValidator(m.DstValidator); err != nil {
		return err
	}
	if m.SrcValidator == m.DstValidator {
		return errorsmod.Wrap(ErrRedelegation, "source and destination are the same validator")
	}
	if err := positive("amount", m.Amount); err != nil {
		return err
	}
	if err := positive("dst_derth", m.DstDerth); err != nil {
		return err
	}
	if err := positive("move_time", m.MoveTime); err != nil {
		return err
	}
	if err := checkMsgVintage(m.Vintage); err != nil {
		return err
	}
	if m.CreditVintage != 0 {
		if m.Vintage == 0 {
			return errorsmod.Wrap(ErrVintage, "a credit_vintage needs an explicit vintage")
		}
		if err := ValidateVintage(m.CreditVintage); err != nil {
			return err
		}
	}
	if err := checkMoves(m, ""); err != nil {
		return err
	}
	return m.Stake.shape(true, len(m.GroundworksSplit) > 0)
}

// ---- MsgCheckIn -----------------------------------------------------------

func (m *MsgCheckIn) PrivateBundles() []*shieldedtypes.Bundle { return bundle(&m.Bundle) }
func (m *MsgCheckIn) PrivateFee() uint64                      { return shieldedtypes.FeeAfter(m, 0) }
func (m *MsgCheckIn) StakeProofOf() *StakeProof               { return &m.Stake }

// StakeLanes: from_vintage's derth/<validator> asset, amount leaving; the
// credit lane the credit vintage's asset (the current month unless
// credit_vintage names another), crediting amount, unlabelled
// (cr_move_time 0).
func (m *MsgCheckIn) StakeLanes(vc VintageCtx) StakeLanes {
	return StakeLanes{Denom: VintageDenom(m.Validator, m.FromVintage, vc.Base), VOut: m.Amount,
		CreditDenom: VintageDenom(m.Validator, vc.Credit(m.CreditVintage), vc.Base), CreditIn: m.Amount}
}

// SighashFields: StakeFields, Bytes(validator), U64(from_vintage),
// U64(amount), Bytes(SplitsBytes(groundworks_split)), then
// U64(credit_vintage) when non-zero.
func (m *MsgCheckIn) SighashFields(address.Codec) ([]fr.Element, error) {
	return withVintage(withStake(&m.Stake, privacy.Bytes([]byte(m.Validator)), privacy.U64(uint64(m.FromVintage)),
		privacy.U64(m.Amount), privacy.Bytes(SplitsBytes(m.GroundworksSplit))), m.CreditVintage), nil
}

// ValidateBasic: a canonical validator, a vintage (never 0), a positive
// amount; the proof spends in lane A and merges the credit in lane B.
func (m *MsgCheckIn) ValidateBasic() error {
	if err := checkValidator(m.Validator); err != nil {
		return err
	}
	if err := ValidateVintage(m.FromVintage); err != nil {
		return err
	}
	if err := checkMsgVintage(m.CreditVintage); err != nil {
		return err
	}
	if err := positive("amount", m.Amount); err != nil {
		return err
	}
	if err := checkMoves(m, ""); err != nil {
		return err
	}
	return m.Stake.shape(true, len(m.GroundworksSplit) > 0)
}

// ---- MsgUpdateParams ------------------------------------------------------

func (m *MsgUpdateParams) ValidateBasic() error { return m.Params.Validate() }
