package keeper

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"strconv"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	"github.com/earth-network/earth/x/shielded/types"
	"github.com/earth-network/earth/zk/orchard"
	"github.com/earth-network/earth/zk/privacy"
)

// poolDepositKey marks a context in which this keeper is itself moving coins
// into the pool, alongside counting them into the turnstile. The send
// restriction refuses every other transfer to the pool account.
type poolDepositKey struct{}

func depositCtx(ctx context.Context) context.Context {
	return sdk.UnwrapSDKContext(ctx).WithValue(poolDepositKey{}, true)
}

func isPoolDeposit(ctx context.Context) bool {
	v, _ := ctx.Value(poolDepositKey{}).(bool)
	return v
}

// noteFor validates a public-value note and returns its commitment
// cm = H(TAG_CM, AssetID(denom), value, pc).
func (k Keeper) noteFor(ctx context.Context, coin sdk.Coin, pc, ciphertext []byte) ([]byte, error) {
	if !coin.IsValid() || !types.FitsNote(coin.Amount) {
		return nil, errorsmod.Wrapf(types.ErrInvalidNote, "note value %s must be 1..2^63-1", coin)
	}
	pcEl, err := privacy.FieldFromBytes(pc)
	if err != nil {
		return nil, errorsmod.Wrapf(types.ErrInvalidNote, "pc: %v", err)
	}
	if err := types.CheckBlindCiphertext("ciphertext", ciphertext); err != nil {
		return nil, errorsmod.Wrap(types.ErrInvalidNote, err.Error())
	}
	id, err := k.AssetID(ctx, coin.Denom)
	if err != nil {
		return nil, err
	}
	asset, err := privacy.FieldFromBytes(id)
	if err != nil {
		return nil, err
	}
	return privacy.FieldBytes(privacy.CM(asset, coin.Amount.Uint64(), pcEl)), nil
}

// CheckMint refuses, without writing, the pc and ciphertext a later MintNote
// would refuse, and a tree without room for the largest private msg's outputs
// plus the note. For a private action's check, which must refuse before the
// ante spends anything. The asset and the source's balance are the caller's
// to ensure.
func (k Keeper) CheckMint(ctx context.Context, pc, ciphertext []byte) error {
	if _, err := privacy.FieldFromBytes(pc); err != nil {
		return errorsmod.Wrapf(types.ErrInvalidNote, "pc: %v", err)
	}
	if err := types.CheckBlindCiphertext("ciphertext", ciphertext); err != nil {
		return errorsmod.Wrap(types.ErrInvalidNote, err.Error())
	}
	return k.checkCapacity(ctx, types.MaxBundlesPerMsg*orchard.MaxActions+1)
}

// MintNote moves coin out of fromModule's account into the pool and appends a
// note of it to the owner behind pc. It is how other modules pay into the
// pool: personhood's ANML and registration reward, a dex swap's output, an
// undelegation's payout.
//
// The coins must already be in fromModule's account; a module issuing new
// supply mints into its own account first and then calls this. MintNote
// never mints, so the turnstile counts exactly the coins that arrived and
// the pool balance stays In - Out without exception.
//
// ciphertext is required: the note's amount-blind v2 ciphertext
// (types.CheckBlindCiphertext), supplied by the msg that asked for the note.
// It is emitted with the note (and on the mint event), and is how the owner
// finds the note: trial decryption, then cm recomputed from the minted
// amount.
//
// A denom whose sends governance disabled is not minted into the pool from a
// module either (audit 6 A-L2): Shield and unshield already refuse it, and a
// module mint is the same edge.
func (k Keeper) MintNote(ctx context.Context, fromModule string, coin sdk.Coin, pc, ciphertext []byte) (uint64, []byte, error) {
	return k.mintNote(ctx, fromModule, coin, pc, ciphertext, true)
}

func (k Keeper) mintNote(ctx context.Context, fromModule string, coin sdk.Coin, pc, ciphertext []byte, checkSendEnabled bool) (uint64, []byte, error) {
	if err := notThePool(fromModule); err != nil {
		return 0, nil, err
	}
	if checkSendEnabled {
		if err := k.bankKeeper.IsSendEnabledCoins(ctx, coin); err != nil {
			return 0, nil, err
		}
	}
	cm, err := k.noteFor(ctx, coin, pc, ciphertext)
	if err != nil {
		return 0, nil, err
	}
	if err := k.checkCapacity(ctx, 1); err != nil {
		return 0, nil, err
	}
	if err := k.bankKeeper.SendCoinsFromModuleToModule(depositCtx(ctx), fromModule, types.ModuleName, sdk.NewCoins(coin)); err != nil {
		return 0, nil, err
	}
	pos, err := k.depositNote(ctx, coin, cm, ciphertext)
	if err != nil {
		return 0, nil, err
	}
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeMint,
		sdk.NewAttribute(types.AttributeKeyModule, fromModule),
		sdk.NewAttribute(types.AttributeKeyAmount, coin.String()),
		sdk.NewAttribute(types.AttributeKeyPosition, strconv.FormatUint(pos, 10)),
		sdk.NewAttribute(types.AttributeKeyCiphertext, base64.StdEncoding.EncodeToString(ciphertext)),
	))
	return pos, cm, nil
}

// MintNoteSplit is MintNote for a value the chain decided that may exceed
// types.MaxNoteValue (2^63-1): coin is paid as types.SplitNoteValues(coin.Amount) notes, all
// to pc with ciphertext, each with its own mint event (its amount at its
// position). At most types.MaxSplitNotes; beyond that nothing is minted and
// an error returned. For payouts the msg's sender could not size (an LP
// withdrawal priced at maturity). Returns the positions.
func (k Keeper) MintNoteSplit(ctx context.Context, fromModule string, coin sdk.Coin, pc, ciphertext []byte) ([]uint64, error) {
	return k.mintNoteSplit(ctx, fromModule, coin, pc, ciphertext, true)
}

// MintNoteSplitRefund refunds coins returned to the shielded_ibc module account
// after an outbound MsgSendIBC packet times out or receives an error ack.
// Unlike ordinary MintNoteSplit, it bypasses bank IsSendEnabledCoins so an
// in-flight IBC refund is never stranded in escrow if governance disables sends
// for coin.Denom while the packet is in flight (mirroring ICS-20's own refund).
func (k Keeper) MintNoteSplitRefund(ctx context.Context, coin sdk.Coin, pc, ciphertext []byte) ([]uint64, error) {
	return k.mintNoteSplit(ctx, types.ShieldedIBCModuleName, coin, pc, ciphertext, false)
}

func (k Keeper) mintNoteSplit(ctx context.Context, fromModule string, coin sdk.Coin, pc, ciphertext []byte, checkSendEnabled bool) ([]uint64, error) {
	values, err := types.SplitNoteValues(coin.Amount)
	if err != nil {
		return nil, errorsmod.Wrapf(types.ErrInvalidNote, "%s: %v", coin.Denom, err)
	}
	if err := k.checkCapacity(ctx, uint64(len(values))); err != nil {
		return nil, err
	}
	positions := make([]uint64, 0, len(values))
	for _, v := range values {
		pos, _, err := k.mintNote(ctx, fromModule, sdk.NewCoin(coin.Denom, math.NewIntFromUint64(v)), pc, ciphertext, checkSendEnabled)
		if err != nil {
			return nil, err
		}
		positions = append(positions, pos)
	}
	return positions, nil
}

// MintOpenNote mints coin from fromModule as a note whose opening the chain
// chose: pc = PC(dpk, rho, rcm) for a public diversified address (d, pk_d), no
// ciphertext. For a note whose recipient and amount are already public, so
// that the chain, not whoever asked for it, decides who receives it: the
// referral note a registration mints to its referrer handle's address.
//
// The opening is emitted on the mint event (diversifier, pk_d, rho, rcm, hex):
// the owner's wallet finds the note in O(1) by checking [ivk]*g_d == pk_d,
// recomputes dpk, pc and cm, and checks cm against the tree. Spending needs
// nk, and its nullifier H(TAG_NF, nk, rho, position) is unlinkable without it,
// so publishing the opening reveals nothing a spend would.
func (k Keeper) MintOpenNote(ctx context.Context, fromModule string, coin sdk.Coin, addr privacy.ShieldedAddress, rho, rcm fr.Element) (uint64, []byte, error) {
	if err := notThePool(fromModule); err != nil {
		return 0, nil, err
	}
	if err := k.bankKeeper.IsSendEnabledCoins(ctx, coin); err != nil {
		return 0, nil, err
	}
	if !coin.IsValid() || !types.FitsNote(coin.Amount) {
		return 0, nil, errorsmod.Wrapf(types.ErrInvalidNote, "note value %s must be 1..2^63-1", coin)
	}
	dpk, err := addr.DiversifiedOwnerPK()
	if err != nil {
		return 0, nil, errorsmod.Wrapf(types.ErrInvalidNote, "%v", err)
	}
	id, err := k.AssetID(ctx, coin.Denom)
	if err != nil {
		return 0, nil, err
	}
	asset, err := privacy.FieldFromBytes(id)
	if err != nil {
		return 0, nil, err
	}
	cm := privacy.FieldBytes(privacy.CM(asset, coin.Amount.Uint64(), privacy.PC(dpk, rho, rcm)))
	if err := k.checkCapacity(ctx, 1); err != nil {
		return 0, nil, err
	}
	if err := k.bankKeeper.SendCoinsFromModuleToModule(depositCtx(ctx), fromModule, types.ModuleName, sdk.NewCoins(coin)); err != nil {
		return 0, nil, err
	}
	pos, err := k.depositNote(ctx, coin, cm, nil)
	if err != nil {
		return 0, nil, err
	}
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeMint,
		sdk.NewAttribute(types.AttributeKeyModule, fromModule),
		sdk.NewAttribute(types.AttributeKeyAmount, coin.String()),
		sdk.NewAttribute(types.AttributeKeyPosition, strconv.FormatUint(pos, 10)),
		sdk.NewAttribute(types.AttributeKeyCiphertext, ""),
		sdk.NewAttribute(types.AttributeKeyDiversifier, hex.EncodeToString(addr.Diversifier[:])),
		sdk.NewAttribute(types.AttributeKeyPkD, hex.EncodeToString(addr.PkD[:])),
		sdk.NewAttribute(types.AttributeKeyRho, hex.EncodeToString(privacy.FieldBytes(rho))),
		sdk.NewAttribute(types.AttributeKeyRcm, hex.EncodeToString(privacy.FieldBytes(rcm))),
	))
	return pos, cm, nil
}

// Shield moves coin from sender into the pool as one note (MsgShield).
//
// A denom the bank has send-disabled does not enter the pool (audit 5 L-SH2):
// inside it, the note would move privately, and a module release (a dex note
// swap) would carry it out again, both around the switch. Module releases
// and module mints refuse it too (ReleaseToModule, MintNote); notes shielded
// before the switch still move privately inside the pool.
func (k Keeper) Shield(ctx context.Context, sender sdk.AccAddress, coin sdk.Coin, pc, ciphertext []byte) (uint64, []byte, error) {
	if err := k.bankKeeper.IsSendEnabledCoins(ctx, coin); err != nil {
		return 0, nil, err
	}
	cm, err := k.noteFor(ctx, coin, pc, ciphertext)
	if err != nil {
		return 0, nil, err
	}
	if err := k.checkCapacity(ctx, 1); err != nil {
		return 0, nil, err
	}
	if err := k.bankKeeper.SendCoinsFromAccountToModule(depositCtx(ctx), sender, types.ModuleName, sdk.NewCoins(coin)); err != nil {
		return 0, nil, err
	}
	pos, err := k.depositNote(ctx, coin, cm, ciphertext)
	if err != nil {
		return 0, nil, err
	}
	senderStr, _ := k.addressCodec.BytesToString(sender)
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeShield,
		sdk.NewAttribute(types.AttributeKeySender, senderStr),
		sdk.NewAttribute(types.AttributeKeyAmount, coin.String()),
		sdk.NewAttribute(types.AttributeKeyPosition, strconv.FormatUint(pos, 10)),
		sdk.NewAttribute(types.AttributeKeyCiphertext, base64.StdEncoding.EncodeToString(ciphertext)),
	))
	return pos, cm, nil
}

// ShieldSplit is Shield for an amount that may exceed types.MaxNoteValue
// (2^63-1), splitting coin across types.SplitNoteValues(coin.Amount) notes
// (e.g. inbound IBC transfers of 18-decimal assets).
func (k Keeper) ShieldSplit(ctx context.Context, sender sdk.AccAddress, coin sdk.Coin, pc, ciphertext []byte) ([]uint64, error) {
	values, err := types.SplitNoteValues(coin.Amount)
	if err != nil {
		return nil, errorsmod.Wrapf(types.ErrInvalidNote, "%s: %v", coin.Denom, err)
	}
	if err := k.checkCapacity(ctx, uint64(len(values))); err != nil {
		return nil, err
	}
	positions := make([]uint64, 0, len(values))
	for _, v := range values {
		pos, _, err := k.Shield(ctx, sender, sdk.NewCoin(coin.Denom, math.NewIntFromUint64(v)), pc, ciphertext)
		if err != nil {
			return nil, err
		}
		positions = append(positions, pos)
	}
	return positions, nil
}

func (k Keeper) depositNote(ctx context.Context, coin sdk.Coin, cm, ciphertext []byte) (uint64, error) {
	if err := k.countIn(ctx, coin.Denom, coin.Amount); err != nil {
		return 0, err
	}
	return k.appendNote(ctx, cm, ciphertext)
}

// executeBundle is the note side of a verified bundle: spend every action's
// nullifier and append every action's output, in action order. The ante runs
// it, after every check, so that the msg's own handler cannot fail in a way
// that leaves the inputs spent and the outputs missing.
func (k Keeper) executeBundle(ctx context.Context, b *types.Bundle) ([]uint64, error) {
	for i := range b.Actions {
		nf := b.Actions[i].Nullifier
		spent, err := k.Nullifiers.Has(ctx, nf)
		if err != nil {
			return nil, err
		}
		if spent {
			return nil, types.ErrNullifierSpent.Wrapf("%X", nf)
		}
		if err := k.Nullifiers.Set(ctx, nf); err != nil {
			return nil, err
		}
		sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeNullifier,
			sdk.NewAttribute(types.AttributeKeyNullifier, hex.EncodeToString(nf)),
		))
	}
	positions := make([]uint64, 0, len(b.Actions))
	for i := range b.Actions {
		a := &b.Actions[i]
		pos, err := k.appendNoteWithOut(ctx, a.Commitment, a.Ciphertext, a.Cv, a.OutCiphertext)
		if err != nil {
			return nil, err
		}
		positions = append(positions, pos)
	}
	return positions, nil
}

// payFee moves a private tx's fee from the pool to fee_collector, where
// x/earth's SplitCollectedFees burns half and distribution pays the rest.
func (k Keeper) payFee(ctx context.Context, fee math.Int) error {
	if !fee.IsPositive() {
		return errorsmod.Wrap(types.ErrReleaseMap, "private fee must be positive")
	}
	coins := sdk.NewCoins(sdk.NewCoin(types.FeeDenom, fee))
	if err := k.bankKeeper.SendCoinsFromModuleToModule(ctx, types.ModuleName, authtypes.FeeCollectorName, coins); err != nil {
		return err
	}
	if err := k.countOut(ctx, types.FeeDenom, fee); err != nil {
		return err
	}
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeFee,
		sdk.NewAttribute(types.AttributeKeyAmount, coins.String()),
	))
	return nil
}

// unshield pays every remainder of an authorized msg to receiver: what its
// bundles released beyond the fee. The ante runs it for an UnshieldMsg, right
// after the fee, so an unshield is atomic with its spend.
func (k Keeper) unshield(ctx context.Context, msg types.PrivateMsg, receiver sdk.AccAddress) error {
	rem, err := types.Remainders(msg)
	if err != nil {
		return err
	}
	recv, _ := k.addressCodec.BytesToString(receiver)
	for _, r := range rem {
		coin, err := release(ctx, msg, r.Denom)
		if err != nil {
			return err
		}
		if err := k.bankKeeper.SendCoinsFromModuleToAccount(ctx, types.ModuleName, receiver, sdk.NewCoins(coin)); err != nil {
			return err
		}
		if err := k.countOut(ctx, coin.Denom, coin.Amount); err != nil {
			return err
		}
		sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeUnshield,
			sdk.NewAttribute(types.AttributeKeyReceiver, recv),
			sdk.NewAttribute(types.AttributeKeyAmount, coin.String()),
		))
	}
	return nil
}

// ReleaseToModule pays an authorized msg's whole remainder of denom (its
// bundles' balance of denom, less the fee for uerth) to targetModule's
// account: the entry point for private msgs of other modules (a dex swap
// from notes, a private delegation). Each denom is released once. The
// caller's handler must be for a PrivateMsg whose sighash binds everything
// the payment depends on, and should not fail after this returns: the ante
// has already spent the inputs.
func (k Keeper) ReleaseToModule(ctx context.Context, msg types.PrivateMsg, denom, targetModule string) (sdk.Coin, error) {
	if err := notThePool(targetModule); err != nil {
		return sdk.Coin{}, err
	}
	// Bank's module-to-module send does not consult SendEnabled; a release
	// out of the pool is the same edge as an unshield (audit 6 A-L2).
	// checkReleaseMap refused it in the ante already, before any spend.
	if err := k.bankKeeper.IsSendEnabledCoins(ctx, sdk.NewCoin(denom, math.ZeroInt())); err != nil {
		return sdk.Coin{}, err
	}
	coin, err := release(ctx, msg, denom)
	if err != nil {
		return sdk.Coin{}, err
	}
	relCtx := types.WithModuleRelease(ctx, targetModule)
	if targetModule == types.WasmVaultModuleName {
		relCtx = vaultDepositCtx(relCtx)
	}
	if targetModule == types.ShieldedIBCModuleName {
		relCtx = shieldedIBCDepositCtx(relCtx)
	}
	if err := k.bankKeeper.SendCoinsFromModuleToModule(relCtx, types.ModuleName, targetModule, sdk.NewCoins(coin)); err != nil {
		return sdk.Coin{}, err
	}
	if err := k.countOut(ctx, coin.Denom, coin.Amount); err != nil {
		return sdk.Coin{}, err
	}
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeSpend,
		sdk.NewAttribute(types.AttributeKeyModule, targetModule),
		sdk.NewAttribute(types.AttributeKeyAmount, coin.String()),
	))
	return coin, nil
}

// notThePool refuses the pool's own module account as the other side of a
// module mint, release or fee payment: coins the pool already holds (backing
// existing notes) would back a second note, or pay a fee no note paid, while
// the bank sees nothing move.
func notThePool(module string) error {
	if module == types.ModuleName {
		return types.ErrUnauthorized.Wrap("the shielded pool cannot mint to, release to or pay fees for itself")
	}
	return nil
}
