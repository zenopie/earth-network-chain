package app

import (
	"cosmossdk.io/core/appmodule"
	storetypes "cosmossdk.io/store/types"
	"github.com/CosmWasm/wasmd/x/wasm"
	wasmkeeper "github.com/CosmWasm/wasmd/x/wasm/keeper"
	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"
	"github.com/cosmos/cosmos-sdk/codec"
	"github.com/cosmos/cosmos-sdk/runtime"
	servertypes "github.com/cosmos/cosmos-sdk/server/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	icamodule "github.com/cosmos/ibc-go/v10/modules/apps/27-interchain-accounts"
	icacontroller "github.com/cosmos/ibc-go/v10/modules/apps/27-interchain-accounts/controller"
	icacontrollerkeeper "github.com/cosmos/ibc-go/v10/modules/apps/27-interchain-accounts/controller/keeper"
	icacontrollertypes "github.com/cosmos/ibc-go/v10/modules/apps/27-interchain-accounts/controller/types"
	icahost "github.com/cosmos/ibc-go/v10/modules/apps/27-interchain-accounts/host"
	icahostkeeper "github.com/cosmos/ibc-go/v10/modules/apps/27-interchain-accounts/host/keeper"
	icahosttypes "github.com/cosmos/ibc-go/v10/modules/apps/27-interchain-accounts/host/types"
	icatypes "github.com/cosmos/ibc-go/v10/modules/apps/27-interchain-accounts/types"
	ibccallbacks "github.com/cosmos/ibc-go/v10/modules/apps/callbacks"
	ibctransfer "github.com/cosmos/ibc-go/v10/modules/apps/transfer"
	ibctransferkeeper "github.com/cosmos/ibc-go/v10/modules/apps/transfer/keeper"
	ibctransfertypes "github.com/cosmos/ibc-go/v10/modules/apps/transfer/types"
	ibctransferv2 "github.com/cosmos/ibc-go/v10/modules/apps/transfer/v2"
	ibc "github.com/cosmos/ibc-go/v10/modules/core"
	ibcclienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types" // nolint:staticcheck // Deprecated: params key table is needed for params migration
	ibcconnectiontypes "github.com/cosmos/ibc-go/v10/modules/core/03-connection/types"
	porttypes "github.com/cosmos/ibc-go/v10/modules/core/05-port/types"
	ibcapi "github.com/cosmos/ibc-go/v10/modules/core/api"
	ibcexported "github.com/cosmos/ibc-go/v10/modules/core/exported"
	ibckeeper "github.com/cosmos/ibc-go/v10/modules/core/keeper"
	solomachine "github.com/cosmos/ibc-go/v10/modules/light-clients/06-solomachine"
	ibctm "github.com/cosmos/ibc-go/v10/modules/light-clients/07-tendermint"
	"github.com/cosmos/ibc-apps/middleware/packet-forward-middleware/v10/packetforward"
	packetforwardkeeper "github.com/cosmos/ibc-apps/middleware/packet-forward-middleware/v10/packetforward/keeper"
	packetforwardtypes "github.com/cosmos/ibc-apps/middleware/packet-forward-middleware/v10/packetforward/types"

	shieldedmoduletypes "github.com/earth-network/earth/x/shielded/types"
)

// registerIBCModules register IBC keepers and non dependency inject modules.
func (app *App) registerIBCModules(appOpts servertypes.AppOptions) error {
	// set up non depinject support modules store keys
	if err := app.RegisterStores(
		storetypes.NewKVStoreKey(ibcexported.StoreKey),
		storetypes.NewKVStoreKey(ibctransfertypes.StoreKey),
		storetypes.NewKVStoreKey(packetforwardtypes.StoreKey),
		storetypes.NewKVStoreKey(icahosttypes.StoreKey),
		storetypes.NewKVStoreKey(icacontrollertypes.StoreKey),
	); err != nil {
		return err
	}

	// register the key tables for legacy param subspaces
	keyTable := ibcclienttypes.ParamKeyTable()
	keyTable.RegisterParamSet(&ibcconnectiontypes.Params{})
	app.ParamsKeeper.Subspace(ibcexported.ModuleName).WithKeyTable(keyTable)
	app.ParamsKeeper.Subspace(ibctransfertypes.ModuleName).WithKeyTable(ibctransfertypes.ParamKeyTable())
	app.ParamsKeeper.Subspace(icacontrollertypes.SubModuleName).WithKeyTable(icacontrollertypes.ParamKeyTable())
	app.ParamsKeeper.Subspace(icahosttypes.SubModuleName).WithKeyTable(icahosttypes.ParamKeyTable())

	govModuleAddr, _ := app.AuthKeeper.AddressCodec().BytesToString(authtypes.NewModuleAddress(govtypes.ModuleName))

	// Create IBC keeper
	app.IBCKeeper = ibckeeper.NewKeeper(
		app.appCodec,
		runtime.NewKVStoreService(app.GetKey(ibcexported.StoreKey)),
		app.GetSubspace(ibcexported.ModuleName),
		app.UpgradeKeeper,
		govModuleAddr,
	)

	// Create Packet Forward Middleware (PFM) keeper (TransferKeeper wired below).
	app.PacketForwardKeeper = packetforwardkeeper.NewKeeper(
		app.appCodec,
		runtime.NewKVStoreService(app.GetKey(packetforwardtypes.StoreKey)),
		nil,
		app.IBCKeeper.ChannelKeeper,
		app.BankKeeper,
		app.IBCKeeper.ChannelKeeper,
		govModuleAddr,
	)

	// Create IBC transfer keeper
	app.TransferKeeper = ibctransferkeeper.NewKeeper(
		app.appCodec,
		runtime.NewKVStoreService(app.GetKey(ibctransfertypes.StoreKey)),
		app.GetSubspace(ibctransfertypes.ModuleName),
		app.IBCKeeper.ChannelKeeper,
		app.IBCKeeper.ChannelKeeper,
		app.MsgServiceRouter(),
		app.AuthKeeper,
		app.BankKeeper,
		govModuleAddr,
	)

	// Create interchain account keepers
	app.ICAHostKeeper = icahostkeeper.NewKeeper(
		app.appCodec,
		runtime.NewKVStoreService(app.GetKey(icahosttypes.StoreKey)),
		app.GetSubspace(icahosttypes.SubModuleName),
		app.IBCKeeper.ChannelKeeper, // ICS4Wrapper
		app.IBCKeeper.ChannelKeeper,
		app.AuthKeeper,
		app.rewardsRouter, // refuses an operator's reward claim: app/operator_router.go
		app.GRPCQueryRouter(),
		govModuleAddr,
	)

	app.ICAControllerKeeper = icacontrollerkeeper.NewKeeper(
		app.appCodec,
		runtime.NewKVStoreService(app.GetKey(icacontrollertypes.StoreKey)),
		app.GetSubspace(icacontrollertypes.SubModuleName),
		app.IBCKeeper.ChannelKeeper,
		app.IBCKeeper.ChannelKeeper,
		app.MsgServiceRouter(),
		govModuleAddr,
	)

	// x/wasm's keeper goes here, after the keepers it depends on and before the
	// routers that depend on it. See app/wasm.go.
	if err := app.registerWasmKeeper(appOpts); err != nil {
		return err
	}

	// The wasm IBC handler is both an IBC app in its own right — contracts own
	// ports and speak their own protocols over them — and the callbacks target
	// below.
	wasmStackIBCHandler := wasm.NewIBCHandler(app.WasmKeeper, app.IBCKeeper.ChannelKeeper, app.TransferKeeper, app.IBCKeeper.ChannelKeeper)

	// create IBC module from bottom to top of stack
	var (
		transferStack      porttypes.IBCModule = ibctransfer.NewIBCModule(app.TransferKeeper)
		transferStackV2    ibcapi.IBCModule    = ibctransferv2.NewIBCModule(app.TransferKeeper)
		icaControllerStack porttypes.IBCModule = icacontroller.NewIBCMiddleware(app.ICAControllerKeeper)
		icaHostStack       porttypes.IBCModule = icahost.NewIBCModule(app.ICAHostKeeper)
	)

	// Wrap transfer and the ICA controller in the callbacks middleware, which
	// lets a packet name a contract to invoke on acknowledgement or timeout.
	// This is what makes a cross-chain action a single user step: send tokens to
	// earth and have a contract act on them on arrival, rather than transfer,
	// wait, then send a second transaction from a second chain.
	//
	// The middleware is itself an ICS4Wrapper, so each keeper has to be told to
	// send through it. Skip the WithICS4Wrapper calls and outbound packets
	// bypass the middleware entirely: callbacks on acks and timeouts silently
	// never fire, with nothing in the logs to say why.
	//
	// The callback contract sees the middleware through cappedCallbacks, which
	// bounds what one callback may emit (app/result_cap.go).
	// Build transferStack from bottom to top:
	//   ibctransfer -> shieldedIBCMiddleware -> ibccallbacks -> PFM
	//
	// shieldedIBCMiddleware sits directly above ibctransfer (below callbacks and
	// PFM) so no untrusted callback contract ever sees ShieldedIBCDepositContext,
	// while multi-hop PFM routes terminating on Earth can land directly into
	// {"earth_shield": ...} notes.
	callbackContracts := cappedCallbacks{wasmStackIBCHandler}
	transferStack = newShieldedIBCMiddleware(transferStack, app.ShieldedKeeper, app.AuthKeeper.AddressCodec())
	transferStack = ibccallbacks.NewIBCMiddleware(transferStack, app.PacketForwardKeeper, callbackContracts, wasm.DefaultMaxIBCCallbackGas)
	app.TransferKeeper.WithICS4Wrapper(transferStack.(porttypes.ICS4Wrapper))
	// Wire PFM to &app.TransferKeeper AFTER WithICS4Wrapper so forwarded
	// packets flow through ibccallbacks' ICS4Wrapper rather than a stale
	// pre-wrap value copy of app.TransferKeeper.
	app.PacketForwardKeeper.SetTransferKeeper(&app.TransferKeeper)
	transferStack = packetforward.NewIBCMiddleware(
		transferStack,
		app.PacketForwardKeeper,
		0,
		packetforwardkeeper.DefaultForwardTransferPacketTimeoutTimestamp,
	)

	transferStackV2 = newShieldedIBCMiddlewareV2(transferStackV2, app.ShieldedKeeper, app.AuthKeeper.AddressCodec())

	app.ShieldedKeeper.RegisterPrivateAction(
		shieldedmoduletypes.TypeMsgSendIBC,
		ibcPrivateActionHandler{
			shielded:   app.ShieldedKeeper,
			transfer:   &app.TransferKeeper,
			channel:    app.IBCKeeper.ChannelKeeper,
			connection: app.IBCKeeper.ConnectionKeeper,
			client:     app.IBCKeeper.ClientKeeper,
		},
	)

	icaControllerStack = ibccallbacks.NewIBCMiddleware(icaControllerStack, app.IBCKeeper.ChannelKeeper, callbackContracts, wasm.DefaultMaxIBCCallbackGas)
	app.ICAControllerKeeper.WithICS4Wrapper(icaControllerStack.(porttypes.ICS4Wrapper))

	// create IBC v1 router, add transfer route, then set it on the keeper.
	// Every route is bounded (app/result_cap_ibc.go): what one packet's
	// handling may emit is capped, so relay msgs need no byte cap of their
	// own. Only the router gets the bounded wrappers; the ICS4Wrapper wiring
	// above keeps the stacks themselves.
	ibcRouter := porttypes.NewRouter().
		AddRoute(ibctransfertypes.ModuleName, boundedIBCModule{IBCModule: transferStack}).
		AddRoute(wasmtypes.ModuleName, boundedIBCModule{IBCModule: wasmStackIBCHandler, contractPort: true}).
		AddRoute(icacontrollertypes.SubModuleName, boundedIBCModule{IBCModule: icaControllerStack}).
		AddRoute(icahosttypes.SubModuleName, boundedIBCModule{IBCModule: icaHostStack})

	// create IBC v2 router, add transfer route, then set it on the keeper
	// AddPrefixRoute: every IBC v2 port a contract owns starts with the same
	// prefix, so one route covers all of them.
	ibcv2Router := ibcapi.NewRouter().
		AddRoute(ibctransfertypes.PortID, boundedIBCModuleV2{IBCModule: transferStackV2}).
		AddPrefixRoute(wasmkeeper.PortIDPrefixV2, boundedIBCModuleV2{IBCModule: wasmkeeper.NewIBC2Handler(app.WasmKeeper), contractPort: true})

	// this line is used by starport scaffolding # ibc/app/module

	app.IBCKeeper.SetRouter(ibcRouter)
	app.IBCKeeper.SetRouterV2(ibcv2Router)

	clientKeeper := app.IBCKeeper.ClientKeeper
	storeProvider := clientKeeper.GetStoreProvider()

	tmLightClientModule := ibctm.NewLightClientModule(app.appCodec, storeProvider)
	clientKeeper.AddRoute(ibctm.ModuleName, &tmLightClientModule)

	soloLightClientModule := solomachine.NewLightClientModule(app.appCodec, storeProvider)
	clientKeeper.AddRoute(solomachine.ModuleName, &soloLightClientModule)

	// register IBC modules
	if err := app.RegisterModules(
		ibc.NewAppModule(app.IBCKeeper),
		ibctransfer.NewAppModule(app.TransferKeeper),
		packetforward.NewAppModule(app.PacketForwardKeeper, nil),
		icamodule.NewAppModule(&app.ICAControllerKeeper, &app.ICAHostKeeper),
		ibctm.NewAppModule(tmLightClientModule),
		solomachine.NewAppModule(soloLightClientModule),
	); err != nil {
		return err
	}

	// x/wasm registers after the routers are set: RegisterModules wires its
	// genesis, msg and query services, and by then everything it hands those
	// services is in place.
	return app.registerWasmModule()
}

// RegisterIBC Since the IBC modules don't support dependency injection,
// we need to manually register the modules on the client side.
// This needs to be removed after IBC supports App Wiring.
func RegisterIBC(cdc codec.Codec) map[string]appmodule.AppModule {
	modules := map[string]appmodule.AppModule{
		ibcexported.ModuleName:        ibc.NewAppModule(&ibckeeper.Keeper{}),
		ibctransfertypes.ModuleName:   ibctransfer.NewAppModule(ibctransferkeeper.Keeper{}),
		packetforwardtypes.ModuleName: packetforward.NewAppModule(&packetforwardkeeper.Keeper{}, nil),
		icatypes.ModuleName:           icamodule.NewAppModule(&icacontrollerkeeper.Keeper{}, &icahostkeeper.Keeper{}),
		ibctm.ModuleName:              ibctm.NewAppModule(ibctm.NewLightClientModule(cdc, ibcclienttypes.StoreProvider{})),
		solomachine.ModuleName:        solomachine.NewAppModule(solomachine.NewLightClientModule(cdc, ibcclienttypes.StoreProvider{})),
	}

	for _, m := range modules {
		if mr, ok := m.(module.AppModuleBasic); ok {
			mr.RegisterInterfaces(cdc.InterfaceRegistry())
		}
	}

	return modules
}
