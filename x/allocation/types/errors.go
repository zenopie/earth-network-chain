package types

// DONTCOVER

import (
	"cosmossdk.io/errors"
)

// x/allocation module sentinel errors
var (
	ErrInvalidSigner  = errors.Register(ModuleName, 1100, "expected gov account as only signer for proposal message")
	ErrOptionNotFound = errors.Register(ModuleName, 1101, "allocation option not found")
	ErrBadPercentages = errors.Register(ModuleName, 1102, "allocation percentages must be unique and sum to 100")
	ErrNotClaimable   = errors.Register(ModuleName, 1104, "allocation option is not claimable")
	ErrNoWeight       = errors.Register(ModuleName, 1105, "voter carries no weight in this stream")
	ErrUnknownHandler = errors.Register(ModuleName, 1106, "unknown integrated allocation handler")
	ErrUnknownStream  = errors.Register(ModuleName, 1107, "unknown allocation stream")

	// ErrDescriptionTooLong bounds an option's description. See
	// MaxDescriptionLen for why a permissionless field needs a hard bound.
	ErrDescriptionTooLong = errors.Register(ModuleName, 1109, "allocation option description is too long")

	// ErrTitleTooLong bounds an option's short display title (MaxTitleLen bytes).
	ErrTitleTooLong = errors.Register(ModuleName, 1112, "allocation option title is too long")

	// ErrStreamNotResettable means the message named a stream whose slate
	// governance may not retire. The caretaker slate answers to registered
	// humans alone; see msg_server_reset_allocations.go.
	ErrStreamNotResettable = errors.Register(ModuleName, 1110, "allocation stream cannot be reset by governance")

	// ErrOptionRemoved means the option named by a vote has been struck by the
	// assembly. The record survives so that voters already naming it are not
	// stranded (see keeper/removal.go), but nothing may be allocated to it again.
	ErrOptionRemoved = errors.Register(ModuleName, 1111, "allocation option has been removed")

	// ErrInvariantBroken means a stream's declared total weight no longer equals
	// the sum of its options' allocations. Returned from the EndBlocker, so it
	// halts the chain — see keeper/invariants.go for why.
	ErrInvariantBroken = errors.Register(ModuleName, 1108, "allocation invariant broken")
)
