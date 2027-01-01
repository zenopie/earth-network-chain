package shielded

import (
	"cosmossdk.io/core/address"
	"cosmossdk.io/core/appmodule"
	"cosmossdk.io/core/store"
	"cosmossdk.io/depinject"
	"cosmossdk.io/depinject/appconfig"
	"github.com/cosmos/cosmos-sdk/codec"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	"github.com/earth-network/earth/x/shielded/keeper"
	"github.com/earth-network/earth/x/shielded/types"
)

var _ depinject.OnePerModuleType = AppModule{}

// IsOnePerModuleType implements the depinject.OnePerModuleType interface.
func (AppModule) IsOnePerModuleType() {}

func init() {
	appconfig.Register(
		&types.Module{},
		// ProvideSendGetSigners, ProvideExecuteContractPrivateGetSigners, and
		// ProvideSendIBCGetSigners take no inputs: the interface registry
		// consumes them before any keeper exists.
		appconfig.Provide(
			ProvideModule,
			types.ProvideSendGetSigners,
			types.ProvideExecuteContractPrivateGetSigners,
			types.ProvideSendIBCGetSigners,
		),
	)
}

type ModuleInputs struct {
	depinject.In

	Config       *types.Module
	StoreService store.KVStoreService
	Cdc          codec.Codec
	AddressCodec address.Codec

	AuthKeeper types.AuthKeeper
	BankKeeper types.BankKeeper
}

type ModuleOutputs struct {
	depinject.Out

	ShieldedKeeper keeper.Keeper
	Module         appmodule.AppModule
}

func ProvideModule(in ModuleInputs) ModuleOutputs {
	// default to governance authority if not provided
	authority := authtypes.NewModuleAddress(types.GovModuleName)
	if in.Config.Authority != "" {
		authority = authtypes.NewModuleAddressOrBech32Address(in.Config.Authority)
	}
	k := keeper.NewKeeper(
		in.StoreService,
		in.Cdc,
		in.AddressCodec,
		authority,
		in.AuthKeeper,
		in.BankKeeper,
		in.Config.ShieldedOnlyDenoms,
		in.Config.ShieldedOnlyRecipients,
	)
	m := NewAppModule(in.Cdc, k)
	return ModuleOutputs{ShieldedKeeper: k, Module: m}
}
