package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	wasmvmtypes "github.com/CosmWasm/wasmvm/v3/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	v1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	"github.com/earth-network/earth/app/resultcap"
	assemblytypes "github.com/earth-network/earth/x/assembly/types"
	dextypes "github.com/earth-network/earth/x/dex/types"
	personhoodtypes "github.com/earth-network/earth/x/personhood/types"
	shieldedkeeper "github.com/earth-network/earth/x/shielded/keeper"
	shieldedtest "github.com/earth-network/earth/x/shielded/testutil"
	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
	sskeeper "github.com/earth-network/earth/x/shieldedstaking/keeper"
	sstypes "github.com/earth-network/earth/x/shieldedstaking/types"
	"github.com/earth-network/earth/zk/privacy"
)

// TestAuditCHC1_PrivateWasmResultCapAndIsolation verifies CH-C1:
//   - Oversized events/response in MsgExecuteContractPrivate fail checkPrivateWasmResultCap
//     BEFORE write() commits state.
//   - Excess result bytes beyond resultFreeBytes charge GasPerByte against execCtx.GasMeter(),
//     turning OOG into an error cleanly.
//   - capResult skips redundant enforcement when resultMeter.anteCapped is true so
//     MsgServer.ExecuteContractPrivate never fails runMsgs after ante already committed.
//   - EventTypeVaultRefund truncates long errors via truncateText.
func TestAuditCHC1_PrivateWasmResultCapAndIsolation(t *testing.T) {
	e := initStakeEnv(t)
	h := wasmPrivateActionHandler{
		shielded: e.app.ShieldedKeeper,
		wasm:     &e.app.WasmKeeper,
	}
	contractStr := e.bech(e.userAddr())

	// 1. Oversized events (> maxMsgResultBytes) fail with ErrTxTooLarge.
	bigCtx := e.ctx().WithGasMeter(storetypes.NewGasMeter(10_000_000))
	bigCtx.EventManager().EmitEvent(sdk.NewEvent("spam",
		sdk.NewAttribute("payload", strings.Repeat("a", maxMsgResultBytes+100)),
	))
	err := h.checkPrivateWasmResultCap(bigCtx, &shieldedtypes.MsgExecuteContractPrivateResponse{}, contractStr, nil)
	require.ErrorIs(t, err, sdkerrors.ErrTxTooLarge)

	// 2. Events above FreeBytes charge GasPerByte on execCtx.GasMeter(), and OOG becomes a normal error.
	tightCtx := e.ctx().WithGasMeter(storetypes.NewGasMeter(10_000))
	tightCtx.EventManager().EmitEvent(sdk.NewEvent("med",
		sdk.NewAttribute("payload", strings.Repeat("b", resultFreeBytes+2_000)),
	))
	err = h.checkPrivateWasmResultCap(tightCtx, &shieldedtypes.MsgExecuteContractPrivateResponse{}, contractStr, nil)
	require.ErrorIs(t, err, shieldedtypes.ErrInvalidVaultAction)
	require.Contains(t, err.Error(), "out of wasm gas")

	// With enough wasm gas, the excess byte surcharge succeeds and is consumed.
	roomyCtx := e.ctx().WithGasMeter(storetypes.NewGasMeter(1_000_000))
	roomyCtx.EventManager().EmitEvent(sdk.NewEvent("med",
		sdk.NewAttribute("payload", strings.Repeat("b", resultFreeBytes+2_000)),
	))
	err = h.checkPrivateWasmResultCap(roomyCtx, &shieldedtypes.MsgExecuteContractPrivateResponse{}, contractStr, nil)
	require.NoError(t, err)
	require.GreaterOrEqual(t, roomyCtx.GasMeter().GasConsumed(), uint64(2_000*resultcap.GasPerByte))

	// 3. capResult does not fail or double-charge when anteCapped is set.
	bigData := make([]byte, resultFreeBytes+4_000)
	wrapped := capResult(func(_ sdk.Context, _ sdk.Msg) (*sdk.Result, error) {
		return &sdk.Result{Data: bigData}, nil
	})
	rm := &resultMeter{anteCapped: true}
	cappedCtx := e.ctx().WithValue(resultMeterKey{}, rm).WithGasMeter(storetypes.NewGasMeter(1))
	res, err := wrapped(cappedCtx, &shieldedtypes.MsgExecuteContractPrivate{})
	require.NoError(t, err)
	require.Equal(t, bigData, res.Data)
	require.Zero(t, cappedCtx.GasMeter().GasConsumed(), "anteCapped must not double-charge gas in runMsgs")

	// 4. Long error text is truncated to MaxErrorBytes + suffix.
	longErr := strings.Repeat("x", maxErrorLogBytes*4)
	trunc := truncateText(longErr)
	require.Less(t, len(trunc), maxErrorLogBytes+128)
	require.Contains(t, trunc, "error truncated")
}

// TestAuditCHC2_ReCheckTxSkipsWasmAndSimulateCap verifies CH-C2:
//   - CheckTx and ReCheckTx skip Wasm execution even for a reverting contract.
//   - Simulate DOES run Wasm (rejecting the revert) and respects [wasm] simulation_gas_limit.
func TestAuditCHC2_ReCheckTxSkipsWasmAndSimulateCap(t *testing.T) {
	e := initStakeEnv(t)
	e.shield(uint64(20 * ssErth))
	contractB := e.uploadAndInstantiateReflect("recheck-revert-contract")

	noopExec, err := json.Marshal(map[string]any{
		"change_owner": map[string]string{"owner": e.bech(WasmPrivateCallerAddress())},
	})
	require.NoError(t, err)
	p := e.build(spend{denom: "uerth", fee: 100_000})
	revMsg := &shieldedtypes.MsgExecuteContractPrivate{
		Bundle:       p.b,
		Contract:     e.bech(contractB),
		Msg:          noopExec,
		WasmGasLimit: 1_000_000,
		Fee:          100_000,
	}
	unproven(revMsg)

	// Simulate runs Wasm (and rejects the reverting contract) without needing proofs.
	_, _, simErr := e.app.Simulate(e.privateTx(revMsg))
	require.Error(t, simErr, "Simulate must execute Wasm and reject reverting contract")

	// Directly invoke wasmPrivateActionHandler in ExecModeCheck and ExecModeReCheck:
	// both must return nil without invoking the reverting Wasm contract!
	h := wasmPrivateActionHandler{shielded: e.app.ShieldedKeeper, wasm: &e.app.WasmKeeper}
	prep, err := h.CheckPrivateAction(e.ctx(), revMsg)
	require.NoError(t, err)
	for _, mode := range []sdk.ExecMode{sdk.ExecModeCheck, sdk.ExecModeReCheck} {
		modeCtx := e.ctx().WithExecMode(mode)
		authCtx, err := shieldedkeeper.AuthorizeMsg(modeCtx, revMsg, [][]uint64{{0, 1}})
		require.NoError(t, err)
		res, err := h.ExecutePrivateAction(authCtx, revMsg, prep)
		require.NoError(t, err, "mode %v must skip untrusted Wasm execution", mode)
		out, ok := res.(*shieldedtypes.MsgExecuteContractPrivateResponse)
		require.True(t, ok)
		require.False(t, out.Refunded)
	}

	// Simulate gas limit helper respects context override from app/ante.go.
	ctx := withPrivateWasmSimGasLimit(e.ctx(), 2_500_000)
	require.Equal(t, uint64(2_500_000), privateWasmSimGasLimitOf(ctx, DefaultSimulationGasLimit))
	require.Equal(t, DefaultSimulationGasLimit, privateWasmSimGasLimitOf(e.ctx(), 0))
}

// TestAuditCHH3_PrivateTallyRescalesAcrossBookScaleBump verifies CH-H3:
// bumping BookScale while a governance proposal is open must NOT erase
// already-cast private stake votes in StakeTally / privateTally.
func TestAuditCHH3_PrivateTallyRescalesAcrossBookScaleBump(t *testing.T) {
	e := initStakeEnv(t)
	e.fundPoolDirect(50_000 * ssErth)
	v, _ := e.createValidator(1_000 * ssErth)
	e.next(5 * time.Second)
	valoper := e.valoper(v)

	// Delegate 100 ERTH at initial scale 1 -> 100 ERTH of derth.
	delRes := e.fakeDelegate(v, uint64(100*ssErth), "chh3")
	e.next(25 * time.Hour) // bond into staking

	// Open a governance proposal (snapshots scale=1, supply=100*ssErth).
	propID := e.submitProposal()
	k := e.app.ShieldedStakingKeeper

	// Record a private YES vote for 100% of the snapshot's derth (at snapScale=1).
	snapSup, err := k.SnapshotSupply(e.ctx(), propID, valoper)
	require.NoError(t, err)
	require.Equal(t, math.NewIntFromUint64(delRes.Derth), snapSup)

	// Write the tally entry as MsgStakeVote does (in snapScale=1 units).
	require.NoError(t, k.Tallies.Set(e.ctx(), collections.Join(propID, valoper), sstypes.VoteTally{
		Yes:        math.LegacyNewDecFromInt(snapSup),
		Abstain:    math.LegacyZeroDec(),
		No:         math.LegacyZeroDec(),
		NoWithVeto: math.LegacyZeroDec(),
	}))

	// Simulate a 100x BookScale bump mid-proposal: scale 1 -> 100, DerthSupply *= 100,
	// EpochRate /= 100 (exact same backing, 100x finer book scale).
	vs, err := k.ValidatorState(e.ctx(), valoper)
	require.NoError(t, err)
	require.Equal(t, uint64(1), func() uint64 {
		if vs.Scale == 0 {
			return 1
		}
		return vs.Scale
	}())
	// Checkpoint old scale=1 before mutating so snapshotSupplyScaled sees snapScale=1.
	vs.Scale = 100
	vs.DerthSupply = vs.DerthSupply.MulRaw(100)
	vs.EpochRate = vs.EpochRate.QuoInt64(100)
	require.NoError(t, k.Validators.Set(e.ctx(), valoper, vs))
	snap, err := k.Snapshots.Get(e.ctx(), propID)
	require.NoError(t, err)
	require.NoError(t, k.SupplyCheckpoints.Set(e.ctx(), collections.Join(valoper, snap.Seq), snapSup))
	require.NoError(t, k.ScaleCheckpoints.Set(e.ctx(), collections.Join(valoper, snap.Seq), 1))
	require.NoError(t, k.CheckpointsBySeq.Set(e.ctx(), collections.Join(snap.Seq, valoper)))

	// Run StakeTally: YES must equal the module's full ~100 ERTH bonded tokens, NOT 1 ERTH!
	prop, err := e.app.GovKeeper.Proposals.Get(e.ctx(), propID)
	require.NoError(t, err)
	valObj, err := e.app.StakingKeeper.GetValidator(e.ctx(), v)
	require.NoError(t, err)
	validators := map[string]v1.ValidatorGovInfo{
		valoper: v1.NewValidatorGovInfo(
			v,
			valObj.GetBondedTokens(),
			valObj.GetDelegatorShares(),
			math.LegacyZeroDec(),
			v1.WeightedVoteOptions{},
		),
	}
	total, results, err := k.StakeTally()(e.ctx(), *e.app.GovKeeper, prop, validators)
	require.NoError(t, err)
	// Without CH-H3 fix, worth = voted*b/sNow = 100*100/10000 = 1 ERTH (99% erased!).
	// With CH-H3 fix, votedNow = voted*100 -> worth = 100 ERTH (full power preserved!).
	require.True(t, total.GTE(math.LegacyNewDec(99*ssErth)),
		"private stake voting power must survive 100x BookScale bump: got total=%s", total)
	require.Equal(t, total, results[v1.OptionYes])
}

// TestAuditCHH4_MonotonicBookScaleAndVintageScalesExport verifies CH-H4:
//   - Emptying a validator's book does NOT reset BookScale to 1 or delete VintageScales.
//   - ExportGenesis exports stored VintageScales for emptied vintages and round-trips
//     cleanly through Validate() and InitGenesis().
func TestAuditCHH4_MonotonicBookScaleAndVintageScalesExport(t *testing.T) {
	e := initStakeEnv(t)
	e.fundPoolDirect(10_000 * ssErth)
	v, _ := e.createValidator(1_000 * ssErth)
	e.next(5 * time.Second)
	valoper := e.valoper(v)
	k := e.app.ShieldedStakingKeeper

	res := e.fakeDelegate(v, uint64(100*ssErth), "chh4")
	vin := e.month()
	e.next(25 * time.Hour)

	// Set BookScale = 10 and VintageScales[valoper, vin] = 10 (simulating a prior bump).
	vs, err := k.ValidatorState(e.ctx(), valoper)
	require.NoError(t, err)
	vs.Scale = 10
	require.NoError(t, k.Validators.Set(e.ctx(), valoper, vs))
	require.NoError(t, k.VintageScales.Set(e.ctx(), collections.Join(valoper, vin), 10))

	// Undelegate 100% of derth and settle the epoch so the book empties.
	srv := sskeeper.NewMsgServerImpl(k)
	u := &sstypes.MsgUndelegate{
		Validator:  valoper,
		Amount:     res.Derth,
		Stake:      fakeStake("chh4-exit", false),
		Pc:         privacy.FieldBytes(ssDet("chh4-exit", 1)),
		Ciphertext: shieldedtest.BlindCT("payout"),
	}
	_, err = srv.Undelegate(e.fakeAuthorized(u), u)
	require.NoError(t, err)
	e.next(25 * time.Hour)

	// BookScale must remain 10 (never reset to 1) and VintageScales must remain stored!
	bs, err := k.BookScale(e.ctx(), valoper)
	require.NoError(t, err)
	require.Equal(t, uint64(10), bs, "BookScale must remain monotonic after book empties")
	vsc, err := k.VintageScales.Get(e.ctx(), collections.Join(valoper, vin))
	require.NoError(t, err)
	require.Equal(t, uint64(10), vsc, "VintageScales must be retained after book empties")

	// ExportGenesis -> Validate -> InitGenesis round-trip preserves empty-vintage scale.
	exported, err := e.app.ExportAppStateAndValidators(false, nil, nil)
	require.NoError(t, err)
	var appState map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(exported.AppState, &appState))

	var ssGen sstypes.GenesisState
	require.NoError(t, e.app.AppCodec().UnmarshalJSON(appState[sstypes.ModuleName], &ssGen))
	require.NoError(t, ssGen.Validate())

	foundZeroScale := false
	for _, entry := range ssGen.VintageSupplies {
		if entry.Validator == valoper && entry.Vintage == vin {
			foundZeroScale = true
			require.True(t, entry.Supply.IsZero())
			require.Equal(t, uint64(10), entry.Scale)
		}
	}
	require.True(t, foundZeroScale, "ExportGenesis must export stored VintageScales for emptied vintages")

	// Full InitGenesis on a fresh app succeeds and restores both BookScale and VintageScales.
	fresh := New(e.app.Logger(), dbm.NewMemDB(), nil, true, simtestutil.AppOptionsMap{flags.FlagHome: t.TempDir()},
		baseapp.SetChainID(ssChainID))
	fctx := fresh.NewUncachedContext(false, cmtproto.Header{ChainID: ssChainID, Height: e.height + 1, Time: e.now})
	_, err = fresh.ModuleManager.InitGenesis(fctx, fresh.AppCodec(), appState)
	require.NoError(t, err)
	bs2, err := fresh.ShieldedStakingKeeper.BookScale(fctx, valoper)
	require.NoError(t, err)
	require.Equal(t, uint64(10), bs2)
	vsc2, err := fresh.ShieldedStakingKeeper.VintageScales.Get(fctx, collections.Join(valoper, vin))
	require.NoError(t, err)
	require.Equal(t, uint64(10), vsc2)
}

// TestAuditCHH5_AnmlPoolBurnResidue verifies CH-H5: when all LP shares of the
// ANML/ERTH pool exit leaving uanml dust, re-seeding the pool burns the
// shielded-only uanml residue instead of sending it to x/distribution (which
// SendRestriction refuses and would otherwise permanently brick ANML/ERTH).
func TestAuditCHH5_AnmlPoolBurnResidue(t *testing.T) {
	e := initDexEnv(t)
	e.shield(uint64(20 * ssErth))
	anmlNote := e.buyAnmlNote(uint64(10 * ssErth))
	require.NotNil(t, anmlNote)

	ctx := e.ctx()
	pool, err := e.app.DexKeeper.Pool.Get(ctx, anmlPool)
	require.NoError(t, err)
	require.Equal(t, "uanml", pool.ReserveToken.Denom)

	// Verify direct FundCommunityPool(uanml) IS blocked by SendRestriction!
	dexMod := authtypes.NewModuleAddress(dextypes.ModuleName)
	err = e.app.DistrKeeper.FundCommunityPool(ctx, sdk.NewCoins(sdk.NewInt64Coin("uanml", 1)), dexMod)
	require.Error(t, err, "SendRestriction must refuse sending uanml to distribution")

	// Drain all outstanding LP shares of ANML/ERTH and leave 100 uerth + 50 uanml dust residue.
	lpDenom := dextypes.LPShareDenom(anmlPool)
	balLP := e.app.BankKeeper.GetBalance(ctx, dexMod, lpDenom)
	require.True(t, balLP.Amount.IsPositive())
	require.NoError(t, e.app.BankKeeper.BurnCoins(ctx, dextypes.ModuleName, sdk.NewCoins(balLP)))
	require.True(t, e.app.BankKeeper.GetSupply(ctx, lpDenom).Amount.IsZero())

	dustErth := math.NewInt(100)
	dustAnml := math.NewInt(50)
	require.NoError(t, e.app.BankKeeper.BurnCoins(ctx, dextypes.ModuleName, sdk.NewCoins(
		sdk.NewCoin("uerth", pool.ReserveErth.Amount.Sub(dustErth)),
		sdk.NewCoin("uanml", pool.ReserveToken.Amount.Sub(dustAnml)),
	)))
	pool.ReserveErth.Amount = dustErth
	pool.ReserveToken.Amount = dustAnml
	require.NoError(t, e.app.DexKeeper.SetPool(ctx, anmlPool, pool))

	// Re-seeding the empty ANML/ERTH pool via MsgAddLiquidityShielded (in Simulate)
	// must burn the shielded-only uanml residue cleanly instead of failing on SendRestriction.
	erthNote := e.w.unspent("uerth", uint64(2*ssErth))
	require.NotNil(t, erthNote)
	p := e.buildLegs(ssFee, leg{erthNote, uint64(ssErth)}, leg{anmlNote, anmlNote.value})
	sharesNote := e.w.fresh(lpDenom, 0)
	refE := e.w.fresh("uerth", 0)
	addMsg := &dextypes.MsgAddLiquidityShielded{
		Bundle:           p.b,
		PoolId:           anmlPool,
		ErthAmount:       uint64(ssErth),
		MinShares:        "1",
		SharePc:          privacy.FieldBytes(e.w.pc(sharesNote)),
		ShareCiphertext:  shieldedtest.BlindCT("reseed-shares"),
		RefundPc:         privacy.FieldBytes(e.w.pc(refE)),
		RefundCiphertext: shieldedtest.BlindCT("reseed-refund"),
	}
	unproven(addMsg)
	_, _, simErr := e.app.Simulate(e.privateTx(addMsg))
	require.NoError(t, simErr, "re-seeding empty ANML/ERTH pool with uanml residue must succeed (burn uanml, not FundCommunityPool)")
}

// TestAuditCHH6_CheckTxReservesActionKeys verifies CH-H6:
//   - PrivateGasCeilingFactor is tightened from 5 to 3.
//   - ReserveInCheckTx records action-level uniqueness keys in checkState for
//     non-ante PrivateMsg handlers so duplicate conflicting txs fail CheckPrivateAction.
func TestAuditCHH6_CheckTxReservesActionKeys(t *testing.T) {
	require.Equal(t, uint64(3), uint64(shieldedtypes.PrivateGasCeilingFactor))

	e := initStakeEnv(t)
	ctx := e.ctx()

	// 1. ShieldedStaking ActionHandler: StakeNullifiers (MsgRestake/MsgUndelegate/MsgCheckIn) & UsedVoteNullifiers (MsgStakeVote).
	ssHandler := sskeeper.NewActionHandler(e.app.ShieldedStakingKeeper)
	nf1 := privacy.FieldBytes(ssDet("chh6-snf", 1))
	nf2 := privacy.FieldBytes(ssDet("chh6-snf", 2))
	restake := &sstypes.MsgRestake{
		Validator: e.valoper(e.genesisValidator()),
		Stake: sstypes.StakeProof{
			Nullifiers: [][]byte{nf1, nf2},
		},
	}
	require.NoError(t, ssHandler.ReserveInCheckTx(ctx, restake, nil))
	has, err := e.app.ShieldedStakingKeeper.StakeNullifiers.Has(ctx, nf1)
	require.NoError(t, err)
	require.True(t, has, "MsgRestake stake nullifier must be reserved in checkState")

	vnf := privacy.FieldBytes(ssDet("chh6-vnf", 1))
	voteMsg := &sstypes.MsgStakeVote{
		ProposalId:     42,
		VoteNullifiers: [][]byte{vnf},
	}
	require.NoError(t, ssHandler.ReserveInCheckTx(ctx, voteMsg, nil))
	used, err := e.app.ShieldedStakingKeeper.UsedVoteNullifiers.Has(ctx, collections.Join(uint64(42), vnf))
	require.NoError(t, err)
	require.True(t, used, "MsgStakeVote vote nullifier must be reserved in checkState")

	// 2. Personhood handlers via registered PrivateAction interface.
	claimHandler, ok := e.app.ShieldedKeeper.PrivateAction(&personhoodtypes.MsgClaimAnmlDays{})
	require.True(t, ok)
	claimReserver, ok := claimHandler.(shieldedtypes.CheckTxReserver)
	require.True(t, ok)
	cnf := privacy.FieldBytes(ssDet("chh6-cnf", 1))
	claimMsg := &personhoodtypes.MsgClaimAnmlDays{
		FirstDay: 100,
		Day:      100,
		Claim:    personhoodtypes.ClaimProof{Nullifiers: [][]byte{cnf}},
	}
	require.NoError(t, claimReserver.ReserveInCheckTx(ctx, claimMsg, nil))
	used, err = e.app.PersonhoodKeeper.ClaimNullifiers.Has(ctx, collections.Join(uint64(100), cnf))
	require.NoError(t, err)
	require.True(t, used, "MsgClaimAnmlDays claim nullifier must be reserved in checkState")

	// Handle bind reservation blocks competing nullifiers.
	handleHandler, ok := e.app.ShieldedKeeper.PrivateAction(&personhoodtypes.MsgBindHandle{})
	require.True(t, ok)
	handleReserver, ok := handleHandler.(shieldedtypes.CheckTxReserver)
	require.True(t, ok)
	hnf := privacy.FieldBytes(ssDet("chh6-hnf", 1))
	require.NoError(t, handleReserver.ReserveInCheckTx(ctx, &personhoodtypes.MsgBindHandle{
		Handle:     "alice",
		Membership: personhoodtypes.Membership{Nullifier: hnf},
	}, nil))
	has, err = e.app.PersonhoodKeeper.Handles.Has(ctx, "alice")
	require.NoError(t, err)
	require.True(t, has, "MsgBindHandle handle must be reserved in checkState")

	// MoveHandle reservation sets HandleMovedOut.
	mhHandler, ok := e.app.ShieldedKeeper.PrivateAction(&personhoodtypes.MsgMoveHandle{})
	require.True(t, ok)
	mhReserver, ok := mhHandler.(shieldedtypes.CheckTxReserver)
	require.True(t, ok)
	oldH := privacy.FieldBytes(ssDet("chh6-mh", 1))
	newH := privacy.FieldBytes(ssDet("chh6-mh", 2))
	require.NoError(t, mhReserver.ReserveInCheckTx(ctx, &personhoodtypes.MsgMoveHandle{
		Handle: "alice",
		Move:   personhoodtypes.MoveProof{OldNullifier: oldH, NewNullifier: newH},
	}, nil))
	moved, err := e.app.PersonhoodKeeper.HandleMovedOut.Has(ctx, oldH)
	require.NoError(t, err)
	require.True(t, moved, "MsgMoveHandle old nullifier must be marked moved out in checkState")

	// MoveCaretaker reservation sets CaretakerMovedOut.
	mcHandler, ok := e.app.ShieldedKeeper.PrivateAction(&personhoodtypes.MsgMoveCaretaker{})
	require.True(t, ok)
	mcReserver, ok := mcHandler.(shieldedtypes.CheckTxReserver)
	require.True(t, ok)
	oldC := privacy.FieldBytes(ssDet("chh6-mc", 1))
	newC := privacy.FieldBytes(ssDet("chh6-mc", 2))
	require.NoError(t, e.app.PersonhoodKeeper.CaretakerVotes.Set(ctx, oldC, ctx.BlockTime().Unix()+3600))
	require.NoError(t, mcReserver.ReserveInCheckTx(ctx, &personhoodtypes.MsgMoveCaretaker{
		Move: personhoodtypes.MoveProof{OldNullifier: oldC, NewNullifier: newC},
	}, nil))
	moved, err = e.app.PersonhoodKeeper.CaretakerMovedOut.Has(ctx, oldC)
	require.NoError(t, err)
	require.True(t, moved, "MsgMoveCaretaker old nullifier must be marked moved out in checkState")

	// 3. Assembly ProposeRemoval reservation blocks duplicate ballot in checkState.
	prHandler, ok := e.app.ShieldedKeeper.PrivateAction(&assemblytypes.MsgProposeRemoval{})
	require.True(t, ok)
	prReserver, ok := prHandler.(shieldedtypes.CheckTxReserver)
	require.True(t, ok)
	require.NoError(t, prReserver.ReserveInCheckTx(ctx, &assemblytypes.MsgProposeRemoval{OptionId: 7}, nil))
	has, err = e.app.AssemblyKeeper.RemovalBallots.Has(ctx, 7)
	require.NoError(t, err)
	require.True(t, has, "MsgProposeRemoval option ballot must be reserved in checkState")

	// 4. RegisterAction implements CheckTxReserver.
	regHandler, ok := e.app.ShieldedKeeper.PrivateAction(&personhoodtypes.MsgRegister{})
	require.True(t, ok)
	_, ok = regHandler.(shieldedtypes.CheckTxReserver)
	require.True(t, ok, "MsgRegister handler must implement CheckTxReserver")
}

// TestAuditCHM2_VaultRespectsSendEnabled verifies CH-M2: DepositToVault,
// TransferVault, and SwapVault reject denoms whose sends are disabled in x/bank.
func TestAuditCHM2_VaultRespectsSendEnabled(t *testing.T) {
	e := initStakeEnv(t)
	contractA := e.uploadAndInstantiateReflect("m2-a")
	contractB := e.uploadAndInstantiateReflect("m2-b")
	ctx := e.ctx()

	// Disable sends for uerth.
	e.app.BankKeeper.SetSendEnabled(ctx, "uerth", false)

	messenger := earthCustomMessenger{
		inner:    &stubMessenger{},
		shielded: e.app.ShieldedKeeper,
		bank:     e.app.BankKeeper,
		earth:    e.app.EarthKeeper,
		dex:      e.app.DexKeeper,
		wasm:     &e.app.WasmKeeper,
	}

	for name, msg := range map[string]earthCustomMsg{
		"deposit_to_vault": {DepositToVault: &depositToVaultMsg{Denom: "uerth", Amount: "100"}},
		"transfer_vault":   {TransferVault: &transferVaultMsg{ToContract: e.bech(contractB), Denom: "uerth", Amount: "100"}},
		"swap_vault":       {SwapVault: &swapVaultMsg{DenomIn: "uerth", AmountIn: "100", DenomOut: "uanml", MinAmountOut: "1"}},
	} {
		raw, err := json.Marshal(msg)
		require.NoError(t, err)
		_, _, _, err = messenger.DispatchMsg(ctx, contractA, "", wasmvmtypes.CosmosMsg{Custom: raw})
		require.ErrorIs(t, err, banktypes.ErrSendDisabled, name)
	}
}

// TestAuditCHL1_L2_L3 verifies CH-L1 (UpdateParams VK validation), CH-L2
// (refund note gas + derth/ remainder rejection before proving), and CH-L3
// (Query/VaultBalances and ValidateOperatorWithdrawAddrs Bech32 canonicalization).
func TestAuditCHL1_L2_L3(t *testing.T) {
	e := initStakeEnv(t)
	ctx := e.ctx()

	// CH-L1: MsgUpdateParams rejects malformed verification keys.
	ms := shieldedkeeper.NewMsgServerImpl(e.app.ShieldedKeeper)
	authStr, err := e.app.ShieldedKeeper.AddressCodec().BytesToString(e.app.ShieldedKeeper.GetAuthority())
	require.NoError(t, err)
	badParams := shieldedtypes.DefaultParams()
	badParams.VerifyingKeys = map[string][]byte{
		shieldedtypes.CircuitAction: []byte("definitely-not-a-valid-barretenberg-vk"),
	}
	_, err = ms.UpdateParams(ctx, &shieldedtypes.MsgUpdateParams{
		Authority: authStr,
		Params:    badParams,
	})
	require.Error(t, err, "MsgUpdateParams must reject malformed verification key bytes")

	// CH-L2: PrivateActionGas charges refund note gas, and CheckPrivateAction rejects derth/ remainders.
	contractA := e.uploadAndInstantiateReflect("l2-contract")
	h := wasmPrivateActionHandler{shielded: e.app.ShieldedKeeper, wasm: &e.app.WasmKeeper}
	noRem := &shieldedtypes.MsgExecuteContractPrivate{
		Bundle:       shieldedtypes.Bundle{Balances: []shieldedtypes.ValueBalance{{Denom: "uerth", Amount: 1000}}},
		Contract:     e.bech(contractA),
		Msg:          []byte(`{}`),
		WasmGasLimit: 500_000,
		Fee:          1000,
	}
	withRem := &shieldedtypes.MsgExecuteContractPrivate{
		Bundle: shieldedtypes.Bundle{Balances: []shieldedtypes.ValueBalance{
			{Denom: "uanml", Amount: 100},
			{Denom: "uerth", Amount: 1000},
		}},
		Contract:     e.bech(contractA),
		Msg:          []byte(`{}`),
		WasmGasLimit: 500_000,
		Fee:          1000,
	}
	g0, err := h.PrivateActionGas(ctx, noRem)
	require.NoError(t, err)
	g1, err := h.PrivateActionGas(ctx, withRem)
	require.NoError(t, err)
	_, noteGas, err := e.app.ShieldedKeeper.PrivateGasPrices(ctx)
	require.NoError(t, err)
	require.Equal(t, g0+noteGas, g1, "PrivateActionGas must charge noteGas per refund note")

	derthRem := &shieldedtypes.MsgExecuteContractPrivate{
		Bundle: shieldedtypes.Bundle{Balances: []shieldedtypes.ValueBalance{
			{Denom: sstypes.DerthDenom(e.valoper(e.genesisValidator())), Amount: 100},
			{Denom: "uerth", Amount: 1000},
		}},
		Contract:     e.bech(contractA),
		Msg:          []byte(`{}`),
		WasmGasLimit: 500_000,
		Fee:          1000,
	}
	_, err = h.CheckPrivateAction(ctx, derthRem)
	require.ErrorIs(t, err, shieldedtypes.ErrSendRestricted, "derth/ remainder must be rejected before proving")

	// CH-L3 (query.go): Uppercase Bech32 in Query/VaultBalances returns canonical balance.
	canon := e.bech(contractA)
	require.NoError(t, e.app.ShieldedKeeper.CreditVault(ctx, canon, sdk.NewInt64Coin("uanml", 555)))
	qs := shieldedkeeper.NewQueryServerImpl(e.app.ShieldedKeeper)
	qResp, err := qs.VaultBalances(ctx, &shieldedtypes.QueryVaultBalancesRequest{Contract: strings.ToUpper(canon)})
	require.NoError(t, err)
	require.Len(t, qResp.Balances, 1)
	require.Equal(t, canon, qResp.Balances[0].Contract)
	require.Equal(t, math.NewInt(555), qResp.Balances[0].Amount)

	// CH-L3 (genesis_withdraw.go): Uppercase Bech32 operator withdraw address in genesis is caught.
	valoper := e.valoper(e.genesisValidator())
	opAddr := sdk.AccAddress(e.genesisValidator()).String()
	foreignAddr := e.bech(e.userAddr())
	distrGen := distrtypes.DefaultGenesisState()
	distrGen.DelegatorWithdrawInfos = []distrtypes.DelegatorWithdrawInfo{{
		DelegatorAddress: strings.ToUpper(opAddr),
		WithdrawAddress:  strings.ToUpper(foreignAddr),
	}}
	stakingGen := stakingtypes.DefaultGenesisState()
	stakingGen.Validators = []stakingtypes.Validator{{OperatorAddress: valoper}}
	appState := map[string]json.RawMessage{
		distrtypes.ModuleName:   e.app.AppCodec().MustMarshalJSON(distrGen),
		stakingtypes.ModuleName: e.app.AppCodec().MustMarshalJSON(stakingGen),
	}
	err = ValidateOperatorWithdrawAddrs(e.app.AppCodec(), e.app.TxConfig().TxDecoder(), appState)
	require.Error(t, err, "ValidateOperatorWithdrawAddrs must catch uppercase Bech32 foreign withdraw address")
}
