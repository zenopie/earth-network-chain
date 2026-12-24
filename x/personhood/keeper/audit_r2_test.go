package keeper

import (
	"testing"
	"time"

	storetypes "cosmossdk.io/store/types"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	"github.com/cosmos/cosmos-sdk/runtime"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	moduletestutil "github.com/cosmos/cosmos-sdk/types/module/testutil"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"

	"github.com/earth-network/earth/x/personhood/types"
	"github.com/earth-network/earth/zk/privacy"
)

// TestAuditR2L2B_RegisterReserveInCheckTxTracksRateLimits verifies R2-L2-B:
// registerAction.ReserveInCheckTx increments DscRate / CountryRate / NetworkRate
// in checkState so a burst of > DscDailyCap registrations or switches from one
// DSC fails immediately in CheckTx instead of flooding FinalizeBlock zero-fee.
func TestAuditR2L2B_RegisterReserveInCheckTxTracksRateLimits(t *testing.T) {
	encCfg := moduletestutil.MakeTestEncodingConfig()
	ac := addresscodec.NewBech32Codec(sdk.GetConfig().GetBech32AccountAddrPrefix())
	phStore := storetypes.NewKVStoreKey(types.StoreKey)
	ctx := testutil.DefaultContextWithKeys(map[string]*storetypes.KVStoreKey{
		types.StoreKey: phStore,
	}, nil, nil).WithBlockTime(time.Unix(1_800_000_000, 0))
	k := NewKeeper(runtime.NewKVStoreService(phStore), encCfg.Codec, ac, authtypes.NewModuleAddress(types.GovModuleName),
		nil, stubDex{}, nil, stubAllocation{}, &burnLog{}, stubShielded{})
	params := types.DefaultParams()
	params.DscDailyRegistrationFloor = 3
	params.CountryDailyRegistrationFloor = 10
	params.NetworkDailyRegistrationFloor = 20
	require.NoError(t, k.Params.Set(ctx, params))

	dscKey := privacy.FieldBytes(privacy.U64(999))
	act := registerAction{k: k}

	// Reserve 3 distinct registrations under the same DSC -> hits DscDailyCap (3).
	for i := uint64(1); i <= 3; i++ {
		require.NoError(t, k.checkRegistrationRate(ctx, dscKey, "US"))
		msg := &types.MsgRegister{Idc: privacy.FieldBytes(privacy.U64(100 + i))}
		prep := preparedRegistration{
			nullifier: privacy.FieldBytes(privacy.U64(200 + i)),
			binding:   privacy.FieldBytes(privacy.U64(300 + i)),
			proofDate: ctx.BlockTime().Unix(),
			dsc:       dscFacts{key: dscKey, country: "US"},
			switched:  false,
		}
		require.NoError(t, act.ReserveInCheckTx(ctx, msg, prep))
	}

	// 4th registration under the same DSC MUST fail checkRegistrationRate in checkState.
	err := k.checkRegistrationRate(ctx, dscKey, "US")
	require.ErrorIs(t, err, types.ErrRegistrationRateLimited)

	// Same for switches: a burst of switched registrations hits DscDailyCap too.
	dscKey2 := privacy.FieldBytes(privacy.U64(1000))
	for i := uint64(1); i <= 3; i++ {
		require.NoError(t, k.checkSwitchRate(ctx, dscKey2))
		msg := &types.MsgRegister{Idc: privacy.FieldBytes(privacy.U64(400 + i))}
		prep := preparedRegistration{
			nullifier: privacy.FieldBytes(privacy.U64(500 + i)),
			binding:   privacy.FieldBytes(privacy.U64(600 + i)),
			proofDate: ctx.BlockTime().Unix(),
			dsc:       dscFacts{key: dscKey2, country: "US"},
			switched:  true,
		}
		require.NoError(t, act.ReserveInCheckTx(ctx, msg, prep))
	}
	err = k.checkSwitchRate(ctx, dscKey2)
	require.ErrorIs(t, err, types.ErrRegistrationRateLimited)
}
