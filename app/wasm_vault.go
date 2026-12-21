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
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	bankkeeper "github.com/cosmos/cosmos-sdk/x/bank/keeper"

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

// preparedPrivateWasm is carried from CheckPrivateAction to ExecutePrivateAction.
type preparedPrivateWasm struct {
	contractAddr sdk.AccAddress
	remainders   []shieldedtypes.Remainder
}

// wasmPrivateActionHandler implements x/shielded's PrivateActionHandler and
// PrivateActionExecutor for MsgExecuteContractPrivate.
type wasmPrivateActionHandler struct {
	shielded shieldedkeeper.Keeper
	wasm     *wasmkeeper.Keeper
}

var (
	_ shieldedtypes.PrivateActionHandler  = wasmPrivateActionHandler{}
	_ shieldedtypes.PrivateActionExecutor = wasmPrivateActionHandler{}
)

func (h wasmPrivateActionHandler) PrivateActionGas(_ context.Context, msg shieldedtypes.PrivateMsg) (uint64, error) {
	m, ok := msg.(*shieldedtypes.MsgExecuteContractPrivate)
	if !ok {
		return 0, shieldedtypes.ErrInvalidVaultAction.Wrapf("unexpected msg type %T", msg)
	}
	return shieldedtypes.BasePrivateWasmGas + m.WasmGasLimit, nil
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
		if h.shielded.IsPoolLocked(r.Denom) {
			return nil, shieldedtypes.ErrSendRestricted.Wrapf("%s leaves the pool only through its module's withdrawal", r.Denom)
		}
	}
	if len(rem) > 0 {
		if err := h.shielded.CheckMint(ctx, m.RefundPc, m.RefundCiphertext); err != nil {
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
//   - Releases all remainder coins into wasm_vault and credits contractAddr.
//   - Runs WasmKeeper.Execute inside a CacheContext with a strict gas meter
//     bounded to msg.WasmGasLimit and vault_deposit set to the released coins.
//   - On success: commits the CacheContext and returns contract data.
//   - On failure in CheckTx / ReCheckTx / Simulate: returns the error so invalid
//     or reverting calls are rejected cleanly before entering a block.
//   - On failure in FinalizeBlock: rolls back all contract state writes, keeps
//     the uerth fee paid (preventing free-CPU DoS), and atomically refunds
//     every deposited coin back to msg.RefundPc as a fresh shielded note.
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

	execCtx, write := ctx.CacheContext()
	execCtx = shieldedkeeper.WithoutAuthorization(execCtx)
	execCtx = execCtx.WithGasMeter(storetypes.NewGasMeter(m.WasmGasLimit))
	execCtx = withVaultDeposit(execCtx, contractStr, deposited)

	data, execErr := h.safeExecute(execCtx, p.contractAddr, WasmPrivateCallerAddress(), m.Msg)
	if execErr == nil {
		write()
		if len(deposited) > 0 {
			ctx.EventManager().EmitEvent(sdk.NewEvent(
				shieldedtypes.EventTypeVaultDeposit,
				sdk.NewAttribute(shieldedtypes.AttributeKeyContract, contractStr),
				sdk.NewAttribute(shieldedtypes.AttributeKeyAmount, deposited.String()),
			))
		}
		return &shieldedtypes.MsgExecuteContractPrivateResponse{
			Data:      data,
			Positions: bundlePos,
			Refunded:  false,
		}, nil
	}

	// Reject reverting calls in CheckTx/Simulate before they reach a block.
	if ctx.ExecMode() != sdk.ExecModeFinalize {
		return nil, execErr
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
		sdk.NewAttribute(shieldedtypes.AttributeKeyError, execErr.Error()),
	))
	return &shieldedtypes.MsgExecuteContractPrivateResponse{
		Positions:       bundlePos,
		Refunded:        true,
		RefundPositions: refundPos,
	}, nil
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
