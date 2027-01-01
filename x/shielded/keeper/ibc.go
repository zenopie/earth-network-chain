package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/earth-network/earth/x/shielded/types"
)

// shieldedIBCDepositKey marks a context in which x/shielded or the shielded IBC
// middleware is legitimately routing coins through the transient shielded_ibc
// module account (outbound MsgSendIBC release, inbound earth_shield receive, or
// IBC timeout/ack-error refund). SendRestriction refuses every other send to
// shielded_ibc so no user can accidentally strand funds in it.
type shieldedIBCDepositKey struct{}

func shieldedIBCDepositCtx(ctx context.Context) context.Context {
	return sdk.UnwrapSDKContext(ctx).WithValue(shieldedIBCDepositKey{}, true)
}

func isShieldedIBCDeposit(ctx context.Context) bool {
	v, _ := ctx.Value(shieldedIBCDepositKey{}).(bool)
	return v
}

// ShieldedIBCDepositContext authorizes a transient transfer into shielded_ibc
// during an atomic shielded IBC receive or refund. Callers MUST drain the
// received/refunded coins out of shielded_ibc into the shielded pool in the
// same atomic state transition.
func (k Keeper) ShieldedIBCDepositContext(ctx context.Context) context.Context {
	return shieldedIBCDepositCtx(ctx)
}

// ShieldedIBCAddress returns the canonical module account address for
// shielded_ibc.
func (k Keeper) ShieldedIBCAddress() sdk.AccAddress { return k.shieldedIBCAddr }

// SetPendingIBCRefund stores the shielded refund coordinates for an in-flight
// MsgSendIBC packet keyed by (port, channel, sequence).
func (k Keeper) SetPendingIBCRefund(ctx context.Context, r types.PendingIBCRefund) error {
	return k.PendingIBCRefunds.Set(ctx, collections.Join3(r.Port, r.Channel, r.Sequence), r)
}

// GetPendingIBCRefund fetches a pending MsgSendIBC refund record, if any.
func (k Keeper) GetPendingIBCRefund(ctx context.Context, port, channel string, sequence uint64) (types.PendingIBCRefund, bool, error) {
	r, err := k.PendingIBCRefunds.Get(ctx, collections.Join3(port, channel, sequence))
	if errors.Is(err, collections.ErrNotFound) {
		return types.PendingIBCRefund{}, false, nil
	}
	if err != nil {
		return types.PendingIBCRefund{}, false, err
	}
	return r, true, nil
}

// DeletePendingIBCRefund removes a settled (acknowledged or timed-out)
// MsgSendIBC refund record.
func (k Keeper) DeletePendingIBCRefund(ctx context.Context, port, channel string, sequence uint64) error {
	return k.PendingIBCRefunds.Remove(ctx, collections.Join3(port, channel, sequence))
}

// AssertShieldedIBCInvariants verifies that shielded_ibc holds zero resting
// balance: every transfer through it drains atomically into ICS-20 escrow/burn
// or back into the shielded pool.
func (k Keeper) AssertShieldedIBCInvariants(ctx context.Context) error {
	if bals := k.bankKeeper.GetAllBalances(ctx, k.shieldedIBCAddr); !bals.IsZero() {
		return types.ErrInvariant.Wrapf("shielded_ibc holds unexpected resting balance %s", bals)
	}
	return nil
}
