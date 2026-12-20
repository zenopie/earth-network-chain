package app

import (
	"encoding/json"
	"testing"

	"cosmossdk.io/log"
	storetypes "cosmossdk.io/store/types"
	wasmvmtypes "github.com/CosmWasm/wasmvm/v3/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/earth-network/earth/zk/privacy"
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
	s1 := privacy.AppSignal("earth-2", contractA, []byte("payload"))
	s2 := privacy.AppSignal("earth-testnet", contractA, []byte("payload"))
	s3 := privacy.AppSignal("earth-2", contractB, []byte("payload"))
	require.NotEqual(t, s1, s2, "signal must bind chain_id")
	require.NotEqual(t, s1, s3, "signal must bind calling contract address")
}

func TestAppMembershipQuerierMetersGasAndRejectsBadAnchor(t *testing.T) {
	appOptions := make(simtestutil.AppOptionsMap, 0)
	appOptions[flags.FlagHome] = t.TempDir()

	a := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true, appOptions, baseapp.SetChainID("earth-membership-test"))
	ctx := a.NewUncachedContext(true, cmtproto.Header{ChainID: "earth-membership-test"}).
		WithGasMeter(storetypes.NewGasMeter(10_000_000))

	q := appMembershipQuerier{
		personhood: a.PersonhoodKeeper,
		shielded:   a.ShieldedKeeper,
	}

	req := earthCustomQuery{
		VerifyMembership: &verifyAppMembershipRequest{
			AppScope:       []byte("round:1:ticket:1"),
			Signal:         []byte("test-signal"),
			Root:           make([]byte, 32),
			Nullifier:      make([]byte, 32),
			Proof:          []byte{1, 2, 3, 4},
			MaxPredecessor: 100,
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
