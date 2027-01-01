// Package testutil builds witnesses for the privacy circuits from chain
// state, and proves them (or replays committed proofs) for the tests that
// drive x/personhood and x/assembly on a real app.
//
// The app tests run a deterministic chain and, whenever they need a proof,
// ask a Prover for it by name. Normally the Prover reads the committed proof
// from testdata. With EARTH_PROVE_CIRCUITS pointing at the Noir circuits
// workspace (scripts/personhood-fixtures.sh sets it) it writes the witness,
// runs nargo and bb, checks the public inputs bb reports against the ones the
// chain will compute, and commits the new proof. A chain change that moves
// any tree, time or signal makes the committed proofs stop verifying: rerun
// the script.
package testutil

import (
	"fmt"
	"strings"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	personhoodtypes "github.com/earth-network/earth/x/personhood/types"
	shieldedtest "github.com/earth-network/earth/x/shielded/testutil"
	"github.com/earth-network/earth/zk/merkle"
	"github.com/earth-network/earth/zk/privacy"
)

// Det is a deterministic pseudo-random field element.
func Det(label string, i uint64) fr.Element {
	return privacy.H(privacy.AssetID("personhood-fixture/"+label), privacy.U64(i))
}

func q(e fr.Element) string { b := e.Bytes(); return fmt.Sprintf("\"0x%x\"", b[:]) }

func arr(es []fr.Element) string {
	p := make([]string, len(es))
	for i, e := range es {
		p[i] = q(e)
	}
	return "[" + strings.Join(p, ", ") + "]"
}

// Membership is one membership proof's witness and public inputs.
type Membership struct {
	IDSecret        fr.Element
	DscKey          fr.Element
	Country         fr.Element
	ActivatedAt     uint64
	PredecessorAt   uint64
	LeafIndex       uint64
	Root            fr.Element
	Siblings        [merkle.Depth]fr.Element
	Scope           fr.Element
	Signal          fr.Element
	ExcludedDsc     fr.Element
	ExcludedCountry fr.Element
	MaxActivation   uint64
	MaxPredecessor  uint64
}

// Nullifier is the proof's nullifier for its scope.
func (m Membership) Nullifier() fr.Element { return privacy.ScopeNullifier(m.IDSecret, m.Scope) }

// Witness is the Prover.toml and public inputs in ABI order.
func (m Membership) Witness() (string, []fr.Element) {
	var b strings.Builder
	fmt.Fprintf(&b, "id_secret = %s\ndsc_key = %s\ncountry = %s\nactivated_at = \"%d\"\npredecessor_at = \"%d\"\nleaf_index = \"%d\"\n",
		q(m.IDSecret), q(m.DscKey), q(m.Country), m.ActivatedAt, m.PredecessorAt, m.LeafIndex)
	fmt.Fprintf(&b, "siblings = %s\n", arr(m.Siblings[:]))
	nf := m.Nullifier()
	fmt.Fprintf(&b, "root = %s\nscope = %s\nnullifier = %s\nsignal = %s\nexcluded_dsc = %s\nexcluded_country = %s\nmax_activation = \"%d\"\nmax_predecessor = \"%d\"\n",
		q(m.Root), q(m.Scope), q(nf), q(m.Signal), q(m.ExcludedDsc), q(m.ExcludedCountry), m.MaxActivation, m.MaxPredecessor)
	return b.String(), []fr.Element{m.Root, m.Scope, nf, m.Signal, m.ExcludedDsc, m.ExcludedCountry, privacy.U64(m.MaxActivation), privacy.U64(m.MaxPredecessor)}
}

// Note is a note's opening.
type Note struct {
	NK          fr.Element
	Diversifier [privacy.DiversifierBytes]byte
	Denom       string
	Value       uint64
	Rho, Rcm    fr.Element
}

func (n Note) PC() fr.Element {
	return privacy.PC(shieldedtest.TestDPK(n.NK, n.Diversifier), n.Rho, n.Rcm)
}
func (n Note) CM() fr.Element { return privacy.CM(privacy.AssetID(n.Denom), n.Value, n.PC()) }

// Move is one move proof's witness and public inputs (circuits/move): the
// identity behind OldSecret hands what it holds in Scope to its successor
// NewSecret, whose live leaf (with its other fields) is at LeafIndex and the
// chain's succession leaf H(TAG_SUCC, idc(old), idc(new)) at
// SuccessionIndex, both under Root.
type Move struct {
	OldSecret          fr.Element
	NewSecret          fr.Element
	SuccessionIndex    uint64
	SuccessionSiblings [merkle.Depth]fr.Element
	DscKey             fr.Element
	Country            fr.Element
	ActivatedAt        uint64
	PredecessorAt      uint64
	LeafIndex          uint64
	Siblings           [merkle.Depth]fr.Element
	Root               fr.Element
	Scope              fr.Element
	Signal             fr.Element
}

// OldNullifier and NewNullifier are the proof's two scope nullifiers.
func (m Move) OldNullifier() fr.Element { return privacy.ScopeNullifier(m.OldSecret, m.Scope) }
func (m Move) NewNullifier() fr.Element { return privacy.ScopeNullifier(m.NewSecret, m.Scope) }

// Witness is the Prover.toml and public inputs in ABI order: root, scope,
// old_nullifier, new_nullifier, signal.
func (m Move) Witness() (string, []fr.Element) {
	var b strings.Builder
	fmt.Fprintf(&b, "old_secret = %s\nnew_secret = %s\nsuccession_index = \"%d\"\nsuccession_siblings = %s\n",
		q(m.OldSecret), q(m.NewSecret), m.SuccessionIndex, arr(m.SuccessionSiblings[:]))
	fmt.Fprintf(&b, "dsc_key = %s\ncountry = %s\nactivated_at = \"%d\"\npredecessor_at = \"%d\"\nleaf_index = \"%d\"\nsiblings = %s\n",
		q(m.DscKey), q(m.Country), m.ActivatedAt, m.PredecessorAt, m.LeafIndex, arr(m.Siblings[:]))
	onf, nnf := m.OldNullifier(), m.NewNullifier()
	fmt.Fprintf(&b, "root = %s\nscope = %s\nold_nullifier = %s\nnew_nullifier = %s\nsignal = %s\n",
		q(m.Root), q(m.Scope), q(onf), q(nnf), q(m.Signal))
	return b.String(), []fr.Element{m.Root, m.Scope, onf, nnf, m.Signal}
}

// Claim is one claim proof's witness and public inputs (circuits/claim):
// the identity behind IDSecret, live at LeafIndex under Root, with its
// nullifier in each of Scopes (at most 7; the slots after them are 0).
type Claim struct {
	IDSecret      fr.Element
	DscKey        fr.Element
	Country       fr.Element
	ActivatedAt   uint64
	PredecessorAt uint64
	LeafIndex     uint64
	Root          fr.Element
	Siblings      [merkle.Depth]fr.Element
	Scopes        []fr.Element
	Signal        fr.Element
	MaxActivation uint64
}

// Nullifiers are the proof's nullifiers, one per scope.
func (c Claim) Nullifiers() []fr.Element {
	out := make([]fr.Element, len(c.Scopes))
	for i, s := range c.Scopes {
		out[i] = privacy.ScopeNullifier(c.IDSecret, s)
	}
	return out
}

// Witness is the Prover.toml and public inputs in ABI order: root,
// scopes[7], nullifiers[7], signal, max_activation.
func (c Claim) Witness() (string, []fr.Element) {
	scopes := make([]fr.Element, personhoodtypes.ClaimSlots)
	nfs := make([]fr.Element, personhoodtypes.ClaimSlots)
	copy(scopes, c.Scopes)
	copy(nfs, c.Nullifiers())
	var b strings.Builder
	fmt.Fprintf(&b, "id_secret = %s\ndsc_key = %s\ncountry = %s\nactivated_at = \"%d\"\npredecessor_at = \"%d\"\nleaf_index = \"%d\"\n",
		q(c.IDSecret), q(c.DscKey), q(c.Country), c.ActivatedAt, c.PredecessorAt, c.LeafIndex)
	fmt.Fprintf(&b, "siblings = %s\n", arr(c.Siblings[:]))
	fmt.Fprintf(&b, "root = %s\nscopes = %s\nnullifiers = %s\nsignal = %s\nmax_activation = \"%d\"\n",
		q(c.Root), arr(scopes), arr(nfs), q(c.Signal), c.MaxActivation)
	pub := append([]fr.Element{c.Root}, scopes...)
	pub = append(pub, nfs...)
	return b.String(), append(pub, c.Signal, privacy.U64(c.MaxActivation))
}
