package app

import (
	"context"
	"encoding/json"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	wasmkeeper "github.com/CosmWasm/wasmd/x/wasm/keeper"
	wasmvmtypes "github.com/CosmWasm/wasmvm/v3/types"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	bankkeeper "github.com/cosmos/cosmos-sdk/x/bank/keeper"

	"github.com/earth-network/earth/app/resultcap"
	dexmodulekeeper "github.com/earth-network/earth/x/dex/keeper"
	earthmodulekeeper "github.com/earth-network/earth/x/earth/keeper"
	earthmoduletypes "github.com/earth-network/earth/x/earth/types"
	shieldedkeeper "github.com/earth-network/earth/x/shielded/keeper"
	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
)

// vaultDepositKey holds the shielded coins deposited into the currently
// executing contract frame via MsgExecuteContractPrivate or TransferVault.
type vaultDepositKey struct{}

type vaultDepositFrame struct {
	contract string
	coins    sdk.Coins
}

func withVaultDeposit(ctx sdk.Context, contract string, coins sdk.Coins) sdk.Context {
	return ctx.WithValue(vaultDepositKey{}, vaultDepositFrame{
		contract: contract,
		coins:    coins.Sort(),
	})
}

// withoutVaultDeposit strips any parent call's shielded deposit before
// forwarding standard WasmMsg submessages so a contract cannot double-count or
// spoof a shielded deposit through reentrancy or nested execution.
func withoutVaultDeposit(ctx sdk.Context) sdk.Context {
	return ctx.WithValue(vaultDepositKey{}, vaultDepositFrame{})
}

func vaultDepositFor(ctx sdk.Context, caller sdk.AccAddress) sdk.Coins {
	frame, ok := ctx.Value(vaultDepositKey{}).(vaultDepositFrame)
	if !ok || frame.contract == "" || frame.contract != caller.String() {
		return nil
	}
	return frame.coins
}

// WasmPrivateCallerAddress returns the deterministic, unspendable address
// passed as info.sender when a contract is invoked via MsgExecuteContractPrivate.
func WasmPrivateCallerAddress() sdk.AccAddress {
	return authtypes.NewModuleAddress(shieldedtypes.WasmPrivateCallerModuleName)
}

// privateWasmSimGasLimitKey carries the node's [wasm] simulation_gas_limit
// from the private ante decorator into wasmPrivateActionHandler during Simulate.
type privateWasmSimGasLimitKey struct{}

func withPrivateWasmSimGasLimit(ctx sdk.Context, limit uint64) sdk.Context {
	return ctx.WithValue(privateWasmSimGasLimitKey{}, limit)
}

func privateWasmSimGasLimitOf(ctx sdk.Context, fallback uint64) uint64 {
	if v, ok := ctx.Value(privateWasmSimGasLimitKey{}).(uint64); ok && v > 0 {
		return v
	}
	if fallback > 0 {
		return fallback
	}
	return DefaultSimulationGasLimit
}

// preparedPrivateWasm is carried from CheckPrivateAction to ExecutePrivateAction.
type preparedPrivateWasm struct {
	contractAddr sdk.AccAddress
	remainders   []shieldedtypes.Remainder
}

// wasmPrivateActionHandler implements x/shielded's PrivateActionHandler and
// PrivateActionExecutor for MsgExecuteContractPrivate.
type wasmPrivateActionHandler struct {
	shielded    shieldedkeeper.Keeper
	wasm        *wasmkeeper.Keeper
	simGasLimit uint64
}

var (
	_ shieldedtypes.PrivateActionHandler  = wasmPrivateActionHandler{}
	_ shieldedtypes.PrivateActionExecutor = wasmPrivateActionHandler{}
)

func refundNoteCount(rem []shieldedtypes.Remainder) (uint64, error) {
	var count uint64
	for _, r := range rem {
		vals, err := shieldedtypes.SplitNoteValues(math.NewIntFromUint64(r.Amount))
		if err != nil {
			return 0, errorsmod.Wrapf(shieldedtypes.ErrInvalidNote, "%s: %v", r.Denom, err)
		}
		count += uint64(len(vals))
	}
	return count, nil
}

func (h wasmPrivateActionHandler) PrivateActionGas(ctx context.Context, msg shieldedtypes.PrivateMsg) (uint64, error) {
	m, ok := msg.(*shieldedtypes.MsgExecuteContractPrivate)
	if !ok {
		return 0, shieldedtypes.ErrInvalidVaultAction.Wrapf("unexpected msg type %T", msg)
	}
	rem, err := shieldedtypes.Remainders(m)
	if err != nil {
		return 0, err
	}
	refundNotes, err := refundNoteCount(rem)
	if err != nil {
		return 0, err
	}
	var refundGas uint64
	if refundNotes > 0 {
		_, noteGas, err := h.shielded.PrivateGasPrices(ctx)
		if err != nil {
			return 0, err
		}
		refundGas = noteGas * refundNotes
	}
	return shieldedtypes.BasePrivateWasmGas + m.WasmGasLimit + refundGas, nil
}

func (h wasmPrivateActionHandler) ReleasedDenoms(msg shieldedtypes.PrivateMsg) []string {
	rem, err := shieldedtypes.Remainders(msg)
	if err != nil || len(rem) == 0 {
		return nil
	}
	denoms := make([]string, len(rem))
	for i, r := range rem {
		denoms[i] = r.Denom
	}
	return denoms
}

func (h wasmPrivateActionHandler) CheckPrivateAction(ctx context.Context, msg shieldedtypes.PrivateMsg) (any, error) {
	m, ok := msg.(*shieldedtypes.MsgExecuteContractPrivate)
	if !ok {
		return nil, shieldedtypes.ErrInvalidVaultAction.Wrapf("unexpected msg type %T", msg)
	}
	contractBz, err := m.ContractAddress(h.shielded.AddressCodec())
	if err != nil {
		return nil, err
	}
	contractAddr := sdk.AccAddress(contractBz)
	if !h.wasm.HasContractInfo(ctx, contractAddr) {
		return nil, shieldedtypes.ErrInvalidVaultAction.Wrapf("contract %s does not exist", m.Contract)
	}
	rem, err := shieldedtypes.Remainders(m)
	if err != nil {
		return nil, err
	}
	for _, r := range rem {
		if h.shielded.IsPoolLocked(r.Denom) || h.shielded.IsExcludedAsset(r.Denom) {
			return nil, shieldedtypes.ErrSendRestricted.Wrapf("%s leaves the pool only through its module's withdrawal", r.Denom)
		}
	}
	refundNotes, err := refundNoteCount(rem)
	if err != nil {
		return nil, err
	}
	if refundNotes > 0 {
		if err := h.shielded.CheckMint(ctx, m.RefundPc, m.RefundCiphertext); err != nil {
			return nil, err
		}
		if err := h.shielded.CheckCapacity(ctx, uint64(shieldedtypes.ActionCount(m))+refundNotes); err != nil {
			return nil, err
		}
	}
	return preparedPrivateWasm{
		contractAddr: contractAddr,
		remainders:   rem,
	}, nil
}

func (h wasmPrivateActionHandler) VerifyPrivateAction(context.Context, shieldedtypes.PrivateMsg, any) error {
	// Bundle action proofs and binding signature are verified by VerifyPrivateMsg.
	return nil
}

func (h wasmPrivateActionHandler) ExecutesInAnte(shieldedtypes.PrivateMsg) bool { return true }

// ExecutePrivateAction runs contract execution atomically after the bundle's
// notes are spent and the fee is paid:
//
//   - In CheckTx / ReCheckTx: skips untrusted Wasm execution so reverting
//     contracts cannot burn free CPU in CheckTx or re-execute on every block
//     during ReCheckTx (fee nullifiers are already spent in checkState).
//   - In Simulate / FinalizeBlock: releases remainder coins into wasm_vault,
//     credits contractAddr, and runs WasmKeeper.Execute inside a CacheContext
//     with an isolated resultMeter and strict gas meter bounded to
//     msg.WasmGasLimit (capped by [wasm] simulation_gas_limit in Simulate).
//   - Before committing write(): enforces resultcap byte limits and excess byte
//     gas surcharge against execCtx.GasMeter(), converting any breach or OOG
//     into execErr so FinalizeBlock rolls back cleanly and refunds deposits.
//   - On failure in Simulate: returns execErr so callers get pre-flight errors.
//   - On failure in FinalizeBlock: rolls back all contract state writes, keeps
//     the uerth fee paid (preventing free-CPU DoS), truncates the error text,
//     and atomically refunds every deposited coin back to msg.RefundPc as a
//     fresh shielded note.
func (h wasmPrivateActionHandler) ExecutePrivateAction(
	ctx sdk.Context,
	msg shieldedtypes.PrivateMsg,
	prepared any,
) (any, error) {
	m, ok := msg.(*shieldedtypes.MsgExecuteContractPrivate)
	if !ok {
		return nil, shieldedtypes.ErrInvalidVaultAction.Wrapf("unexpected msg type %T", msg)
	}
	p, ok := prepared.(preparedPrivateWasm)
	if !ok {
		return nil, shieldedtypes.ErrInvalidVaultAction.Wrap("missing prepared private wasm call")
	}

	positions, err := shieldedkeeper.AuthorizedPositions(ctx, m)
	if err != nil {
		return nil, err
	}
	var bundlePos []uint64
	if len(positions) > 0 {
		bundlePos = positions[0]
	}

	// CH-C2: Never execute untrusted Wasm in CheckTx / ReCheckTx. Bundle proofs,
	// contract existence, remainder invariants, and fee nullifier spending in
	// checkState are already verified; defer Wasm execution to FinalizeBlock.
	// Note: check ExecMode explicitly because Cosmos SDK Simulate sets both
	// IsCheckTx()==true and ExecMode()==ExecModeSimulate.
	if ctx.ExecMode() == sdk.ExecModeCheck || ctx.ExecMode() == sdk.ExecModeReCheck {
		if rm, ok := ctx.Value(resultMeterKey{}).(*resultMeter); ok && rm != nil {
			rm.anteCapped = true
		}
		return &shieldedtypes.MsgExecuteContractPrivateResponse{
			Positions: bundlePos,
			Refunded:  false,
		}, nil
	}

	contractStr := m.Contract
	deposited := make(sdk.Coins, 0, len(p.remainders))
	for _, r := range p.remainders {
		coin, err := h.shielded.ReleaseToModule(ctx, m, r.Denom, shieldedtypes.WasmVaultModuleName)
		if err != nil {
			return nil, err
		}
		if err := h.shielded.CreditVault(ctx, contractStr, coin); err != nil {
			return nil, err
		}
		deposited = append(deposited, coin)
	}
	deposited = deposited.Sort()

	wasmGasLimit := m.WasmGasLimit
	if ctx.ExecMode() == sdk.ExecModeSimulate {
		simLimit := privateWasmSimGasLimitOf(ctx, h.simGasLimit)
		if wasmGasLimit > simLimit {
			wasmGasLimit = simLimit
		}
	}

	execCtx, write := ctx.CacheContext()
	execCtx = shieldedkeeper.WithoutAuthorization(execCtx)
	execCtx = execCtx.WithGasMeter(storetypes.NewGasMeter(wasmGasLimit))
	// Isolate a fresh child resultMeter and mark nestedMsgKey so reverted
	// CosmosMsg::Any submessages cannot corrupt the parent tx's resultMeter
	// and nested errors are truncated cleanly.
	execCtx = execCtx.WithValue(resultMeterKey{}, &resultMeter{})
	execCtx = execCtx.WithValue(nestedMsgKey{}, true)
	execCtx = withVaultDeposit(execCtx, contractStr, deposited)

	data, execErr := h.safeExecute(execCtx, p.contractAddr, WasmPrivateCallerAddress(), m.Msg)
	if execErr == nil {
		resp := &shieldedtypes.MsgExecuteContractPrivateResponse{
			Data:      data,
			Positions: bundlePos,
			Refunded:  false,
		}
		execErr = h.checkPrivateWasmResultCap(execCtx, resp, contractStr, deposited)
		if execErr == nil {
			write()
			if len(deposited) > 0 {
				ctx.EventManager().EmitEvent(sdk.NewEvent(
					shieldedtypes.EventTypeVaultDeposit,
					sdk.NewAttribute(shieldedtypes.AttributeKeyContract, contractStr),
					sdk.NewAttribute(shieldedtypes.AttributeKeyAmount, deposited.String()),
				))
			}
			if rm, ok := ctx.Value(resultMeterKey{}).(*resultMeter); ok && rm != nil {
				rm.anteCapped = true
			}
			return resp, nil
		}
	}

	// Reject reverting calls in Simulate before they reach a block.
	if ctx.ExecMode() != sdk.ExecModeFinalize {
		return nil, truncateErr(execErr)
	}

	// In FinalizeBlock, contract state writes were discarded with execCtx;
	// keep the uerth fee paid and atomically refund every deposited coin back
	// to refund_pc as a fresh shielded note.
	var refundPos []uint64
	for _, coin := range deposited {
		pos, err := h.shielded.MintFromVault(ctx, contractStr, coin, m.RefundPc, m.RefundCiphertext)
		if err != nil {
			return nil, errorsmod.Wrapf(err, "refunding %s after private contract revert", coin)
		}
		refundPos = append(refundPos, pos...)
	}
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		shieldedtypes.EventTypeVaultRefund,
		sdk.NewAttribute(shieldedtypes.AttributeKeyContract, contractStr),
		sdk.NewAttribute(shieldedtypes.AttributeKeyAmount, deposited.String()),
		sdk.NewAttribute(shieldedtypes.AttributeKeyError, truncateText(execErr.Error())),
	))
	if rm, ok := ctx.Value(resultMeterKey{}).(*resultMeter); ok && rm != nil {
		rm.anteCapped = true
	}
	return &shieldedtypes.MsgExecuteContractPrivateResponse{
		Positions:       bundlePos,
		Refunded:        true,
		RefundPositions: refundPos,
	}, nil
}

// checkPrivateWasmResultCap enforces resultcap byte limits and excess byte gas
// surcharge on the contract's emitted events and response payload BEFORE
// write() commits state. Any breach or out-of-gas panic is returned as an
// error so FinalizeBlock rolls back cleanly and refunds deposited funds.
func (h wasmPrivateActionHandler) checkPrivateWasmResultCap(
	execCtx sdk.Context,
	resp *shieldedtypes.MsgExecuteContractPrivateResponse,
	contractStr string,
	deposited sdk.Coins,
) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if oog, ok := r.(storetypes.ErrorOutOfGas); ok {
				err = shieldedtypes.ErrInvalidVaultAction.Wrapf("out of wasm gas: %s", oog.Descriptor)
				return
			}
			panic(r)
		}
	}()

	n := eventBytes(execCtx.EventManager().Events().ToABCIEvents())
	if len(deposited) > 0 {
		depEv := sdk.NewEvent(
			shieldedtypes.EventTypeVaultDeposit,
			sdk.NewAttribute(shieldedtypes.AttributeKeyContract, contractStr),
			sdk.NewAttribute(shieldedtypes.AttributeKeyAmount, deposited.String()),
		)
		n += eventBytes(sdk.Events{depEv}.ToABCIEvents())
	}
	if anyResp, aerr := codectypes.NewAnyWithValue(resp); aerr == nil {
		n += resultcap.ResponseByteWeight*uint64(anyResp.Size()) + resultEventOverhead
	} else {
		n += resultcap.ResponseByteWeight*uint64(resp.Size()) + resultEventOverhead
	}
	n += resultMsgOverhead

	if n > maxMsgResultBytes {
		return sdkerrors.ErrTxTooLarge.Wrapf("private contract result is %d bytes, over the %d-byte limit", n, maxMsgResultBytes)
	}
	if n > resultFreeBytes {
		owed := (n - resultFreeBytes) * resultGasPerByte
		execCtx.GasMeter().ConsumeGas(owed, "tx result bytes")
	}
	return nil
}

// safeExecute invokes wasmd.Execute and converts ErrorOutOfGas panics from the
// child wasm_gas_limit meter into a normal error so FinalizeBlock can cleanly
// refund deposited shielded funds.
func (h wasmPrivateActionHandler) safeExecute(
	ctx sdk.Context,
	contract, caller sdk.AccAddress,
	msg []byte,
) (data []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			if oog, ok := r.(storetypes.ErrorOutOfGas); ok {
				err = shieldedtypes.ErrInvalidVaultAction.Wrapf("out of wasm gas: %s", oog.Descriptor)
				return
			}
			panic(r)
		}
	}()
	return wasmkeeper.NewDefaultPermissionKeeper(h.wasm).Execute(ctx, contract, caller, msg, nil)
}

// --- CosmWasm Custom Messages (CosmosMsg::Custom) ---------------------------

type earthCustomMsg struct {
	MintShieldedNote *mintShieldedNoteMsg `json:"mint_shielded_note,omitempty"`
	TransferVault    *transferVaultMsg    `json:"transfer_vault,omitempty"`
	BurnVault        *burnVaultMsg        `json:"burn_vault,omitempty"`
	SwapVault        *swapVaultMsg        `json:"swap_vault,omitempty"`
	DepositToVault   *depositToVaultMsg   `json:"deposit_to_vault,omitempty"`
}

type mintShieldedNoteMsg struct {
	Denom      string `json:"denom"`
	Amount     string `json:"amount"`
	Pc         []byte `json:"pc"`
	Ciphertext []byte `json:"ciphertext"`
}

type transferVaultMsg struct {
	ToContract string `json:"to_contract"`
	Denom      string `json:"denom"`
	Amount     string `json:"amount"`
	ExecuteMsg []byte `json:"execute_msg,omitempty"`
}

type burnVaultMsg struct {
	Denom  string `json:"denom"`
	Amount string `json:"amount"`
}

type swapVaultMsg struct {
	DenomIn      string `json:"denom_in"`
	AmountIn     string `json:"amount_in"`
	DenomOut     string `json:"denom_out"`
	MinAmountOut string `json:"min_amount_out"`
	BurnOutput   bool   `json:"burn_output,omitempty"`
}

type depositToVaultMsg struct {
	Denom  string `json:"denom"`
	Amount string `json:"amount"`
}

// earthCustomMessenger handles Earth-native CosmosMsg::Custom messages for
// shielded contract vaults (MintShieldedNote, TransferVault, BurnVault,
// SwapVault, DepositToVault) and strips active vault_deposit frames on
// standard WasmMsg submessages to prevent reentrant deposit spoofing.
type earthCustomMessenger struct {
	inner    wasmkeeper.Messenger
	shielded shieldedkeeper.Keeper
	bank     bankkeeper.Keeper
	earth    earthmodulekeeper.Keeper
	dex      dexmodulekeeper.Keeper
	wasm     *wasmkeeper.Keeper
}

var _ wasmkeeper.Messenger = earthCustomMessenger{}

func (m earthCustomMessenger) DispatchMsg(
	ctx sdk.Context,
	contractAddr sdk.AccAddress,
	contractIBCPortID string,
	msg wasmvmtypes.CosmosMsg,
) ([]sdk.Event, [][]byte, [][]*codectypes.Any, error) {
	if msg.Custom != nil {
		return m.dispatchCustom(ctx, contractAddr, msg.Custom)
	}
	// Strip the parent's vault_deposit frame before forwarding ANY non-Custom
	// submessage (Wasm, Any, Stargate, IBC, etc.) so a contract cannot spoof or
	// double-count a shielded deposit through reentrancy via CosmosMsg::Any.
	ctx = withoutVaultDeposit(ctx)
	return m.inner.DispatchMsg(ctx, contractAddr, contractIBCPortID, msg)
}

func (m earthCustomMessenger) dispatchCustom(
	ctx sdk.Context,
	contractAddr sdk.AccAddress,
	raw json.RawMessage,
) ([]sdk.Event, [][]byte, [][]*codectypes.Any, error) {
	var env earthCustomMsg
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, nil, nil, shieldedtypes.ErrInvalidVaultAction.Wrapf("invalid earth custom msg: %v", err)
	}
	count := 0
	if env.MintShieldedNote != nil {
		count++
	}
	if env.TransferVault != nil {
		count++
	}
	if env.BurnVault != nil {
		count++
	}
	if env.SwapVault != nil {
		count++
	}
	if env.DepositToVault != nil {
		count++
	}
	if count != 1 {
		return nil, nil, nil, shieldedtypes.ErrInvalidVaultAction.Wrap("earth custom msg must set exactly one variant")
	}

	switch {
	case env.MintShieldedNote != nil:
		return m.handleMintShieldedNote(ctx, contractAddr, env.MintShieldedNote)
	case env.TransferVault != nil:
		return m.handleTransferVault(ctx, contractAddr, env.TransferVault)
	case env.BurnVault != nil:
		return m.handleBurnVault(ctx, contractAddr, env.BurnVault)
	case env.SwapVault != nil:
		return m.handleSwapVault(ctx, contractAddr, env.SwapVault)
	default:
		return m.handleDepositToVault(ctx, contractAddr, env.DepositToVault)
	}
}

func parsePositiveCoin(denom, amountStr string) (sdk.Coin, error) {
	if err := sdk.ValidateDenom(denom); err != nil {
		return sdk.Coin{}, shieldedtypes.ErrInvalidVaultAction.Wrapf("invalid denom %q: %v", denom, err)
	}
	amt, ok := math.NewIntFromString(amountStr)
	if !ok || !amt.IsPositive() {
		return sdk.Coin{}, shieldedtypes.ErrInvalidVaultAction.Wrapf("invalid positive amount %q", amountStr)
	}
	return sdk.NewCoin(denom, amt), nil
}

func (m earthCustomMessenger) handleMintShieldedNote(
	ctx sdk.Context,
	contractAddr sdk.AccAddress,
	req *mintShieldedNoteMsg,
) ([]sdk.Event, [][]byte, [][]*codectypes.Any, error) {
	coin, err := parsePositiveCoin(req.Denom, req.Amount)
	if err != nil {
		return nil, nil, nil, err
	}
	values, err := shieldedtypes.SplitNoteValues(coin.Amount)
	if err != nil {
		return nil, nil, nil, errorsmod.Wrapf(shieldedtypes.ErrInvalidNote, "%s: %v", coin.Denom, err)
	}
	if _, noteGas, err := m.shielded.PrivateGasPrices(ctx); err == nil && noteGas > 0 {
		ctx.GasMeter().ConsumeGas(noteGas*uint64(len(values)), "earth_vault_mint_note")
	}
	positions, err := m.shielded.MintFromVault(ctx, contractAddr.String(), coin, req.Pc, req.Ciphertext)
	if err != nil {
		return nil, nil, nil, err
	}
	ev := sdk.NewEvent(
		shieldedtypes.EventTypeVaultMint,
		sdk.NewAttribute(shieldedtypes.AttributeKeyContract, contractAddr.String()),
		sdk.NewAttribute(shieldedtypes.AttributeKeyAmount, coin.String()),
	)
	respBytes, _ := json.Marshal(struct {
		Positions []uint64 `json:"positions"`
	}{Positions: positions})
	return []sdk.Event{ev}, [][]byte{respBytes}, nil, nil
}

func (m earthCustomMessenger) handleTransferVault(
	ctx sdk.Context,
	contractAddr sdk.AccAddress,
	req *transferVaultMsg,
) ([]sdk.Event, [][]byte, [][]*codectypes.Any, error) {
	coin, err := parsePositiveCoin(req.Denom, req.Amount)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := m.bank.IsSendEnabledCoins(ctx, coin); err != nil {
		return nil, nil, nil, err
	}
	toBz, err := m.shielded.AddressCodec().StringToBytes(req.ToContract)
	if err != nil {
		return nil, nil, nil, shieldedtypes.ErrInvalidVaultAction.Wrapf("invalid to_contract: %v", err)
	}
	toAddr := sdk.AccAddress(toBz)
	if !m.wasm.HasContractInfo(ctx, toAddr) {
		return nil, nil, nil, shieldedtypes.ErrSendRestricted.Wrapf("transfer_vault recipient %s is not a CosmWasm contract", req.ToContract)
	}
	if err := m.shielded.TransferVault(ctx, contractAddr.String(), toAddr.String(), coin); err != nil {
		return nil, nil, nil, err
	}
	events := []sdk.Event{sdk.NewEvent(
		shieldedtypes.EventTypeVaultTransfer,
		sdk.NewAttribute(shieldedtypes.AttributeKeyContract, contractAddr.String()),
		sdk.NewAttribute(shieldedtypes.AttributeKeyToContract, toAddr.String()),
		sdk.NewAttribute(shieldedtypes.AttributeKeyAmount, coin.String()),
	)}

	var data [][]byte
	if len(req.ExecuteMsg) > 0 {
		if len(req.ExecuteMsg) > shieldedtypes.MaxPrivateWasmMsgBytes || !json.Valid(req.ExecuteMsg) {
			return nil, nil, nil, shieldedtypes.ErrInvalidVaultAction.Wrap("execute_msg must be valid JSON within size limit")
		}
		subCtx := withVaultDeposit(ctx, toAddr.String(), sdk.NewCoins(coin))
		res, err := wasmkeeper.NewDefaultPermissionKeeper(m.wasm).Execute(subCtx, toAddr, contractAddr, req.ExecuteMsg, nil)
		if err != nil {
			return nil, nil, nil, err
		}
		if len(res) > 0 {
			data = [][]byte{res}
		}
	}
	return events, data, nil, nil
}

func (m earthCustomMessenger) handleBurnVault(
	ctx sdk.Context,
	contractAddr sdk.AccAddress,
	req *burnVaultMsg,
) ([]sdk.Event, [][]byte, [][]*codectypes.Any, error) {
	coin, err := parsePositiveCoin(req.Denom, req.Amount)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := m.shielded.DebitVault(ctx, contractAddr.String(), coin); err != nil {
		return nil, nil, nil, err
	}
	coins := sdk.NewCoins(coin)
	if err := m.bank.BurnCoins(ctx, shieldedtypes.WasmVaultModuleName, coins); err != nil {
		return nil, nil, nil, err
	}
	if err := m.earth.RecordBurn(ctx, earthmoduletypes.SourceWasm, coins); err != nil {
		return nil, nil, nil, err
	}
	ev := sdk.NewEvent(
		shieldedtypes.EventTypeVaultBurn,
		sdk.NewAttribute(shieldedtypes.AttributeKeyContract, contractAddr.String()),
		sdk.NewAttribute(shieldedtypes.AttributeKeyAmount, coin.String()),
	)
	return []sdk.Event{ev}, nil, nil, nil
}

func (m earthCustomMessenger) handleSwapVault(
	ctx sdk.Context,
	contractAddr sdk.AccAddress,
	req *swapVaultMsg,
) ([]sdk.Event, [][]byte, [][]*codectypes.Any, error) {
	coinIn, err := parsePositiveCoin(req.DenomIn, req.AmountIn)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := sdk.ValidateDenom(req.DenomOut); err != nil {
		return nil, nil, nil, shieldedtypes.ErrInvalidVaultAction.Wrapf("invalid denom_out %q: %v", req.DenomOut, err)
	}
	minOut, ok := math.NewIntFromString(req.MinAmountOut)
	if !ok || minOut.IsNegative() {
		return nil, nil, nil, shieldedtypes.ErrInvalidVaultAction.Wrapf("invalid min_amount_out %q", req.MinAmountOut)
	}
	if err := m.bank.IsSendEnabledCoins(ctx, coinIn, sdk.NewCoin(req.DenomOut, math.ZeroInt())); err != nil {
		return nil, nil, nil, err
	}

	contractStr := contractAddr.String()
	if err := m.shielded.DebitVault(ctx, contractStr, coinIn); err != nil {
		return nil, nil, nil, err
	}
	swapCtx := m.shielded.VaultDepositContext(ctx)
	outCoin, err := m.dex.SwapExactInForModule(swapCtx, shieldedtypes.WasmVaultModuleName, coinIn, req.DenomOut, minOut)
	if err != nil {
		return nil, nil, nil, err
	}
	if req.BurnOutput {
		coins := sdk.NewCoins(outCoin)
		if err := m.bank.BurnCoins(ctx, shieldedtypes.WasmVaultModuleName, coins); err != nil {
			return nil, nil, nil, err
		}
		if err := m.earth.RecordBurn(ctx, earthmoduletypes.SourceWasm, coins); err != nil {
			return nil, nil, nil, err
		}
	} else {
		if err := m.shielded.CreditVault(ctx, contractStr, outCoin); err != nil {
			return nil, nil, nil, err
		}
	}

	burnedAttr := "false"
	if req.BurnOutput {
		burnedAttr = "true"
	}
	ev := sdk.NewEvent(
		shieldedtypes.EventTypeVaultSwap,
		sdk.NewAttribute(shieldedtypes.AttributeKeyContract, contractStr),
		sdk.NewAttribute(shieldedtypes.AttributeKeyAmount, outCoin.String()),
		sdk.NewAttribute(shieldedtypes.AttributeKeyBurned, burnedAttr),
	)
	respBytes, _ := json.Marshal(struct {
		Denom  string `json:"denom"`
		Amount string `json:"amount"`
		Burned bool   `json:"burned"`
	}{Denom: outCoin.Denom, Amount: outCoin.Amount.String(), Burned: req.BurnOutput})
	return []sdk.Event{ev}, [][]byte{respBytes}, nil, nil
}

func (m earthCustomMessenger) handleDepositToVault(
	ctx sdk.Context,
	contractAddr sdk.AccAddress,
	req *depositToVaultMsg,
) ([]sdk.Event, [][]byte, [][]*codectypes.Any, error) {
	coin, err := parsePositiveCoin(req.Denom, req.Amount)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := m.bank.IsSendEnabledCoins(ctx, coin); err != nil {
		return nil, nil, nil, err
	}
	depCtx := m.shielded.VaultDepositContext(ctx)
	if err := m.bank.SendCoinsFromAccountToModule(depCtx, contractAddr, shieldedtypes.WasmVaultModuleName, sdk.NewCoins(coin)); err != nil {
		return nil, nil, nil, err
	}
	if err := m.shielded.CreditVault(ctx, contractAddr.String(), coin); err != nil {
		return nil, nil, nil, err
	}
	ev := sdk.NewEvent(
		shieldedtypes.EventTypeVaultDeposit,
		sdk.NewAttribute(shieldedtypes.AttributeKeyContract, contractAddr.String()),
		sdk.NewAttribute(shieldedtypes.AttributeKeyAmount, coin.String()),
	)
	return []sdk.Event{ev}, nil, nil, nil
}
