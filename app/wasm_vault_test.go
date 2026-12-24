package app

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"cosmossdk.io/math"
	wasmtestdata "github.com/CosmWasm/wasmd/x/wasm/keeper/testdata"
	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"
	wasmvmtypes "github.com/CosmWasm/wasmvm/v3/types"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	dextypes "github.com/earth-network/earth/x/dex/types"
	earthtypes "github.com/earth-network/earth/x/earth/types"
	shieldedkeeper "github.com/earth-network/earth/x/shielded/keeper"
	shieldedtest "github.com/earth-network/earth/x/shielded/testutil"
	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
	"github.com/earth-network/earth/zk/privacy"
)

var wasmVaultProofs = filepath.Join("..", "x", "shielded", "testdata", "wasm_vault_proofs")

func initWasmVaultEnv(t *testing.T) *stakeEnv {
	t.Helper()
	e := initStakeEnv(t)
	e.proofDir = wasmVaultProofs
	return e
}

func (e *stakeEnv) uploadAndInstantiateReflect(label string) sdk.AccAddress {
	e.t.Helper()
	storeRes := e.run(e.signedTx(e.user, 8_000_000, 50_000, &wasmtypes.MsgStoreCode{
		Sender:       e.bech(e.userAddr()),
		WASMByteCode: wasmtestdata.ReflectContractWasm(),
	}))
	require.Equal(e.t, uint32(0), storeRes.Code, storeRes.Log)

	var storedID uint64
	for _, ev := range eventsOf(storeRes.Events, "store_code") {
		if v := ev["code_id"]; v != "" {
			_, _ = fmt.Sscan(v, &storedID)
		}
	}
	require.NotZero(e.t, storedID, "store_code event missing code_id")

	instRes := e.run(e.signedTx(e.user, 1_000_000, 10_000, &wasmtypes.MsgInstantiateContract{
		Sender: e.bech(e.userAddr()),
		Admin:  e.bech(e.userAddr()),
		CodeID: storedID,
		Label:  label,
		Msg:    []byte(`{}`),
	}))
	require.Equal(e.t, uint32(0), instRes.Code, instRes.Log)

	var addrStr string
	for _, ev := range eventsOf(instRes.Events, "instantiate") {
		if v := ev["_contract_address"]; v != "" {
			addrStr = v
		}
	}
	require.NotEmpty(e.t, addrStr, "instantiate event missing _contract_address")
	addr, err := sdk.AccAddressFromBech32(addrStr)
	require.NoError(e.t, err)
	return addr
}

func (e *stakeEnv) changeReflectOwner(contract, newOwner sdk.AccAddress) {
	e.t.Helper()
	payload, err := json.Marshal(map[string]any{
		"change_owner": map[string]string{"owner": e.bech(newOwner)},
	})
	require.NoError(e.t, err)
	res := e.run(e.signedTx(e.user, 500_000, 5_000, &wasmtypes.MsgExecuteContract{
		Sender:   e.bech(e.userAddr()),
		Contract: e.bech(contract),
		Msg:      payload,
	}))
	require.Equal(e.t, uint32(0), res.Code, res.Log)
}

func (e *stakeEnv) buyAnmlNote(erthAmount uint64) *wnote {
	e.t.Helper()
	out := e.w.fresh("uanml", 0)
	res := e.run(e.signedTx(e.user, 1_000_000, 10_000, &dextypes.MsgBuyAnml{
		Creator:      e.bech(e.userAddr()),
		TokenIn:      sdk.NewCoin("uerth", math.NewIntFromUint64(erthAmount)),
		MinAmountOut: "1",
		Pc:           privacy.FieldBytes(e.w.pc(out)),
		Ciphertext:   shieldedtest.BlindCT(fmt.Sprintf("buy-anml/%d", e.w.seq)),
	}))
	require.Equal(e.t, uint32(0), res.Code, res.Log)
	return e.minted(res, out)
}

func (e *stakeEnv) buildPrivateExec(
	contract sdk.AccAddress,
	execMsg []byte,
	anmlIn *wnote,
	anmlAmount uint64,
	wasmGas uint64,
	fee uint64,
) (*shieldedtypes.MsgExecuteContractPrivate, *pendingBundle, *wnote) {
	e.t.Helper()
	var p *pendingBundle
	var refundNote *wnote
	var refundPC, refundCT []byte

	if anmlIn != nil && anmlAmount > 0 {
		p = e.build(spend{denom: "uanml", inputs: []*wnote{anmlIn}, valueOut: anmlAmount, fee: fee})
		refundNote = e.w.fresh("uanml", 0)
		refundPC = privacy.FieldBytes(e.w.pc(refundNote))
		refundCT = shieldedtest.BlindCT(fmt.Sprintf("wasm-refund/%d", e.w.seq))
	} else {
		p = e.build(spend{denom: "uerth", fee: fee})
	}

	m := &shieldedtypes.MsgExecuteContractPrivate{
		Bundle:           p.b,
		Contract:         e.bech(contract),
		Msg:              execMsg,
		WasmGasLimit:     wasmGas,
		Fee:              fee,
		RefundPc:         refundPC,
		RefundCiphertext: refundCT,
	}
	e.prove(m, p)
	return m, p, refundNote
}

// TestWasmShieldedAnmlEndToEnd exercises the full shielded ANML lifecycle on
// real CosmWasm contracts (reflect_2_0.wasm) with real UltraHonk action proofs:
//
//  1. Anonymous shielded ANML deposit into ContractA via MsgExecuteContractPrivate
//  2. Contract queries (vault_balance, vault_balances, private_caller) + gRPC VaultBalances
//  3. Contract-to-contract ANML TransferVault (ContractA -> ContractB)
//  4. Contract payout to a winner directly in shielded ANML via MintShieldedNote
//  5. Contract BurnVault recorded in x/earth SourceWasm burn counter
//  6. Reverting private contract call: rejected in CheckTx, and in FinalizeBlock
//     keeps fee paid, leaves contract state untouched, and atomically refunds
//     the deposited ANML back to refund_pc as a fresh shielded note.
func TestWasmShieldedAnmlEndToEnd(t *testing.T) {
	e := initWasmVaultEnv(t)

	// Fund shielded ERTH notes (for private tx fees) and buy shielded ANML via DEX.
	e.shield(uint64(50 * ssErth))
	anmlNote := e.buyAnmlNote(uint64(300_000 * ssErth))
	require.Greater(t, anmlNote.value, uint64(2_000_000), "need at least 2 ANML for lifecycle test")

	// Deploy two real CosmWasm contracts (reflect_2_0.wasm).
	contractA := e.uploadAndInstantiateReflect("vault-contract-a")
	contractB := e.uploadAndInstantiateReflect("vault-contract-b")
	// Set ContractA's owner to WasmPrivateCallerAddress so ONLY MsgExecuteContractPrivate
	// can invoke reflect_msg on ContractA; leave ContractB owned by e.user so private
	// reflect_msg calls on ContractB revert (used for the atomic refund test).
	e.changeReflectOwner(contractA, WasmPrivateCallerAddress())

	const txFee = uint64(100_000)

	// --- 1. Anonymous shielded ANML deposit (1_000_000 uanml) into ContractA.
	// Using change_owner to itself succeeds iff info.sender == WasmPrivateCallerAddress().
	noopExec, err := json.Marshal(map[string]any{
		"change_owner": map[string]string{"owner": e.bech(WasmPrivateCallerAddress())},
	})
	require.NoError(t, err)
	depMsg, depBundle, _ := e.buildPrivateExec(contractA, noopExec, anmlNote, 1_000_000, 1_000_000, txFee)
	res := e.run(e.privateTx(depMsg))
	require.Equal(t, uint32(0), res.Code, res.Log)
	require.Empty(t, eventsOf(res.Events, shieldedtypes.EventTypeVaultRefund), "unexpected refund: %+v", eventsOf(res.Events, shieldedtypes.EventTypeVaultRefund))
	e.settle(depBundle)

	// ContractA has 1_000_000 uanml in wasm_vault and ZERO transparent uanml.
	balA, err := e.app.ShieldedKeeper.GetVaultBalance(e.ctx(), e.bech(contractA), "uanml")
	require.NoError(t, err)
	require.Equal(t, math.NewInt(1_000_000), balA)
	require.True(t, e.app.BankKeeper.GetBalance(e.ctx(), contractA, "uanml").Amount.IsZero(),
		"contract address must never hold transparent uanml")
	require.Equal(t, math.NewInt(1_000_000),
		e.app.BankKeeper.GetBalance(e.ctx(), e.app.ShieldedKeeper.WasmVaultAddress(), "uanml").Amount)

	// Verify gRPC/LCD Query/VaultBalances AND CosmWasm custom queries agree.
	qs := shieldedkeeper.NewQueryServerImpl(e.app.ShieldedKeeper)
	qResp, err := qs.VaultBalances(e.ctx(), &shieldedtypes.QueryVaultBalancesRequest{Contract: e.bech(contractA)})
	require.NoError(t, err)
	require.Len(t, qResp.Balances, 1)
	require.Equal(t, "uanml", qResp.Balances[0].Denom)
	require.Equal(t, math.NewInt(1_000_000), qResp.Balances[0].Amount)

	// Verify Earth custom queries (vault_balance, vault_balances, private_caller, vault_deposit).
	querier := appMembershipQuerier{
		personhood: e.app.PersonhoodKeeper,
		shielded:   e.app.ShieldedKeeper,
	}
	runCustomQuery := func(ctx sdk.Context, caller sdk.AccAddress, payload any) []byte {
		raw, err := json.Marshal(payload)
		require.NoError(t, err)
		out, err := querier.HandleQuery(ctx, caller, wasmvmtypes.QueryRequest{Custom: raw})
		require.NoError(t, err)
		return out
	}

	vbRaw := runCustomQuery(e.ctx(), contractA, map[string]any{
		"vault_balance": map[string]string{"denom": "uanml"},
	})
	var vbResp struct {
		Amount wasmCoinJSON `json:"amount"`
	}
	require.NoError(t, json.Unmarshal(vbRaw, &vbResp))
	require.Equal(t, "uanml", vbResp.Amount.Denom)
	require.Equal(t, "1000000", vbResp.Amount.Amount)

	vbsRaw := runCustomQuery(e.ctx(), contractA, map[string]any{"vault_balances": map[string]any{}})
	var vbsResp struct {
		Balances []wasmCoinJSON `json:"balances"`
	}
	require.NoError(t, json.Unmarshal(vbsRaw, &vbsResp))
	require.Len(t, vbsResp.Balances, 1)
	require.Equal(t, "1000000", vbsResp.Balances[0].Amount)

	pcRaw := runCustomQuery(e.ctx(), contractA, map[string]any{"private_caller": map[string]any{}})
	var pcResp struct {
		Address string `json:"address"`
	}
	require.NoError(t, json.Unmarshal(pcRaw, &pcResp))
	require.Equal(t, e.bech(WasmPrivateCallerAddress()), pcResp.Address)

	// Outside a private call, vault_deposit must be empty; inside a framed call, it matches.
	vdRaw := runCustomQuery(e.ctx(), contractA, map[string]any{"vault_deposit": map[string]any{}})
	var vdResp struct {
		Coins []wasmCoinJSON `json:"coins"`
	}
	require.NoError(t, json.Unmarshal(vdRaw, &vdResp))
	require.Empty(t, vdResp.Coins)

	framed := withVaultDeposit(e.ctx(), e.bech(contractA), sdk.NewCoins(sdk.NewInt64Coin("uanml", 1_000_000)))
	vdRaw = runCustomQuery(framed, contractA, map[string]any{"vault_deposit": map[string]any{}})
	require.NoError(t, json.Unmarshal(vdRaw, &vdResp))
	require.Equal(t, []wasmCoinJSON{{Denom: "uanml", Amount: "1000000"}}, vdResp.Coins)
	e.invariants()

	// Exercise Earth custom CosmWasm messages via the exact messenger wired into WasmKeeper.
	messenger := earthCustomMessenger{
		inner:    burnRecorder{inner: &stubMessenger{}, earth: e.app.EarthKeeper},
		shielded: e.app.ShieldedKeeper,
		bank:     e.app.BankKeeper,
		earth:    e.app.EarthKeeper,
		dex:      e.app.DexKeeper,
		wasm:     &e.app.WasmKeeper,
	}

	// --- 2. Contract-to-contract ANML TransferVault (300_000 uanml: A -> B) + atomic execute_msg.
	// Note: contractB's owner is e.user; switch it briefly to contractA to prove atomic execute_msg works too.
	e.changeReflectOwner(contractB, contractA)
	execOnB, err := json.Marshal(map[string]any{
		"change_owner": map[string]string{"owner": e.bech(e.userAddr())},
	})
	require.NoError(t, err)
	trPayload, err := json.Marshal(earthCustomMsg{
		TransferVault: &transferVaultMsg{
			ToContract: e.bech(contractB),
			Denom:      "uanml",
			Amount:     "300000",
			ExecuteMsg: execOnB,
		},
	})
	require.NoError(t, err)
	ctx := e.ctx()
	_, _, _, err = messenger.DispatchMsg(ctx, contractA, "", wasmvmtypes.CosmosMsg{Custom: trPayload})
	require.NoError(t, err)

	balA, _ = e.app.ShieldedKeeper.GetVaultBalance(ctx, e.bech(contractA), "uanml")
	balB, _ := e.app.ShieldedKeeper.GetVaultBalance(ctx, e.bech(contractB), "uanml")
	require.Equal(t, math.NewInt(700_000), balA)
	require.Equal(t, math.NewInt(300_000), balB)
	require.NoError(t, e.app.ShieldedKeeper.AssertInvariants(ctx))

	// --- 3. ContractA pays a winner directly in shielded ANML (500_000 uanml).
	winnerNote := e.w.fresh("uanml", 0)
	mintPayload, err := json.Marshal(earthCustomMsg{
		MintShieldedNote: &mintShieldedNoteMsg{
			Denom:      "uanml",
			Amount:     "500000",
			Pc:         privacy.FieldBytes(e.w.pc(winnerNote)),
			Ciphertext: shieldedtest.BlindCT("winner-anml-payout"),
		},
	})
	require.NoError(t, err)
	mintEvents, _, _, err := messenger.DispatchMsg(ctx, contractA, "", wasmvmtypes.CosmosMsg{Custom: mintPayload})
	require.NoError(t, err)
	require.NotEmpty(t, mintEvents)

	balA, _ = e.app.ShieldedKeeper.GetVaultBalance(ctx, e.bech(contractA), "uanml")
	require.Equal(t, math.NewInt(200_000), balA)
	require.NoError(t, e.app.ShieldedKeeper.AssertInvariants(ctx))

	// --- 4. ContractA swaps 100_000 uanml -> uerth and burns the ERTH output
	// via SwapVault(burn_output: true), then burns the remaining 100_000 uanml via BurnVault.
	swapBurnPayload, err := json.Marshal(earthCustomMsg{
		SwapVault: &swapVaultMsg{
			DenomIn:      "uanml",
			AmountIn:     "100000",
			DenomOut:     "uerth",
			MinAmountOut: "1",
			BurnOutput:   true,
		},
	})
	require.NoError(t, err)
	swapEvents, swapData, _, err := messenger.DispatchMsg(ctx, contractA, "", wasmvmtypes.CosmosMsg{Custom: swapBurnPayload})
	require.NoError(t, err)
	require.NotEmpty(t, swapEvents)
	require.Len(t, swapData, 1)
	var swapRes struct {
		Denom  string `json:"denom"`
		Amount string `json:"amount"`
		Burned bool   `json:"burned"`
	}
	require.NoError(t, json.Unmarshal(swapData[0], &swapRes))
	require.Equal(t, "uerth", swapRes.Denom)
	require.True(t, swapRes.Burned)
	burnedErth, ok := math.NewIntFromString(swapRes.Amount)
	require.True(t, ok && burnedErth.IsPositive())
	require.Equal(t, burnedErth, totalWasmBurn(t, ctx, e.app.EarthKeeper).AmountOf("uerth"))

	burnPayload, err := json.Marshal(earthCustomMsg{
		BurnVault: &burnVaultMsg{
			Denom:  "uanml",
			Amount: "100000",
		},
	})
	require.NoError(t, err)
	_, _, _, err = messenger.DispatchMsg(ctx, contractA, "", wasmvmtypes.CosmosMsg{Custom: burnPayload})
	require.NoError(t, err)

	balA, _ = e.app.ShieldedKeeper.GetVaultBalance(ctx, e.bech(contractA), "uanml")
	require.True(t, balA.IsZero())
	require.Equal(t, math.NewInt(100_000), totalWasmBurn(t, ctx, e.app.EarthKeeper).AmountOf("uanml"))
	require.NoError(t, e.app.ShieldedKeeper.AssertInvariants(ctx))
	require.NoError(t, e.app.DexKeeper.AssertInvariants(ctx))

	// --- 4b. DepositToVault(uerth) + SwapVault(uerth -> uanml, burn_output: false)
	// converts transparent contract ERTH (e.g. Caretaker inflow) into vault ANML.
	require.NoError(t, e.app.BankKeeper.SendCoins(ctx, e.userAddr(), contractA, sdk.NewCoins(sdk.NewInt64Coin("uerth", 500_000_000))))
	depVaultPayload, err := json.Marshal(earthCustomMsg{
		DepositToVault: &depositToVaultMsg{Denom: "uerth", Amount: "500000000"},
	})
	require.NoError(t, err)
	_, _, _, err = messenger.DispatchMsg(ctx, contractA, "", wasmvmtypes.CosmosMsg{Custom: depVaultPayload})
	require.NoError(t, err)
	swapToAnmlPayload, err := json.Marshal(earthCustomMsg{
		SwapVault: &swapVaultMsg{
			DenomIn:      "uerth",
			AmountIn:     "500000000",
			DenomOut:     "uanml",
			MinAmountOut: "1",
			BurnOutput:   false,
		},
	})
	require.NoError(t, err)
	_, _, _, err = messenger.DispatchMsg(ctx, contractA, "", wasmvmtypes.CosmosMsg{Custom: swapToAnmlPayload})
	require.NoError(t, err)
	balA, _ = e.app.ShieldedKeeper.GetVaultBalance(ctx, e.bech(contractA), "uanml")
	require.True(t, balA.IsPositive(), "ContractA must receive swapped ANML into its vault")
	require.NoError(t, e.app.ShieldedKeeper.AssertInvariants(ctx))
	require.NoError(t, e.app.DexKeeper.AssertInvariants(ctx))

	// --- 5. Revert safety: private call with 400_000 uanml deposit to ContractB
	// reverts because ContractB's owner is e.user (not WasmPrivateCallerAddress).
	//   - Simulate MUST reject it before broadcast.
	//   - CheckTx MUST skip untrusted Wasm execution (CH-C2: prevents free-CPU
	//     replay DoS), accept the valid fee bundle, and spend its fee nullifiers
	//     in checkState so a replay fails CheckTx immediately.
	//   - FinalizeBlock MUST keep fee paid, leave ContractB's vault unchanged,
	//     and atomically refund 400_000 uanml to refund_pc as a fresh shielded note!
	// Note: steps 2-4 ran on an uncached scratch ctx above; commit a clean block
	// first so ContractB's on-chain committed balance is checked cleanly.
	e.changeReflectOwner(contractB, e.userAddr())
	balBCommitted, _ := e.app.ShieldedKeeper.GetVaultBalance(e.ctx(), e.bech(contractB), "uanml")

	anmlChange := e.w.unspent("uanml", 400_000)
	require.NotNil(t, anmlChange)
	revMsg, revBundle, refundNote := e.buildPrivateExec(contractB, noopExec, anmlChange, 400_000, 1_000_000, txFee)
	revTx := e.privateTx(revMsg)

	_, _, simErr := e.app.Simulate(revTx)
	require.Error(t, simErr, "reverting private contract call must fail Simulate")

	chk := e.checkTx(revTx)
	require.Equal(t, uint32(0), chk.Code, "CheckTx must skip untrusted Wasm execution and admit valid fee bundle: %s", chk.Log)
	chkReplay := e.checkTx(revTx)
	require.NotEqual(t, uint32(0), chkReplay.Code, "replaying the same tx in CheckTx must fail on spent nullifier in checkState")

	res = e.run(revTx)
	require.Equal(t, uint32(0), res.Code, "FinalizeBlock must commit refund tx so fee stays paid: %s", res.Log)
	e.settle(revBundle)

	require.Len(t, feeEvents(t, res), 1, "fee must remain paid on FinalizeBlock revert")
	require.Len(t, eventsOf(res.Events, shieldedtypes.EventTypeVaultRefund), 1, "must emit shielded_vault_refund event")

	refunded := e.minted(res, refundNote)
	require.Equal(t, uint64(400_000), refunded.value, "full ANML deposit must be refunded as a shielded note")

	balBAfter, _ := e.app.ShieldedKeeper.GetVaultBalance(e.ctx(), e.bech(contractB), "uanml")
	require.Equal(t, balBCommitted, balBAfter, "reverted call must leave ContractB balance untouched")
	e.invariants()
}

// TestWasmVaultSecurityGuards verifies the structural invariants around
// wasm_vault: no stray deposits, no transparent uanml to humans, no
// TransferVault to non-contracts, no deposit spoofing across submessages, and
// no zero-signer bypass of MsgExecuteContractPrivate.
func TestWasmVaultSecurityGuards(t *testing.T) {
	e := initStakeEnv(t)

	// 1. Direct MsgSend to wasm_vault or wasm_private_caller is blocked.
	for _, modName := range []string{shieldedtypes.WasmVaultModuleName, shieldedtypes.WasmPrivateCallerModuleName} {
		addr := e.app.AuthKeeper.GetModuleAddress(modName)
		require.True(t, e.app.BankKeeper.BlockedAddr(addr), "%s must be blocked", modName)
		res := e.run(e.signedTx(e.user, 200_000, 5_000, &banktypes.MsgSend{
			FromAddress: e.bech(e.userAddr()),
			ToAddress:   e.bech(addr),
			Amount:      sdk.NewCoins(sdk.NewInt64Coin("uerth", 1)),
		}))
		require.NotEqual(t, uint32(0), res.Code, "MsgSend to %s must be refused", modName)
	}

	// 2. Keeper-level SendCoins into wasm_vault without vaultDepositCtx is refused.
	err := e.app.BankKeeper.SendCoinsFromAccountToModule(
		e.ctx(), e.userAddr(), shieldedtypes.WasmVaultModuleName, sdk.NewCoins(sdk.NewInt64Coin("uerth", 1)),
	)
	require.Error(t, err)
	require.Contains(t, err.Error(), "wasm_vault accepts coins only through shielded contract execution")

	// 3. Direct MsgServer.ExecuteContractPrivate without private ante is refused (zero-signer bypass guard).
	ms := shieldedkeeper.NewMsgServerImpl(e.app.ShieldedKeeper)
	_, err = ms.ExecuteContractPrivate(e.ctx(), &shieldedtypes.MsgExecuteContractPrivate{
		Bundle:       stubFeeBundle(1),
		Contract:     e.bech(e.userAddr()),
		Msg:          []byte(`{}`),
		WasmGasLimit: 100_000,
		Fee:          1_000,
	})
	require.ErrorIs(t, err, shieldedtypes.ErrUnauthorized)

	// 4. TransferVault to a non-contract human address is refused.
	contractA := e.uploadAndInstantiateReflect("guard-contract")
	messenger := earthCustomMessenger{
		inner:    &stubMessenger{},
		shielded: e.app.ShieldedKeeper,
		bank:     e.app.BankKeeper,
		earth:    e.app.EarthKeeper,
		wasm:     &e.app.WasmKeeper,
	}
	badTransfer, err := json.Marshal(earthCustomMsg{
		TransferVault: &transferVaultMsg{
			ToContract: e.bech(e.userAddr()),
			Denom:      "uanml",
			Amount:     "100",
		},
	})
	require.NoError(t, err)
	_, _, _, err = messenger.DispatchMsg(e.ctx(), contractA, "", wasmvmtypes.CosmosMsg{Custom: badTransfer})
	require.ErrorIs(t, err, shieldedtypes.ErrSendRestricted)

	// 5. vault_deposit frame isolation and reentrancy stripping on WasmMsg.
	contractB := e.uploadAndInstantiateReflect("guard-contract-b")
	depCoins := sdk.NewCoins(sdk.NewInt64Coin("uanml", 1_000_000))
	framedCtx := withVaultDeposit(e.ctx(), e.bech(contractA), depCoins)
	require.Equal(t, depCoins, vaultDepositFor(framedCtx, contractA))
	require.Empty(t, vaultDepositFor(framedCtx, contractB), "other contracts must not see contractA's deposit")

	// Standard WasmMsg submessage strips vault_deposit before reaching inner messenger.
	var seenInSub sdk.Coins
	spy := &spyMessenger{fn: func(ctx sdk.Context, addr sdk.AccAddress) {
		seenInSub = vaultDepositFor(ctx, addr)
	}}
	spyWrap := earthCustomMessenger{inner: spy}
	_, _, _, err = spyWrap.DispatchMsg(framedCtx, contractA, "", wasmvmtypes.CosmosMsg{
		Wasm: &wasmvmtypes.WasmMsg{Execute: &wasmvmtypes.ExecuteMsg{
			ContractAddr: e.bech(contractA),
			Msg:          []byte(`{}`),
		}},
	})
	require.NoError(t, err)
	require.Empty(t, seenInSub, "WasmMsg submessage must strip parent vault_deposit to prevent reentrancy spoofing")

	// CosmosMsg::Any submessage (e.g. wrapping /cosmwasm.wasm.v1.MsgExecuteContract)
	// must ALSO strip vault_deposit before reaching inner messenger.
	seenInSub = depCoins
	_, _, _, err = spyWrap.DispatchMsg(framedCtx, contractA, "", wasmvmtypes.CosmosMsg{
		Any: &wasmvmtypes.AnyMsg{
			TypeURL: "/cosmwasm.wasm.v1.MsgExecuteContract",
			Value:   []byte(`{}`),
		},
	})
	require.NoError(t, err)
	require.Empty(t, seenInSub, "Any submessage must strip parent vault_deposit to prevent reentrancy spoofing")

	// WithoutAuthorization strips private-ante authorization before contract execution.
	dummyExec := &shieldedtypes.MsgExecuteContractPrivate{
		Bundle:       stubFeeBundle(1),
		Contract:     e.bech(contractA),
		Msg:          []byte(`{"ping":{}}`),
		WasmGasLimit: 100_000,
		Fee:          1000,
	}
	dummyExec.Bundle.Balances = []shieldedtypes.ValueBalance{{Denom: "uerth", Amount: 1000}}
	authCtx, err := shieldedkeeper.AuthorizeMsg(e.ctx(), dummyExec, [][]uint64{{0, 1}})
	require.NoError(t, err)
	_, err = shieldedkeeper.AuthorizedPositions(authCtx, dummyExec)
	require.NoError(t, err)
	strippedCtx := shieldedkeeper.WithoutAuthorization(authCtx)
	_, err = shieldedkeeper.AuthorizedPositions(strippedCtx, dummyExec)
	require.ErrorIs(t, err, shieldedtypes.ErrUnauthorized)

	// 6. ValidateBasic checks on MsgExecuteContractPrivate.
	base := &shieldedtypes.MsgExecuteContractPrivate{
		Bundle:       stubFeeBundle(1),
		Contract:     e.bech(contractA),
		Msg:          []byte(`{"ping":{}}`),
		WasmGasLimit: 100_000,
		Fee:          1000,
	}
	base.Bundle.Balances = []shieldedtypes.ValueBalance{{Denom: "uerth", Amount: 1000}}
	require.NoError(t, base.ValidateBasic())

	// Releasing uanml without refund_pc fails ValidateBasic.
	withRem := *base
	withRem.Bundle.Balances = []shieldedtypes.ValueBalance{
		{Denom: "uanml", Amount: 500},
		{Denom: "uerth", Amount: 1000},
	}
	require.Error(t, withRem.ValidateBasic(), "releasing value without refund_pc must fail")

	// Providing refund_pc with zero remainder fails ValidateBasic.
	extraRefund := *base
	extraRefund.RefundPc = privacy.FieldBytes(ssDet("extra", 1))
	extraRefund.RefundCiphertext = shieldedtest.BlindCT("extra")
	require.Error(t, extraRefund.ValidateBasic(), "refund_pc without remainder must fail")

	// Invalid JSON or out-of-range wasm_gas_limit fails ValidateBasic.
	badJSON := *base
	badJSON.Msg = []byte(`{not json`)
	require.Error(t, badJSON.ValidateBasic())

	badGas := *base
	badGas.WasmGasLimit = shieldedtypes.MaxPrivateWasmGas + 1
	require.Error(t, badGas.ValidateBasic())
	_ = earthtypes.SourceWasm
}

type spyMessenger struct {
	fn func(ctx sdk.Context, addr sdk.AccAddress)
}

func (s *spyMessenger) DispatchMsg(
	ctx sdk.Context,
	contractAddr sdk.AccAddress,
	_ string,
	_ wasmvmtypes.CosmosMsg,
) ([]sdk.Event, [][]byte, [][]*codectypes.Any, error) {
	s.fn(ctx, contractAddr)
	return nil, nil, nil, nil
}
