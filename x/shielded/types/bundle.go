package types

import (
	"bytes"
	"fmt"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/earth-network/earth/zk/orchard"
	"github.com/earth-network/earth/zk/privacy"
)

// CvBytes is an action's value commitment encoding: x || y.
const CvBytes = 64

func checkField(what string, b []byte) error {
	if _, err := privacy.FieldFromBytes(b); err != nil {
		return errorsmod.Wrapf(ErrInvalidBundle, "%s: %v", what, err)
	}
	return nil
}

// ValidateBasic checks everything about a bundle that needs no state:
// MinActionsPerBundle..orchard.MaxActions actions (params may cap lower),
// every field canonical, every cv a Grumpkin point, nullifiers distinct,
// balances positive with distinct, valid denoms, a binding signature of the
// right length.
func (b *Bundle) ValidateBasic() error {
	n := len(b.Actions)
	if n < MinActionsPerBundle || n > orchard.MaxActions {
		return errorsmod.Wrapf(ErrInvalidBundle, "a bundle carries %d..%d actions (pad with dummies), got %d", MinActionsPerBundle, orchard.MaxActions, n)
	}
	seen := make(map[string]bool, n)
	for i := range b.Actions {
		a := &b.Actions[i]
		if err := CheckProofLength(a.Proof); err != nil {
			return errorsmod.Wrapf(ErrInvalidBundle, "action %d: %v", i, err)
		}
		if err := checkField(fmt.Sprintf("action %d anchor", i), a.Anchor); err != nil {
			return err
		}
		if err := checkField(fmt.Sprintf("action %d nullifier", i), a.Nullifier); err != nil {
			return err
		}
		if err := checkField(fmt.Sprintf("action %d commitment", i), a.Commitment); err != nil {
			return err
		}
		if len(a.Cv) != CvBytes {
			return errorsmod.Wrapf(ErrInvalidBundle, "action %d: cv must be %d bytes", i, CvBytes)
		}
		if _, err := orchard.PointFromBytes(a.Cv); err != nil {
			return errorsmod.Wrapf(ErrInvalidBundle, "action %d cv: %v", i, err)
		}
		if len(a.Rk) != CvBytes {
			return errorsmod.Wrapf(ErrInvalidBundle, "action %d: rk must be %d bytes", i, CvBytes)
		}
		if rk, err := orchard.PointFromBytes(a.Rk); err != nil || rk.IsInfinity() {
			return errorsmod.Wrapf(ErrInvalidBundle, "action %d rk: invalid spend authorization key", i)
		}
		if len(a.SpendAuthSig) != orchard.SpendAuthSigSize {
			return errorsmod.Wrapf(ErrInvalidBundle, "action %d: spend_auth_sig must be %d bytes", i, orchard.SpendAuthSigSize)
		}
		if len(a.Ciphertext) != NoteCiphertextBytes {
			return errorsmod.Wrapf(ErrInvalidBundle, "action %d: ciphertext must be exactly %d bytes (v1 note), got %d",
				i, NoteCiphertextBytes, len(a.Ciphertext))
		}
		if len(a.OutCiphertext) != privacy.OutCiphertextBytes {
			return errorsmod.Wrapf(ErrInvalidBundle, "action %d: out_ciphertext must be exactly %d bytes, got %d",
				i, privacy.OutCiphertextBytes, len(a.OutCiphertext))
		}
		// One anchor per bundle (audit 6 A-L3): a wallet that gave its
		// dummies a different anchor from its real spends would show which
		// actions are real. Both wallets already use one; the chain makes it
		// the only layout.
		if i > 0 && !bytes.Equal(a.Anchor, b.Actions[0].Anchor) {
			return errorsmod.Wrapf(ErrInvalidBundle, "action %d: every action in a bundle proves against the same anchor", i)
		}
		if seen[string(a.Nullifier)] {
			return errorsmod.Wrap(ErrInvalidBundle, "duplicate nullifier")
		}
		seen[string(a.Nullifier)] = true
	}
	// A balance of an asset no action touches has no discrete log the signer
	// could know, so at most two per action (a spend's and an output's) can
	// ever verify; the bound caps the scalar multiplications the binding key
	// costs before the signature is checked.
	if len(b.Balances) > 2*n {
		return errorsmod.Wrapf(ErrInvalidBundle, "at most %d balances for %d actions", 2*n, n)
	}
	denoms := make(map[string]bool, len(b.Balances))
	for _, bal := range b.Balances {
		if err := sdk.ValidateDenom(bal.Denom); err != nil {
			return errorsmod.Wrapf(ErrInvalidBundle, "balance denom: %v", err)
		}
		if bal.Amount == 0 || denoms[bal.Denom] {
			return errorsmod.Wrap(ErrInvalidBundle, "balances must be positive, one per denom")
		}
		denoms[bal.Denom] = true
	}
	if len(b.BindingSig) != orchard.BindingSigSize {
		return errorsmod.Wrapf(ErrInvalidBundle, "binding signature must be %d bytes", orchard.BindingSigSize)
	}
	return nil
}

// ToOrchard is b in zk/orchard's terms, every denom mapped to its asset id
// (zk/privacy.AssetID(denom), which is also what the registry records). Call
// after ValidateBasic.
func (b *Bundle) ToOrchard() (*orchard.Bundle, error) {
	out := &orchard.Bundle{
		Actions:    make([]orchard.Action, len(b.Actions)),
		Balances:   make([]orchard.Balance, len(b.Balances)),
		BindingSig: b.BindingSig,
	}
	for i := range b.Actions {
		a := &b.Actions[i]
		var err error
		o := &out.Actions[i]
		if o.Anchor, err = privacy.FieldFromBytes(a.Anchor); err != nil {
			return nil, errorsmod.Wrapf(ErrInvalidBundle, "action %d anchor: %v", i, err)
		}
		if o.Nullifier, err = privacy.FieldFromBytes(a.Nullifier); err != nil {
			return nil, errorsmod.Wrapf(ErrInvalidBundle, "action %d nullifier: %v", i, err)
		}
		if o.Commitment, err = privacy.FieldFromBytes(a.Commitment); err != nil {
			return nil, errorsmod.Wrapf(ErrInvalidBundle, "action %d commitment: %v", i, err)
		}
		if o.Cv, err = orchard.PointFromBytes(a.Cv); err != nil {
			return nil, errorsmod.Wrapf(ErrInvalidBundle, "action %d cv: %v", i, err)
		}
		if o.Rk, err = orchard.PointFromBytes(a.Rk); err != nil || o.Rk.IsInfinity() {
			return nil, errorsmod.Wrapf(ErrInvalidBundle, "action %d rk: invalid spend authorization key", i)
		}
		o.SpendAuthSig = a.SpendAuthSig
		o.Ciphertext, o.OutCiphertext, o.Proof = a.Ciphertext, a.OutCiphertext, a.Proof
	}
	for i, bal := range b.Balances {
		out.Balances[i] = orchard.Balance{Asset: privacy.AssetID(bal.Denom), Value: bal.Amount}
	}
	return out, nil
}

// Nullifiers is every action's nullifier, in order.
func (b *Bundle) Nullifiers() [][]byte {
	out := make([][]byte, len(b.Actions))
	for i := range b.Actions {
		out[i] = b.Actions[i].Nullifier
	}
	return out
}

// Balance is b's balance of denom, 0 if it has none.
func (b *Bundle) Balance(denom string) uint64 {
	for _, bal := range b.Balances {
		if bal.Denom == denom {
			return bal.Amount
		}
	}
	return 0
}
