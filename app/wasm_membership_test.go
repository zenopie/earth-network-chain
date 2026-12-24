package app

import (
	"encoding/json"
	"fmt"
	"testing"

	"cosmossdk.io/log"
	storetypes "cosmossdk.io/store/types"
	wasmkeeper "github.com/CosmWasm/wasmd/x/wasm/keeper"
	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"
	wasmvmtypes "github.com/CosmWasm/wasmvm/v3/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/earth-network/earth/zk/privacy"
	"strings"

	personhoodtypes "github.com/earth-network/earth/x/personhood/types"
	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
)

func TestAppScopeDomainSeparation(t *testing.T) {
	contractA := sdk.AccAddress([]byte("contract_a_address__")).String()
	contractB := sdk.AccAddress([]byte("contract_b_address__")).String()

	appA := privacy.AppScope(contractA, []byte("round:1:ticket:1"))
	appB := privacy.AppScope(contractB, []byte("round:1:ticket:1"))
	require.NotEqual(t, appA, appB, "different contracts must get isolated scopes for identical app_scope bytes")

	// Must never collide with any protocol scope even if a contract passes the exact protocol tag name.
	for name, protoScope := range map[string]interface{}{
		"claim0":        privacy.ClaimScope(0),
		"caretaker":     privacy.CaretakerScope(),
		"handle":        privacy.HandleScope(),
		"proposal":      privacy.ProposalScope(1, 0),
		"removal":       privacy.RemovalScope(1),
		"propose_remov": privacy.ProposeRemovalScope(1, 0),
	} {
		require.NotEqual(t, privacy.AppScope(contractA, []byte(name)), protoScope,
			"app scope must never collide with protocol scope %s", name)
	}

	// Signal must bind chainID, contract address, and payload.
	s1 := privacy.AppSignal("earth-3", contractA, []byte("payload"))
	s2 := privacy.AppSignal("earth-testnet", contractA, []byte("payload"))
	s3 := privacy.AppSignal("earth-3", contractB, []byte("payload"))
	require.NotEqual(t, s1, s2, "signal must bind chain_id")
	require.NotEqual(t, s1, s3, "signal must bind calling contract address")
}

func TestAppMembershipQuerierMetersGasAndRejectsBadAnchor(t *testing.T) {
	appOptions := make(simtestutil.AppOptionsMap, 0)
	appOptions[flags.FlagHome] = t.TempDir()

	a := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true, appOptions, baseapp.SetChainID("earth-membership-test"))
	ctx := a.NewUncachedContext(false, cmtproto.Header{ChainID: "earth-membership-test"}).
		WithExecMode(sdk.ExecModeFinalize).
		WithGasMeter(storetypes.NewGasMeter(10_000_000))

	q := appMembershipQuerier{
		personhood: a.PersonhoodKeeper,
		shielded:   a.ShieldedKeeper,
	}

	maxPred := int64(100)
	req := earthCustomQuery{
		VerifyMembership: &verifyAppMembershipRequest{
			AppScope:       []byte("round:1:ticket:1"),
			Signal:         []byte("test-signal"),
			Root:           make([]byte, 32),
			Nullifier:      make([]byte, 32),
			Proof:          []byte{1, 2, 3, 4},
			MaxPredecessor: &maxPred,
		},
	}
	raw, err := json.Marshal(req)
	require.NoError(t, err)

	caller := sdk.AccAddress([]byte("zoo_casino_contract_"))
	gasBefore := ctx.GasMeter().GasConsumed()

	_, err = q.HandleQuery(ctx, caller, wasmvmtypes.QueryRequest{Custom: raw})
	require.Error(t, err, "unknown identity root must fail CheckMembership")

	gasAfter := ctx.GasMeter().GasConsumed()
	require.Greater(t, gasAfter, gasBefore, "must consume UltraHonk verification gas upfront")
}

// TestAuditCHH1_VerifyMembershipGuards verifies CH-H1:
//   - Read-only /smart/ query (ExecModeCheck) and ReCheckTx are rejected with 0 gas consumed.
//   - Consensus gas floor MinMembershipVerifyGas applies even if params.ProofVerificationGas is lowered.
//   - ExecModeFinalize enforces MaxPrivateActionsPerBlock via CountPrivateActions.
//   - ExecModeSimulate meters gas and validates proof length without running CGo UltraHonk.
func TestAuditCHH1_VerifyMembershipGuards(t *testing.T) {
	appOptions := make(simtestutil.AppOptionsMap, 0)
	appOptions[flags.FlagHome] = t.TempDir()

	a := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true, appOptions, baseapp.SetChainID("earth-membership-chh1"))
	q := appMembershipQuerier{
		personhood: a.PersonhoodKeeper,
		shielded:   a.ShieldedKeeper,
	}
	caller := sdk.AccAddress([]byte("zoo_casino_contract_"))

	req := earthCustomQuery{
		VerifyMembership: &verifyAppMembershipRequest{
			AppScope:  []byte("round:1:ticket:1"),
			Signal:    []byte("test-signal"),
			Root:      make([]byte, 32),
			Nullifier: make([]byte, 32),
			Proof:     make([]byte, shieldedtypes.ProofBytes),
		},
	}
	raw, err := json.Marshal(req)
	require.NoError(t, err)

	// 1. Read-only /smart/ query (ExecModeCheck) & ExecModeReCheck rejected before gas/CGo.
	for _, mode := range []sdk.ExecMode{sdk.ExecModeCheck, sdk.ExecModeReCheck} {
		qCtx := a.NewUncachedContext(true, cmtproto.Header{ChainID: "earth-membership-chh1"}).
			WithExecMode(mode).
			WithGasMeter(storetypes.NewGasMeter(10_000_000))
		_, err := q.HandleQuery(qCtx, caller, wasmvmtypes.QueryRequest{Custom: raw})
		require.Error(t, err)
		require.Contains(t, err.Error(), "only available during transaction execution")
		require.Zero(t, qCtx.GasMeter().GasConsumed(), "must reject before touching gas/CGo")
	}

	// 2. Consensus gas floor: even if params.ProofVerificationGas is lowered to 1,
	// VerifyMembership still charges at least MinMembershipVerifyGas.
	finCtx := a.NewUncachedContext(false, cmtproto.Header{ChainID: "earth-membership-chh1"}).
		WithExecMode(sdk.ExecModeFinalize).
		WithGasMeter(storetypes.NewGasMeter(10_000_000))
	params := shieldedtypes.DefaultParams()
	params.ProofVerificationGas = 1
	require.NoError(t, a.ShieldedKeeper.Params.Set(finCtx, params))
	require.NoError(t, a.PersonhoodKeeper.Params.Set(finCtx, personhoodtypes.DefaultParams()))

	_, err = q.HandleQuery(finCtx, caller, wasmvmtypes.QueryRequest{Custom: raw})
	require.Error(t, err) // bad anchor
	require.GreaterOrEqual(t, finCtx.GasMeter().GasConsumed(), MinMembershipVerifyGas,
		"consensus gas floor must prevent governance from underpricing CGo verification")

	// 3. Per-block proof cap enforced in ExecModeFinalize.
	// Record an empty identity root anchor via EndBlocker so CheckMembership passes and reaches CountPrivateActions.
	emptyRoot, err := a.PersonhoodKeeper.CurrentIdentityRoot(finCtx)
	require.NoError(t, err)
	require.NoError(t, a.PersonhoodKeeper.EndBlocker(finCtx))
	req.VerifyMembership.Root = emptyRoot
	rawValidRoot, err := json.Marshal(req)
	require.NoError(t, err)

	// Simulate skips CGo verification and succeeds with full gas charged.
	simCtx := finCtx.WithExecMode(sdk.ExecModeSimulate).WithGasMeter(storetypes.NewGasMeter(10_000_000))
	simOut, err := q.HandleQuery(simCtx, caller, wasmvmtypes.QueryRequest{Custom: rawValidRoot})
	require.NoError(t, err, "Simulate must succeed without CGo when anchor and proof length are valid")
	require.GreaterOrEqual(t, simCtx.GasMeter().GasConsumed(), MinMembershipVerifyGas)
	var simResp verifyAppMembershipResponse
	require.NoError(t, json.Unmarshal(simOut, &simResp))
	require.True(t, simResp.Valid)

	// Fill PrivateActionCount to MaxPrivateActionsPerBlock -> Finalize rejects with ErrBlockCap.
	require.NoError(t, a.ShieldedKeeper.PrivateActionCount.Set(finCtx, uint64(params.MaxPrivateActionsPerBlock)))
	finCtx2 := finCtx.WithGasMeter(storetypes.NewGasMeter(10_000_000))
	_, err = q.HandleQuery(finCtx2, caller, wasmvmtypes.QueryRequest{Custom: rawValidRoot})
	require.ErrorIs(t, err, shieldedtypes.ErrBlockCap)
}

// TestAuditCHH2_ZeroBoundsPreserved verifies CH-H2: explicit 0 for
// max_activation / max_predecessor is preserved (nil defaults to NoBound).
func TestAuditCHH2_ZeroBoundsPreserved(t *testing.T) {
	var omitted verifyAppMembershipRequest
	require.NoError(t, json.Unmarshal([]byte(`{"app_scope":"YQ==","signal":"","root":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=","nullifier":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=","proof":"AQ=="}`), &omitted))
	require.Nil(t, omitted.MaxActivation)
	require.Nil(t, omitted.MaxPredecessor)

	var explicitZero verifyAppMembershipRequest
	require.NoError(t, json.Unmarshal([]byte(`{"app_scope":"YQ==","signal":"","root":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=","nullifier":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=","proof":"AQ==","max_activation":0,"max_predecessor":0}`), &explicitZero))
	require.NotNil(t, explicitZero.MaxActivation)
	require.NotNil(t, explicitZero.MaxPredecessor)
	require.Equal(t, int64(0), *explicitZero.MaxActivation)
	require.Equal(t, int64(0), *explicitZero.MaxPredecessor)

	// Negative bound must be rejected cleanly.
	appOptions := make(simtestutil.AppOptionsMap, 0)
	appOptions[flags.FlagHome] = t.TempDir()
	a := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true, appOptions, baseapp.SetChainID("earth-membership-chh2"))
	ctx := a.NewUncachedContext(false, cmtproto.Header{ChainID: "earth-membership-chh2"}).
		WithExecMode(sdk.ExecModeFinalize).
		WithGasMeter(storetypes.NewGasMeter(10_000_000))
	q := appMembershipQuerier{personhood: a.PersonhoodKeeper, shielded: a.ShieldedKeeper}
	neg := int64(-1)
	raw, err := json.Marshal(earthCustomQuery{
		VerifyMembership: &verifyAppMembershipRequest{
			AppScope:       []byte("s"),
			Root:           make([]byte, 32),
			Nullifier:      make([]byte, 32),
			Proof:          []byte{1},
			MaxPredecessor: &neg,
		},
	})
	require.NoError(t, err)
	_, err = q.HandleQuery(ctx, sdk.AccAddress([]byte("zoo_casino_contract_")), wasmvmtypes.QueryRequest{Custom: raw})
	require.Error(t, err)
	require.Contains(t, err.Error(), "non-negative")
	_ = personhoodtypes.NoBound
}

// TestAuditCHL3_VaultQueryCanonicalizesBech32 verifies CH-L3: uppercase Bech32
// contract addresses resolve to the canonical vault balance.
func TestAuditCHL3_VaultQueryCanonicalizesBech32(t *testing.T) {
	appOptions := make(simtestutil.AppOptionsMap, 0)
	appOptions[flags.FlagHome] = t.TempDir()
	a := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true, appOptions, baseapp.SetChainID("earth-membership-chl3"))
	ctx := a.NewUncachedContext(false, cmtproto.Header{ChainID: "earth-membership-chl3"})

	contract := sdk.AccAddress([]byte("vault_contract_addr_"))
	canon, err := a.ShieldedKeeper.AddressCodec().BytesToString(contract)
	require.NoError(t, err)
	require.NoError(t, a.ShieldedKeeper.CreditVault(ctx, canon, sdk.NewInt64Coin("uanml", 777)))

	q := appMembershipQuerier{personhood: a.PersonhoodKeeper, shielded: a.ShieldedKeeper}
	upper := strings.ToUpper(canon)

	rawBal, err := json.Marshal(earthCustomQuery{
		VaultBalance: &vaultBalanceQueryRequest{Contract: upper, Denom: "uanml"},
	})
	require.NoError(t, err)
	out, err := q.HandleQuery(ctx, contract, wasmvmtypes.QueryRequest{Custom: rawBal})
	require.NoError(t, err)
	var balResp struct {
		Amount wasmCoinJSON `json:"amount"`
	}
	require.NoError(t, json.Unmarshal(out, &balResp))
	require.Equal(t, "777", balResp.Amount.Amount)

	rawBals, err := json.Marshal(earthCustomQuery{
		VaultBalances: &vaultBalancesQueryRequest{Contract: upper},
	})
	require.NoError(t, err)
	out, err = q.HandleQuery(ctx, contract, wasmvmtypes.QueryRequest{Custom: rawBals})
	require.NoError(t, err)
	var balsResp struct {
		Balances []wasmCoinJSON `json:"balances"`
	}
	require.NoError(t, json.Unmarshal(out, &balsResp))
	require.Len(t, balsResp.Balances, 1)
	require.Equal(t, "777", balsResp.Balances[0].Amount)
}

// TestAuditR2H1_WasmQueryHandlerBlockCapPersistsAcrossCacheContext verifies R2-H1:
// wasmd's QueryHandler.Query wraps every custom query in a discarded CacheContext,
// so VerifyMembership must enforce the per-block proof cap via ShieldedKeeper's
// pointer-backed blockWasmProofs counter (shared with PrivateActionCount).
func TestAuditR2H1_WasmQueryHandlerBlockCapPersistsAcrossCacheContext(t *testing.T) {
	appOptions := make(simtestutil.AppOptionsMap, 0)
	appOptions[flags.FlagHome] = t.TempDir()

	a := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true, appOptions, baseapp.SetChainID("earth-membership-r2h1"))
	finCtx := a.NewUncachedContext(false, cmtproto.Header{ChainID: "earth-membership-r2h1", Height: 10}).
		WithExecMode(sdk.ExecModeFinalize).
		WithHeaderHash([]byte("block-hash-10"))

	params := shieldedtypes.DefaultParams()
	require.NoError(t, a.ShieldedKeeper.Params.Set(finCtx, params))
	require.NoError(t, a.PersonhoodKeeper.Params.Set(finCtx, personhoodtypes.DefaultParams()))
	emptyRoot, err := a.PersonhoodKeeper.CurrentIdentityRoot(finCtx)
	require.NoError(t, err)
	require.NoError(t, a.PersonhoodKeeper.EndBlocker(finCtx))

	// Pre-fill PrivateActionCount to MaxPrivateActionsPerBlock - 2 so only 2
	// VerifyMembership calls fit in this block.
	require.NoError(t, a.ShieldedKeeper.PrivateActionCount.Set(finCtx, uint64(params.MaxPrivateActionsPerBlock-2)))

	q := appMembershipQuerier{
		personhood: a.PersonhoodKeeper,
		shielded:   a.ShieldedKeeper,
	}
	caller := sdk.AccAddress([]byte("zoo_casino_contract_"))
	gasReg := wasmtypes.NewDefaultWasmGasRegister()

	reqJSON, err := json.Marshal(earthCustomQuery{
		VerifyMembership: &verifyAppMembershipRequest{
			AppScope:  []byte("round:1"),
			Signal:    []byte("sig"),
			Root:      emptyRoot,
			Nullifier: make([]byte, 32),
			Proof:     make([]byte, shieldedtypes.ProofBytes),
		},
	})
	require.NoError(t, err)
	wasmReq := wasmvmtypes.QueryRequest{Custom: reqJSON}

	vmGas := gasReg.ToWasmVMGas(10_000_000)
	blockCapErrCode := fmt.Sprintf("codespace: %s, code: %d", shieldedtypes.ErrBlockCap.Codespace(), shieldedtypes.ErrBlockCap.ABCICode())

	// Calls 1 and 2 pass CountWasmProof (and fail on missing membership VK / proof)
	// INSIDE wasmd's QueryHandler.Query (which discards its CacheContext!).
	for i := 1; i <= 2; i++ {
		callCtx := finCtx.WithGasMeter(storetypes.NewGasMeter(10_000_000))
		qh := wasmkeeper.NewQueryHandler(callCtx, q, caller, gasReg)
		_, qErr := qh.Query(wasmReq, vmGas)
		require.Error(t, qErr)
		require.NotContains(t, qErr.Error(), blockCapErrCode, "call %d should be admitted by block cap", i)
	}

	// Call 3 (MaxPrivateActionsPerBlock + 1) MUST fail with ErrBlockCap even though
	// QueryHandler.Query discarded the previous calls' CacheContexts!
	callCtx3 := finCtx.WithGasMeter(storetypes.NewGasMeter(10_000_000))
	qh3 := wasmkeeper.NewQueryHandler(callCtx3, q, caller, gasReg)
	_, qErr3 := qh3.Query(wasmReq, vmGas)
	require.Error(t, qErr3)
	require.Contains(t, qErr3.Error(), blockCapErrCode, "3rd call must trip unified block cap")

	// CountPrivateActions also sees the 2 wasm proofs and refuses another private action.
	require.ErrorIs(t, a.ShieldedKeeper.CountPrivateActions(finCtx, 1), shieldedtypes.ErrBlockCap)

	// Moving to the next block (height 11) resets blockWasmProofs automatically.
	nextCtx := finCtx.WithBlockHeight(11).WithHeaderHash([]byte("block-hash-11")).
		WithGasMeter(storetypes.NewGasMeter(10_000_000))
	require.NoError(t, a.ShieldedKeeper.PrivateActionCount.Set(nextCtx, 0))
	qhNext := wasmkeeper.NewQueryHandler(nextCtx, q, caller, gasReg)
	_, qErrNext := qhNext.Query(wasmReq, vmGas)
	require.Error(t, qErrNext)
	require.NotContains(t, qErrNext.Error(), blockCapErrCode, "new block must reset wasm proof counter")
}
