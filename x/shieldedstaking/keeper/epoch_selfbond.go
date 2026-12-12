package keeper

import (
	"context"
	"errors"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/earth-network/earth/x/shieldedstaking/types"
)

// compoundSelfBonds re-delegates, for every active (bonded, unjailed)
// validator, its operator's self-bond rewards and its commission to the same
// validator: a validator's self-bond auto-compounds as the module's
// delegations do. Both are paid to the validator's reward escrow (the
// operator's withdraw address, escrow.go) — the explicit withdrawals here
// and whatever a self-bond change paid since the last epoch — and the
// escrow's uerth moves to the operator account and is self-delegated in the
// same cache context, so none of it is ever liquid. Only uerth is
// re-delegated (another denom stays in the escrow). Neither can be
// withdrawn by a msg (the ante and app's message router refuse
// MsgWithdrawDelegatorReward and MsgWithdrawValidatorCommission on every
// route), so the operator's only exit for them is unbonding the self-bond.
// A jailed validator is skipped: its commission accrues in x/distribution
// and its escrow keeps what it is paid, until it is active again (or
// removed: AfterValidatorRemoved releases the escrow). An operator whose
// withdraw address points anywhere but its escrow has it reset first. Each
// validator runs in its own cache context; a failure is logged, emitted and
// skipped, never returned. The re-delegation moves the operator's bond, so
// x/allocation's staking hook resyncs its Groundworks weight.
func (k Keeper) compoundSelfBonds(ctx context.Context) {
	vals, err := k.staking.GetBondedValidatorsByPower(ctx)
	if err != nil {
		k.failure(ctx, "self_bond", "", err)
		return
	}
	for _, val := range vals {
		if val.IsJailed() {
			continue
		}
		if err := k.guarded(ctx, func(cc context.Context) error { return k.compoundSelfBond(cc, val) }); err != nil {
			k.failure(ctx, "self_bond", val.GetOperator(), err)
		}
	}
}

func (k Keeper) compoundSelfBond(ctx context.Context, val stakingtypes.Validator) error {
	valAddr, err := k.staking.ValidatorAddressCodec().StringToBytes(val.GetOperator())
	if err != nil {
		return err
	}
	op, escrow := sdk.AccAddress(valAddr), types.RewardEscrowAddress(valAddr)
	if _, err := k.staking.GetDelegation(ctx, op, valAddr); err != nil {
		if errors.Is(err, stakingtypes.ErrNoDelegation) {
			return nil // no self-bond left (it was undelegated whole)
		}
		return err
	}
	// The rewards must land in the escrow: never skip an operator for a
	// withdraw address elsewhere, reset it (withdraw_addr.go).
	if err := k.setOperatorEscrow(ctx, valAddr, false); err != nil {
		return err
	}
	if _, err := k.distr.WithdrawDelegationRewards(ctx, op, valAddr); err != nil {
		return err
	}
	if _, err := k.distr.WithdrawValidatorCommission(ctx, valAddr); err != nil &&
		!errors.Is(err, distrtypes.ErrNoValidatorCommission) {
		return err
	}
	// Everything spendable the escrow holds in uerth: this epoch's self-bond
	// rewards and commission, and what self-bond changes paid it since the
	// last. Coins locked there (an account someone made at the escrow
	// address before the validator existed) are not the operator's and stay.
	amt := k.bank.SpendableCoin(ctx, escrow, types.BondDenom).Amount
	if !amt.IsPositive() {
		return nil
	}
	// Paid in and delegated straight back: the operator's spendable balance
	// must come out where it went in. It would not for a vesting operator
	// (refused at creation; see refuseVestingOperator), whose delegation x/bank
	// counts against vesting coins first. Checked, so nothing slips through
	// another way: compounding is undone (guarded) rather than unlock coins.
	spendable := k.bank.SpendableCoin(ctx, op, types.BondDenom).Amount
	if err := k.bank.SendCoins(ctx, escrow, op, sdk.NewCoins(sdk.NewCoin(types.BondDenom, amt))); err != nil {
		return err
	}
	// Re-read: the withdrawal touched the validator's distribution period,
	// not its tokens, but Delegate takes the validator by value.
	v, err := k.staking.GetValidator(ctx, valAddr)
	if err != nil {
		return err
	}
	if _, err := k.staking.Delegate(ctx, op, amt, stakingtypes.Unbonded, v, true); err != nil {
		return err
	}
	if after := k.bank.SpendableCoin(ctx, op, types.BondDenom).Amount; !after.Equal(spendable) {
		return errorsmod.Wrapf(types.ErrVestingOperator, "compounding moved operator %s's spendable %s from %s to %s",
			op, types.BondDenom, spendable, after)
	}
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeSelfBond,
		sdk.NewAttribute(types.AttributeKeyValidator, val.GetOperator()),
		sdk.NewAttribute(types.AttributeKeyAmount, amt.String()),
	))
	return nil
}

// sweepForeignRewards sends every denom the module holds that it has no use
// for (rewards paid in fee denoms other than uerth) to the community pool.
// Only uerth can be re-delegated.
func (k Keeper) sweepForeignRewards(ctx context.Context) error {
	var sweep sdk.Coins
	for _, c := range k.bank.GetAllBalances(ctx, k.modAddr) {
		if c.Denom == types.BondDenom {
			continue
		}
		sweep = append(sweep, c)
	}
	if sweep.Empty() {
		return nil
	}
	return k.distr.FundCommunityPool(ctx, sweep, k.modAddr)
}
