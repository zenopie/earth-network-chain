package types

// Events. Together they let an indexer rebuild the note tree and the spent
// set from blocks alone: every append emits EventTypeNote with its position,
// in position order; every spend emits EventTypeNullifier; the root recorded
// at the end of a block emits EventTypeRoot. Notes appended by a private tx
// are emitted from the ante, so they appear in the tx's events even when its
// msg later fails.
const (
	EventTypeNote      = "shielded_note"
	EventTypeNullifier = "shielded_nullifier"
	EventTypeRoot      = "shielded_root"
	EventTypeShield    = "shielded_shield"
	EventTypeMint      = "shielded_mint"
	EventTypeUnshield  = "shielded_unshield"
	EventTypeSpend     = "shielded_spend_to_module"
	EventTypeFee           = "shielded_fee"
	EventTypeAsset         = "shielded_asset"
	EventTypeVaultDeposit  = "shielded_vault_deposit"
	EventTypeVaultMint     = "shielded_vault_mint"
	EventTypeVaultTransfer = "shielded_vault_transfer"
	EventTypeVaultBurn     = "shielded_vault_burn"
	EventTypeVaultSwap     = "shielded_vault_swap"
	EventTypeVaultRefund   = "shielded_vault_refund"
	EventTypeIBCSend       = "shielded_ibc_send"
	EventTypeIBCReceive    = "shielded_ibc_receive"
	EventTypeIBCRefund     = "shielded_ibc_refund"

	AttributeKeyPosition      = "position"
	AttributeKeyCommitment    = "commitment"     // hex
	AttributeKeyCiphertext    = "ciphertext"     // base64, may be empty
	AttributeKeyOutCiphertext = "out_ciphertext" // base64, 112B for bundle outputs
	AttributeKeyCv            = "cv"             // hex, 64B for bundle outputs
	AttributeKeyNullifier     = "nullifier"      // hex
	AttributeKeyRoot       = "root"       // hex
	AttributeKeyTreeSize   = "tree_size"
	AttributeKeyHeight     = "height"
	AttributeKeyAmount     = "amount"
	AttributeKeySender     = "sender"
	AttributeKeyReceiver   = "receiver"
	AttributeKeyModule     = "module"
	AttributeKeyDenom      = "denom"
	AttributeKeyAssetID    = "asset_id" // hex
	// An open note's opening (MintOpenNote): the chain chose it, and its
	// recipient and amount are public, so it is emitted for the owner to find
	// the note by checking [ivk]*g_d == pk_d rather than by decrypting.
	AttributeKeyDiversifier = "diversifier" // hex (11 bytes)
	AttributeKeyPkD         = "pk_d"        // hex (32 bytes, compressed Grumpkin point)
	AttributeKeyRho         = "rho"         // hex
	AttributeKeyRcm         = "rcm"         // hex
	AttributeKeyContract   = "contract"
	AttributeKeyToContract = "to_contract"
	AttributeKeyBurned     = "burned"
	AttributeKeyError      = "error"
	AttributeKeyPort       = "port"
	AttributeKeyChannel    = "channel"
	AttributeKeySequence   = "sequence"
	AttributeKeyReason     = "reason"
)
