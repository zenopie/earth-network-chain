// Package privacy holds the domain-tagged Poseidon2 derivations shared by the
// chain and the Noir privacy circuits (earth-network-mobile/circuits/
// privacy_core). Every function here must match its Noir twin bit for bit: the
// chain computes identity leaves and note commitments, the circuits recompute
// them in-proof, and any divergence makes every proof fail (or, worse, makes
// two different preimages collide on one side only).
//
// Tags are ASCII strings read as big-endian integers ("earth.id" ->
// 0x65617274682e6964). They are distinct from one another and from every small
// integer the passport circuits use as a tag (curve tags 1..7). The sponge
// also absorbs the input length, so hashes of different arity never collide.
// Append only; never change a value.
package privacy

import (
	"errors"
	"math/big"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/earth-network/earth/zk/poseidon2"
)

var (
	TagID    = tag("earth.id")
	TagOwner = tag("earth.owner")
	TagLeaf  = tag("earth.leaf")
	TagSN    = tag("earth.sn")
	TagPC    = tag("earth.pc")
	TagCM    = tag("earth.cm")
	TagNF    = tag("earth.nf")
	TagVote  = tag("earth.vote") // retired (note_vote); never reuse
	TagReg   = tag("earth.reg")
	TagAsset = tag("earth.asset")
	// The stake note tree (x/shieldedstaking, circuits/stake).
	TagStake = tag("earth.stake")
	TagSPC   = tag("earth.spc")
	TagSNF   = tag("earth.snf")
	TagOTag  = tag("earth.otag") // retired (Groundworks positions); never reuse
	// TagGW: a stake note's Groundworks tag (its vote's key).
	TagGW = tag("earth.gw")
	// The stake nullifier indexed tree's leaves and stake vote nullifiers
	// (circuits/vote).
	TagSNFL = tag("earth.snfl")
	TagVNF  = tag("earth.vnf")
	// TagVPad: the padding vote nullifier of an unused vote slot.
	TagVPad = tag("earth.vpad")
	// Stake note slash labels and the slash debt tree's leaves (circuits/stake,
	// circuits/vote; ORCHARD_DESIGN.md 4.1, 4.2).
	TagSLabel = tag("earth.slabel")
	TagDebtL  = tag("earth.debtl")
	// Succession leaves in the identity tree (x/personhood, circuits/move).
	TagSucc = tag("earth.succ")

	// Chain-side only: no circuit computes these. They define the public
	// `signal` input the circuits bind (see Signal).
	TagSignal = tag("earth.signal")
	TagBytes  = tag("earth.bytes")
	// TagScope domain-separates membership scopes (see Scope).
	TagScope = tag("earth.scope")
	// TagAffiliate: a registration's referrer (see AffiliateField).
	TagAffiliate = tag("earth.affiliate")
	// TagReferral: the opening of the referral note the chain mints to a
	// referrer handle's address (see ReferralOpening).
	TagReferral = tag("earth.referral")

	// Orchard-style diversified shielded addresses & Grumpkin signing.
	TagIVK    = tag("earth.ivk")
	TagDiv    = tag("earth.div")
	TagDPK    = tag("earth.dpk")
	TagStakeG = tag("earth.stake.g")
	TagMsig   = tag("earth.msig")
	TagSpendG = tag("earth.spend.g")
	TagMsgG   = tag("earth.msg.g")
)

func tag(s string) fr.Element {
	var e fr.Element
	e.SetBigInt(new(big.Int).SetBytes([]byte(s)))
	return e
}

// H is Poseidon2 over the given elements (the circuit's Poseidon2::hash).
func H(in ...fr.Element) fr.Element { return poseidon2.Hash(in) }

// U64 lifts a uint64 into the field.
func U64(v uint64) fr.Element {
	var e fr.Element
	e.SetUint64(v)
	return e
}

// IDC is the identity commitment H(TAG_ID, id_secret).
func IDC(idSecret fr.Element) fr.Element { return H(TagID, idSecret) }

// OwnerPK is H(TAG_OWNER, ak_x, ak_y, nk), binding both the spend
// authorization public key ak = ask * G_SPEND and the nullifier key nk.
// Used directly by owner-locked stake/vote circuits and as input to DeriveIVK.
func OwnerPK(akX, akY, nk fr.Element) fr.Element { return H(TagOwner, akX, akY, nk) }

// DeriveIVK is H(TAG_IVK, owner_pk, rivk), the scalar incoming viewing key
// shared by the action circuit and wallet scanning (privacy_core::derive_ivk).
func DeriveIVK(ownerPK, rivk fr.Element) fr.Element { return H(TagIVK, ownerPK, rivk) }

// DeriveNonZeroIVK derives ivk = DeriveIVK(ownerPK, rivk), incrementing rivk
// by 1 in the 2^-254 event that ivk == 0.
func DeriveNonZeroIVK(ownerPK, rivk fr.Element) (ivk, finalRivk fr.Element) {
	one := U64(1)
	finalRivk = rivk
	for {
		ivk = DeriveIVK(ownerPK, finalRivk)
		if !ivk.IsZero() {
			return ivk, finalRivk
		}
		finalRivk.Add(&finalRivk, &one)
	}
}

// DiversifierField lifts an 11-byte big-endian diversifier into BN254 Fr
// (0 <= d < 2^88 < r).
func DiversifierField(d [DiversifierBytes]byte) fr.Element {
	var e fr.Element
	e.SetBigInt(new(big.Int).SetBytes(d[:]))
	return e
}

// DiversifiedOwnerPK is H(TAG_DPK, gd_x, gd_y, pkd_x, pkd_y), the diversified
// owner commitment placed in pool note pcs (privacy_core::diversified_owner_pk).
func DiversifiedOwnerPK(gdX, gdY, pkdX, pkdY fr.Element) fr.Element {
	return H(TagDPK, gdX, gdY, pkdX, pkdY)
}

// IdentityLeaf is H(TAG_LEAF, idc, dsc_key, country, activated_at,
// predecessor_at), computed by the chain. country is CountryField of the
// registration's issuing country; predecessor_at the time of the switch or
// re-entry that created the leaf, 0 for a passport never registered before.
func IdentityLeaf(idc, dscKey, country fr.Element, activatedAt, predecessorAt uint64) fr.Element {
	return H(TagLeaf, idc, dscKey, country, U64(activatedAt), U64(predecessorAt))
}

// CountryField encodes an ISO 3166-1 alpha-2 code for the identity leaf and
// the membership circuit's excluded_country: its two ASCII bytes read
// big-endian ("DE" -> 0x4445, privacy_core::country_code). Anything that is
// not two uppercase letters, including "" (the issuing CSCA names no country),
// is 0: unknown. 0 is also "exclude no country" in the circuit, so a leaf of
// unknown country can be excluded only by its DSC.
func CountryField(cc string) fr.Element {
	if len(cc) != 2 || cc[0] < 'A' || cc[0] > 'Z' || cc[1] < 'A' || cc[1] > 'Z' {
		return fr.Element{}
	}
	return U64(uint64(cc[0])<<8 | uint64(cc[1]))
}

// ScopeNullifier is H(TAG_SN, id_secret, scope).
func ScopeNullifier(idSecret, scope fr.Element) fr.Element { return H(TagSN, idSecret, scope) }

// SuccessionLeaf = H(TAG_SUCC, idc_old, idc_new): appended to the identity
// tree when a passport whose last registration was to idc_old registers to
// idc_new (circuits/move proves a move along it).
func SuccessionLeaf(idcOld, idcNew fr.Element) fr.Element { return H(TagSucc, idcOld, idcNew) }

// PC is the hidden-owner commitment H(TAG_PC, dpk, rho, rcm) for a pool note's
// diversified public key dpk = DiversifiedOwnerPK(g_d, pk_d).
func PC(dpk, rho, rcm fr.Element) fr.Element { return H(TagPC, dpk, rho, rcm) }

// StakePC is a stake note's hidden owner: H(TAG_SPC, owner_pk, rho, rcm).
// Stake notes are owner-locked: circuits/stake outputs only stake pcs of the
// spender's own owner_pk.
func StakePC(ownerPK, rho, rcm fr.Element) fr.Element { return H(TagSPC, ownerPK, rho, rcm) }

// StakeCM is a stake note: H(TAG_STAKE, asset, amount, spc, label), asset =
// AssetID("derth/<valoper>"), label 0 for an ordinary note or StakeLabel of
// the redelegation whose exposure it holds (privacy_core::stake_cm).
func StakeCM(asset fr.Element, amount uint64, spc, label fr.Element) fr.Element {
	return H(TagStake, asset, U64(amount), spc, label)
}

// StakeGW is a stake note's Groundworks tag: H(TAG_GW, nk, rho)
// (privacy_core::stake_gw), under which the chain stores its vote.
func StakeGW(nk, rho fr.Element) fr.Element { return H(TagGW, nk, rho) }

// StakeLabel is a stake note's slash label: H(TAG_SLABEL, move_key,
// move_time, exposed). The note holds `exposed` derth a redelegation
// credited (move_key: its credit nullifier; move_time: the time it named,
// unix seconds) while a slash of its source may still cut it
// (privacy_core::stake_label).
func StakeLabel(moveKey fr.Element, moveTime, exposed uint64) fr.Element {
	return H(TagSLabel, moveKey, U64(moveTime), U64(exposed))
}

// DebtLeaf is a leaf of the slash debt indexed tree: H(TAG_DEBTL, key,
// next_key, next_index, retained) (privacy_core::debt_leaf). key is a
// slashed redelegation's move key, retained what its exposure is still worth.
func DebtLeaf(key, nextKey fr.Element, nextIndex, retained uint64) fr.Element {
	return H(TagDebtL, key, nextKey, U64(nextIndex), U64(retained))
}

// StakeNF is a stake note's nullifier: H(TAG_SNF, nk, rho, position).
func StakeNF(nk, rho fr.Element, position uint32) fr.Element {
	return H(TagSNF, nk, rho, U64(uint64(position)))
}

// NFLeaf is a leaf of the stake nullifier indexed tree: H(TAG_SNFL, value,
// next_value, next_index) (privacy_core::nf_leaf).
func NFLeaf(value, nextValue fr.Element, nextIndex uint64) fr.Element {
	return H(TagSNFL, value, nextValue, U64(nextIndex))
}

// VoteNF is a stake note's vote nullifier on a proposal:
// H(TAG_VNF, nk, rho, position, proposal_id) (privacy_core::vote_nf).
func VoteNF(nk, rho fr.Element, position uint32, proposalID uint64) fr.Element {
	return H(TagVNF, nk, rho, U64(uint64(position)), U64(proposalID))
}

// VotePadNF is the vote nullifier an unused vote slot publishes:
// H(TAG_VPAD, nk, r, proposal_id), r a fresh random field element per vote
// (privacy_core::vote_pad_nf). Another tag and arity than VoteNF, so it
// never equals a note's vote nullifier; without nk and r it looks like one.
func VotePadNF(nk, r fr.Element, proposalID uint64) fr.Element {
	return H(TagVPad, nk, r, U64(proposalID))
}

// CM is the note commitment H(TAG_CM, asset, value, pc).
func CM(asset fr.Element, value uint64, pc fr.Element) fr.Element {
	return H(TagCM, asset, U64(value), pc)
}

// NF is the note nullifier H(TAG_NF, nk, rho, position).
func NF(nk, rho fr.Element, position uint32) fr.Element {
	return H(TagNF, nk, rho, U64(uint64(position)))
}

// AssetID maps a bank denom to its in-circuit asset field:
// H(TAG_ASSET, len(denom), c_0, ..., c_k) where c_i are the denom's bytes in
// 31-byte big-endian chunks (so each chunk is below the modulus). The length
// both prefixes the chunks and sets the sponge IV, so no two denoms share an
// encoding. uerth's value is hard-coded in privacy_core as ASSET_ERTH.
func AssetID(denom string) fr.Element {
	b := []byte(denom)
	return H(append([]fr.Element{TagAsset, U64(uint64(len(b)))}, chunks31(b)...)...)
}

// chunks31 splits b into 31-byte big-endian field elements (each below the
// modulus), the encoding AssetID uses.
func chunks31(b []byte) []fr.Element {
	out := make([]fr.Element, 0, (len(b)+30)/31)
	for i := 0; i < len(b); i += 31 {
		j := min(i+31, len(b))
		var c fr.Element
		c.SetBigInt(new(big.Int).SetBytes(b[i:j]))
		out = append(out, c)
	}
	return out
}

// Bytes commits to an arbitrary byte string:
// H(TAG_BYTES, len(b), c_0, ..., c_k), c_i the 31-byte big-endian chunks. The
// length is absorbed twice (as an input and in the sponge IV), so strings
// differing only in trailing zero bytes do not collide. Bytes(nil) =
// H(TAG_BYTES, 0).
func Bytes(b []byte) fr.Element {
	return H(append([]fr.Element{TagBytes, U64(uint64(len(b)))}, chunks31(b)...)...)
}

// Signal is the value a proof's public `signal` input carries for a msg:
//
//	signal = H(TAG_SIGNAL, Bytes(msg_type), Bytes(chain_id), fields...)
//
// A private msg's sighash (zk/orchard.Sighash) is Signal over its type URL,
// chain id, bundle count, bundle digests, Bytes(memo), timeout_height,
// gas_limit and own fields: the value its action proofs and binding
// signatures bind, and its membership, stake or vote proof's signal.
//
// msg_type is the enclosing msg's type URL ("/earth.shielded.v1.MsgSend"),
// so one proof can never be replayed as a different kind of msg; chain_id
// stops a proof crossing between networks that share a tree prefix. fields are
// the msg's own values the proof must not be separable from (receiver,
// ciphertexts, min_out, validator, ...), each defined by that msg. The circuit
// treats signal as opaque: it only binds it, so the chain and the wallet
// compute it outside the circuit and any change to a bound field changes the
// public input and fails verification.
func Signal(msgType, chainID string, fields ...fr.Element) fr.Element {
	in := make([]fr.Element, 0, 3+len(fields))
	in = append(in, TagSignal, Bytes([]byte(msgType)), Bytes([]byte(chainID)))
	return H(append(in, fields...)...)
}

// Scope is a membership proof's public scope: H(TAG_SCOPE, Bytes(kind),
// args...). A person's nullifier H(TAG_SN, id_secret, scope) is the same for
// every proof in one scope (so a second claim, vote or split in it is
// recognised, and replaces or is refused) and unlinkable across scopes. The
// circuit takes the scope as an opaque field; these definitions are the
// chain's and the wallet's.
func Scope(kind string, args ...fr.Element) fr.Element {
	return H(append([]fr.Element{TagScope, Bytes([]byte(kind))}, args...)...)
}

// ClaimScope is the ANML claim scope for UTC day `day` (unix seconds / 86400).
func ClaimScope(day uint64) fr.Element { return Scope("claim", U64(day)) }

// CaretakerScope is the one scope of caretaker splits: a person's split is
// always filed under the same nullifier, so a refresh replaces it.
func CaretakerScope() fr.Element { return Scope("caretaker") }

// HandleScope is the one scope of handles: a person's handle is always
// filed under the same nullifier (one per human), so a rebind refreshes or
// moves it.
func HandleScope() fr.Element { return Scope("handle") }

// ProposalScope is the assembly ballot on x/gov proposal id in voting round
// round (0, or 1 after the chamber demoted an expedited proposal).
func ProposalScope(proposalID, round uint64) fr.Element {
	return Scope("proposal", U64(proposalID), U64(round))
}

// RemovalScope is the assembly ballot with id ballotID on removing a
// groundworks option.
func RemovalScope(ballotID uint64) fr.Element { return Scope("removal", U64(ballotID)) }

// ProposeRemovalScope is the scope of opening a removal ballot on option
// optionID on UTC day `day`. Nothing records its nullifier; the day only keeps
// one person's proposals on different days unlinkable.
func ProposeRemovalScope(optionID, day uint64) fr.Element {
	return Scope("propose_removal", U64(optionID), U64(day))
}

// AppScope domain-separates a third-party CosmWasm contract's membership proof
// scope from every protocol scope ("claim", "caretaker", "handle", "proposal",
// "removal", "propose_removal") and isolates each contract address from every
// other contract. The chain derives this from the authenticated CosmWasm caller
// address, so no contract can probe a protocol nullifier or another contract's
// nullifier.
func AppScope(contractAddr string, appScope []byte) fr.Element {
	return Scope("app", Bytes([]byte(contractAddr)), Bytes(appScope))
}

// AppSignal binds a third-party CosmWasm contract's membership proof to the
// chain id, the authenticated calling contract address, and arbitrary payload
// bytes, preventing cross-chain or cross-contract proof replay.
func AppSignal(chainID, contractAddr string, payload []byte) fr.Element {
	return H(TagSignal, Bytes([]byte("earth.app")), Bytes([]byte(chainID)), Bytes([]byte(contractAddr)), Bytes(payload))
}

// RegistrationBinding is what a passport proof's `address` public input
// carries for MsgRegister: the identity commitment the chain will put in the
// tree, the notes it will pay with their ciphertexts, and the referrer.
// affiliate is AffiliateField(handle), or 0 for none; bound so that whoever
// relays a registration cannot swap the referrer it names. The ciphertexts are bound so that whoever relays it cannot
// swap them for garbage, leaving the notes unrecoverable from the chain by
// the registrant's wallet (a restore from seed finds notes by decrypting).
//
// The chain id is bound too (audit 6 B6-4): the fee bundle's sighash binds
// it, but the passport proof did not, so within the current_date skew anyone
// could copy a registration seen on one network (a testnet) onto another with
// a fresh fee bundle, registering the holder there without their consent.
//
//	address = H(TAG_REG, Bytes(chain_id), idc, pc_anml, Bytes(ciphertext_anml), pc_erth, Bytes(ciphertext_erth), affiliate)
//
// The circuit treats address as opaque; only the chain and the wallet compute
// it.
func RegistrationBinding(chainID string, idc, pcAnml fr.Element, ctAnml []byte, pcErth fr.Element, ctErth []byte, affiliate fr.Element) fr.Element {
	return H(TagReg, Bytes([]byte(chainID)), idc, pcAnml, Bytes(ctAnml), pcErth, Bytes(ctErth), affiliate)
}

// AffiliateField is the registration binding's affiliate field for a
// referrer named by handle: H(TAG_AFFILIATE, Bytes(handle)). A registration
// naming no referrer carries 0 there. The handle is all there is to bind: the
// chain mints the referral note itself, to the address the handle resolves to
// (ReferralOpening), so the registrant chooses nothing else about it.
func AffiliateField(handle string) fr.Element {
	return H(TagAffiliate, Bytes([]byte(handle)))
}

// ReferralOpening is the (rho, rcm) of the referral note a registration mints
// to its referrer handle's diversified address (d, pk_d), derived by the chain
// from the registration's passport nullifier and the leaf index it was given
// (unique per registration, so per note):
//
//	rho = H(TAG_REFERRAL, nullifier, leaf_index, 0)
//	rcm = H(TAG_REFERRAL, nullifier, leaf_index, 1)
//
// Both are public (the mint event carries them): the note's recipient (the
// handle) and amount are public anyway, and its spend nullifier
// H(TAG_NF, nk, rho, position) needs the owner's secret nk, so publishing the
// opening links nothing a spend reveals.
func ReferralOpening(nullifier fr.Element, leafIndex uint64) (rho, rcm fr.Element) {
	return H(TagReferral, nullifier, U64(leafIndex), U64(0)), H(TagReferral, nullifier, U64(leafIndex), U64(1))
}

// ErrNonCanonical is returned for a 32-byte string that is not a reduced
// BN254 scalar.
var ErrNonCanonical = errors.New("not a canonical 32-byte field element")

// FieldBytes is e as 32 big-endian bytes (the circuits' public-input layout).
func FieldBytes(e fr.Element) []byte {
	b := e.Bytes()
	return b[:]
}

// FieldFromBytes parses exactly 32 big-endian bytes holding a value below the
// modulus. Anything else is refused rather than reduced, so every field value
// has one byte encoding and byte-keyed sets (nullifiers, roots) cannot be
// entered twice under two spellings.
func FieldFromBytes(b []byte) (fr.Element, error) {
	var e fr.Element
	if len(b) != fr.Bytes {
		return e, ErrNonCanonical
	}
	if new(big.Int).SetBytes(b).Cmp(fr.Modulus()) >= 0 {
		return e, ErrNonCanonical
	}
	e.SetBytes(b)
	return e, nil
}
