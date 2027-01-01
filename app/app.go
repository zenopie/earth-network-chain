package app

import (
	"context"
	"fmt"
	"io"

	clienthelpers "cosmossdk.io/client/v2/helpers"
	"cosmossdk.io/core/appmodule"
	"cosmossdk.io/depinject"
	"cosmossdk.io/log"
	storetypes "cosmossdk.io/store/types"
	circuitkeeper "cosmossdk.io/x/circuit/keeper"
	feegrantkeeper "cosmossdk.io/x/feegrant/keeper"
	upgradekeeper "cosmossdk.io/x/upgrade/keeper"

	wasmkeeper "github.com/CosmWasm/wasmd/x/wasm/keeper"
	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"
	abci "github.com/cometbft/cometbft/abci/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	"github.com/cosmos/cosmos-sdk/server"
	"github.com/cosmos/cosmos-sdk/server/api"
	"github.com/cosmos/cosmos-sdk/server/config"
	servertypes "github.com/cosmos/cosmos-sdk/server/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/mempool"
	"github.com/cosmos/cosmos-sdk/types/module"
	"github.com/cosmos/cosmos-sdk/x/auth"
	authkeeper "github.com/cosmos/cosmos-sdk/x/auth/keeper"
	authsims "github.com/cosmos/cosmos-sdk/x/auth/simulation"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	authzkeeper "github.com/cosmos/cosmos-sdk/x/authz/keeper"
	bankkeeper "github.com/cosmos/cosmos-sdk/x/bank/keeper"
	consensuskeeper "github.com/cosmos/cosmos-sdk/x/consensus/keeper"
	distrkeeper "github.com/cosmos/cosmos-sdk/x/distribution/keeper"
	"github.com/cosmos/cosmos-sdk/x/genutil"
	genutiltypes "github.com/cosmos/cosmos-sdk/x/genutil/types"
	govkeeper "github.com/cosmos/cosmos-sdk/x/gov/keeper"
	mintkeeper "github.com/cosmos/cosmos-sdk/x/mint/keeper"
	paramskeeper "github.com/cosmos/cosmos-sdk/x/params/keeper"
	paramstypes "github.com/cosmos/cosmos-sdk/x/params/types"
	slashingkeeper "github.com/cosmos/cosmos-sdk/x/slashing/keeper"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	icacontrollerkeeper "github.com/cosmos/ibc-go/v10/modules/apps/27-interchain-accounts/controller/keeper"
	icahostkeeper "github.com/cosmos/ibc-go/v10/modules/apps/27-interchain-accounts/host/keeper"
	ibctransferkeeper "github.com/cosmos/ibc-go/v10/modules/apps/transfer/keeper"
	ibckeeper "github.com/cosmos/ibc-go/v10/modules/core/keeper"
	packetforwardkeeper "github.com/cosmos/ibc-apps/middleware/packet-forward-middleware/v10/packetforward/keeper"

	"github.com/earth-network/earth/openapi"
	allocationmodulekeeper "github.com/earth-network/earth/x/allocation/keeper"
	allocationmoduletypes "github.com/earth-network/earth/x/allocation/types"
	assemblymodulekeeper "github.com/earth-network/earth/x/assembly/keeper"
	dexmodulekeeper "github.com/earth-network/earth/x/dex/keeper"
	dexmoduletypes "github.com/earth-network/earth/x/dex/types"
	earthmodulekeeper "github.com/earth-network/earth/x/earth/keeper"
	personhoodmodulekeeper "github.com/earth-network/earth/x/personhood/keeper"
	pkimodulekeeper "github.com/earth-network/earth/x/pki/keeper"
	shieldedmodulekeeper "github.com/earth-network/earth/x/shielded/keeper"
	shieldedstakingmodulekeeper "github.com/earth-network/earth/x/shieldedstaking/keeper"
	"github.com/spf13/cast"
)

const (
	// Name is the name of the application.
	Name = "earth"
	// AccountAddressPrefix is the prefix for accounts addresses.
	AccountAddressPrefix = "earth"
	// ChainCoinType is the coin type of the chain.
	ChainCoinType = 118
)

// DefaultNodeHome default home directories for the application daemon
var DefaultNodeHome string

var (
	_ runtime.AppI            = (*App)(nil)
	_ servertypes.Application = (*App)(nil)
)

// App extends an ABCI application, but with most of its parameters exported.
// They are exported for convenience in creating helper functions, as object
// capabilities aren't needed for testing.
type App struct {
	*runtime.App
	legacyAmino       *codec.LegacyAmino
	appCodec          codec.Codec
	txConfig          client.TxConfig
	interfaceRegistry codectypes.InterfaceRegistry

	// keepers
	// only keepers required by the app are exposed
	// the list of all modules is available in the app_config
	AuthKeeper            authkeeper.AccountKeeper
	BankKeeper            bankkeeper.Keeper
	StakingKeeper         *stakingkeeper.Keeper
	SlashingKeeper        slashingkeeper.Keeper
	MintKeeper            mintkeeper.Keeper
	DistrKeeper           distrkeeper.Keeper
	GovKeeper             *govkeeper.Keeper
	UpgradeKeeper         *upgradekeeper.Keeper
	AuthzKeeper           authzkeeper.Keeper
	ConsensusParamsKeeper consensuskeeper.Keeper
	CircuitBreakerKeeper  circuitkeeper.Keeper
	ParamsKeeper          paramskeeper.Keeper
	FeeGrantKeeper        feegrantkeeper.Keeper

	// ibc keepers
	IBCKeeper           *ibckeeper.Keeper
	ICAControllerKeeper icacontrollerkeeper.Keeper
	ICAHostKeeper       icahostkeeper.Keeper
	TransferKeeper      ibctransferkeeper.Keeper
	PacketForwardKeeper *packetforwardkeeper.Keeper

	// CosmWasm. WasmNodeConfig is node-local (app.toml), not consensus, but the
	// ante handler needs the simulation gas limit out of it, so it is kept
	// alongside the keeper rather than re-read. See app/wasm.go.
	WasmKeeper     wasmkeeper.Keeper
	WasmNodeConfig wasmtypes.NodeConfig

	// simulation manager
	sm               *module.SimulationManager
	EarthKeeper      earthmodulekeeper.Keeper
	DexKeeper        dexmodulekeeper.Keeper
	AllocationKeeper allocationmodulekeeper.Keeper
	AssemblyKeeper   assemblymodulekeeper.Keeper
	PersonhoodKeeper personhoodmodulekeeper.Keeper
	PkiKeeper        pkimodulekeeper.Keeper
	ShieldedKeeper   shieldedmodulekeeper.Keeper

	ShieldedStakingKeeper shieldedstakingmodulekeeper.Keeper

	// rewardsRouter is the msg router handed to every module that dispatches
	// msgs on someone's behalf. See app/operator_router.go.
	rewardsRouter *OperatorRewardsRouter
}

func init() {
	var err error
	clienthelpers.EnvPrefix = Name
	DefaultNodeHome, err = clienthelpers.GetNodeHomeDirectory("." + Name)
	if err != nil {
		panic(err)
	}
}

// AppConfig returns the default app config.
func AppConfig() depinject.Config {
	return depinject.Configs(
		appConfig,
		depinject.Supply(
			// supply custom module basics
			map[string]module.AppModuleBasic{
				genutiltypes.ModuleName: genutil.NewAppModuleBasic(genutiltypes.DefaultMessageValidator),
			},
		),
		// Override x/mint's bonded-ratio inflation with the investor pillar's
		// fixed 1 ERTH/sec emission — one of the chain's four pillars, and the
		// only one that pays stakers. See app/mint.go.
		depinject.Provide(ProvideEarthMintFn),
		// Every module that dispatches msgs on someone's behalf (authz, gov,
		// group) gets the router that refuses an operator's reward claim and
		// foreign withdraw address. See app/operator_router.go.
		depinject.Provide(ProvideOperatorRewardsRouter),
		depinject.BindInterface(messageRouterTypeName, operatorRouterTypeName),
	)
}

// New returns a reference to an initialized App.
func New(
	logger log.Logger,
	db dbm.DB,
	traceStore io.Writer,
	loadLatest bool,
	appOpts servertypes.AppOptions,
	baseAppOptions ...func(*baseapp.BaseApp),
) *App {
	var (
		app        = &App{}
		appBuilder *runtime.AppBuilder

		// merge the AppConfig and other configuration in one config
		appConfig = depinject.Configs(
			AppConfig(),
			depinject.Supply(
				appOpts, // supply app options
				logger,  // supply logger
				// here alternative options can be supplied to the DI container.
				// those options can be used f.e to override the default behavior of some modules.
				// for instance supplying a custom address codec for not using bech32 addresses.
				// read the depinject documentation and depinject module wiring for more information
				// on available options and how to use them.
			),
		)
	)

	var appModules map[string]appmodule.AppModule
	if err := depinject.Inject(appConfig,
		&appBuilder,
		&appModules,
		&app.appCodec,
		&app.legacyAmino,
		&app.txConfig,
		&app.interfaceRegistry,
		&app.AuthKeeper,
		&app.BankKeeper,
		&app.StakingKeeper,
		&app.SlashingKeeper,
		&app.MintKeeper,
		&app.DistrKeeper,
		&app.GovKeeper,
		&app.UpgradeKeeper,
		&app.AuthzKeeper,
		&app.ConsensusParamsKeeper,
		&app.CircuitBreakerKeeper,
		&app.ParamsKeeper,
		&app.FeeGrantKeeper,
		&app.EarthKeeper,
		&app.DexKeeper,
		&app.AllocationKeeper,
		&app.AssemblyKeeper,
		&app.PersonhoodKeeper,
		&app.PkiKeeper,
		&app.ShieldedKeeper,
		&app.ShieldedStakingKeeper,
		&app.rewardsRouter,
	); err != nil {
		panic(err)
	}
	app.rewardsRouter.SetChecker(app.AuthKeeper.AddressCodec(), app.ShieldedStakingKeeper)

	// The capital stream's emergency fund pays the SDK community pool, so its
	// handler is registered here rather than from the owning module's wiring the
	// way x/dex registers lp_rewards: x/distribution is an SDK module and cannot
	// register itself, and x/allocation cannot ask the container for the
	// distribution keeper without closing a cycle through the staking hooks it
	// provides. Registering after Inject is safe — the handler map is a reference
	// type shared by every copy of the keeper, and nothing reads it until the
	// first BeginBlock.
	app.AllocationKeeper.RegisterIntegratedHandler(
		allocationmoduletypes.STREAM_ID_GROUNDWORKS,
		allocationmoduletypes.HandlerCommunityPool,
		allocationmodulekeeper.CommunityPoolHandler(app.AllocationKeeper, app.DistrKeeper),
	)
	// The streams' truncation residue goes to the same place, by a separate wire.
	// An integrated handler only runs when its option has accrued something, so
	// routing the dust through the emergency fund would strand it for as long as
	// nobody voted for that fund. See keeper.SweepResidue.
	app.AllocationKeeper.RegisterResidueSink(
		allocationmodulekeeper.ResidueSink(app.AllocationKeeper, app.DistrKeeper),
	)
	// Non-hub spoke assets left behind if an auction pool empties completely
	// go to the community pool rather than being burned.
	dexModAddr := authtypes.NewModuleAddress(dexmoduletypes.ModuleName)
	app.DexKeeper.RegisterCommunityPoolSink(func(ctx context.Context, coins sdk.Coins) error {
		return app.DistrKeeper.FundCommunityPool(ctx, coins, dexModAddr)
	})

	// The shielded pool's bank rules: nothing enters the pool account except
	// through its keeper, and ANML never reaches an ordinary account. Every
	// copy of the bank keeper shares one restriction chain, so appending here
	// covers every module and every message. See
	// x/shielded/keeper/send_restriction.go.
	app.BankKeeper.AppendSendRestriction(app.ShieldedKeeper.SendRestriction)
	// Private staking's account takes coins only from the pool and from
	// distribution; and it snapshots proposals through x/gov, which takes its
	// tally function and so cannot be one of its depinject inputs.
	app.BankKeeper.AppendSendRestriction(app.ShieldedStakingKeeper.SendRestriction)
	app.ShieldedStakingKeeper.SetGovKeeper(app.GovKeeper)

	// add to default baseapp options
	// enable optimistic execution
	baseAppOptions = append(baseAppOptions, baseapp.SetOptimisticExecution())

	// Report the app version the network agreed on.
	//
	// baseapp keeps this in a plain field that nothing but SetProtocolVersion
	// writes -- there is no VersionModifier in SDK v0.53 and x/upgrade does not
	// bump it -- so leaving it unset makes ABCI Info answer 0 while
	// consensus_params.version.app says 1. Nothing in normal operation reads the
	// difference, which is why a chain can run for tens of thousands of blocks
	// without noticing.
	//
	// State sync is the one thing that checks, as the last step of a restore.
	// A joining node discovers a snapshot, fetches every chunk, applies them all,
	// and only then fails with
	//
	//   snapshot restoration failed: app version mismatch. Expected: 1, got: 0
	//
	// leaving from-genesis replay as the only way in.
	//
	// MUST equal networks/genesis/chain.json's app_version.
	// TestAppVersionMatchesChainJSON (networks/) pins the pair
	// together, because nothing else would notice them drifting apart until the
	// next person tried to join.
	baseAppOptions = append(baseAppOptions, func(bapp *baseapp.BaseApp) {
		bapp.SetProtocolVersion(AppVersion)
	})

	// The app mempool is always the no-op one, whatever app.toml says. The
	// SDK's priority and sender-nonce mempools key txs by signer and refuse
	// one with none, and baseapp calls mempool.Remove after a block tx's ante
	// has written: on such a node every private tx in a block fails after its
	// fee and nullifiers were committed, while a no-op node runs its msg.
	// Different results, different AppHash -- the node forks off. So the
	// option is appended last (after whatever server.DefaultBaseappOptions
	// derived from mempool.max-txs) and a configured value is ignored loudly.
	if v := appOpts.Get(server.FlagMempoolMaxTxs); v != nil {
		if n, err := cast.ToIntE(v); err != nil || n != -1 {
			logger.Error("ignoring app.toml mempool.max-txs: EARTH always runs the no-op app mempool (private txs are unsigned)",
				"max-txs", v)
		}
	}
	baseAppOptions = append(baseAppOptions, baseapp.SetMempool(mempool.NoOpMempool{}))
	// Proposals leave out private txs past the block's private action cap
	// (app/prepare_proposal.go).
	baseAppOptions = append(baseAppOptions, privateCapPrepareProposal(app.ShieldedKeeper, app.txConfig.TxDecoder()))

	// build app
	app.App = appBuilder.Build(db, traceStore, baseAppOptions...)

	// register legacy modules
	//
	// x/wasm rides along inside this call: its keeper is built between the IBC
	// keepers and the IBC routers, because it needs the former and the latter
	// need it. See app/wasm.go.
	if err := app.registerIBCModules(appOpts); err != nil {
		panic(err)
	}

	// Replace the default ante handler with one that knows about contracts, the
	// circuit breaker and redundant IBC relays. Must follow Build — the default
	// is installed as a baseapp option during it — and must precede the first
	// transaction, which Load is nowhere near. See app/ante.go.
	// The msg router's breaker too (x/circuit set its keeper there during
	// Build): chamber votes pass it (chamberExemptBreaker).
	app.SetCircuitBreaker(chamberExemptBreaker{&app.CircuitBreakerKeeper})

	if err := app.setAnteHandler(); err != nil {
		panic(err)
	}

	// Bound what each tx can leave in its ABCI result (app/result_cap.go).
	// After every msg service is registered (Build, registerIBCModules) and
	// before the first tx.
	if _, err := wrapMsgRoutes(app.MsgServiceRouter()); err != nil {
		panic(fmt.Errorf("wrapping msg routes for the result cap: %w", err))
	}
	// Gov proposals' msgs run in EndBlock: one result meter per block for
	// them. Before Load, which fixes the EndBlock order.
	if err := meterGovEndBlock(app.ModuleManager); err != nil {
		panic(fmt.Errorf("metering gov's EndBlock for the result cap: %w", err))
	}

	// State sync has to carry contract code, which lives outside the IAVL tree.
	// Must precede Load: the snapshot manager is sealed there.
	if err := app.registerWasmSnapshotter(); err != nil {
		panic(fmt.Errorf("registering wasm snapshot extension: %w", err))
	}

	/****  Module Options ****/

	// create the simulation manager and define the order of the modules for deterministic simulations
	overrideModules := map[string]module.AppModuleSimulation{
		authtypes.ModuleName: auth.NewAppModule(app.appCodec, app.AuthKeeper, authsims.RandomGenesisAccounts, nil),
	}
	app.sm = module.NewSimulationManagerFromAppModules(app.ModuleManager.Modules, overrideModules)

	app.sm.RegisterStoreDecoders()

	// A custom InitChainer sets if extra pre-init-genesis logic is required.
	// This is necessary for manually registered modules that do not support app wiring.
	// Manually set the module version map as shown below.
	// The upgrade module will automatically handle de-duplication of the module version map.
	app.SetInitChainer(func(ctx sdk.Context, req *abci.RequestInitChain) (*abci.ResponseInitChain, error) {
		if err := app.UpgradeKeeper.SetModuleVersionMap(ctx, app.ModuleManager.GetVersionMap()); err != nil {
			return nil, err
		}
		return app.App.InitChainer(ctx, req)
	})

	// Register upgrade handlers and, when restarting into a pending upgrade,
	// install the store loader that applies its StoreUpgrades. Must precede
	// Load: the store loader has to be set before the multistore is read.
	// See app/upgrades.go.
	app.setupUpgrades()

	if err := app.Load(loadLatest); err != nil {
		panic(err)
	}

	// After Load, because it reads pinned code ids out of the loaded store and
	// warms the node-local wasmvm cache from them.
	if err := app.initializeWasmPinnedCodes(loadLatest); err != nil {
		panic(fmt.Errorf("initializing pinned wasm codes: %w", err))
	}

	return app
}

// GetSubspace returns a param subspace for a given module name.
func (app *App) GetSubspace(moduleName string) paramstypes.Subspace {
	subspace, _ := app.ParamsKeeper.GetSubspace(moduleName)
	return subspace
}

// LegacyAmino returns App's amino codec.
func (app *App) LegacyAmino() *codec.LegacyAmino {
	return app.legacyAmino
}

// AppCodec returns App's app codec.
func (app *App) AppCodec() codec.Codec {
	return app.appCodec
}

// InterfaceRegistry returns App's InterfaceRegistry.
func (app *App) InterfaceRegistry() codectypes.InterfaceRegistry {
	return app.interfaceRegistry
}

// TxConfig returns App's TxConfig
func (app *App) TxConfig() client.TxConfig {
	return app.txConfig
}

// GetKey returns the KVStoreKey for the provided store key.
func (app *App) GetKey(storeKey string) *storetypes.KVStoreKey {
	kvStoreKey, ok := app.UnsafeFindStoreKey(storeKey).(*storetypes.KVStoreKey)
	if !ok {
		return nil
	}
	return kvStoreKey
}

// SimulationManager implements the SimulationApp interface
func (app *App) SimulationManager() *module.SimulationManager {
	return app.sm
}

// RegisterAPIRoutes registers all application module routes with the provided
// API server.
func (app *App) RegisterAPIRoutes(apiSvr *api.Server, apiConfig config.APIConfig) {
	app.App.RegisterAPIRoutes(apiSvr, apiConfig)
	// register swagger API in app.go so that other applications can override easily
	if err := server.RegisterSwaggerAPI(apiSvr.ClientCtx, apiSvr.Router, apiConfig.Swagger); err != nil {
		panic(err)
	}

	// register app's OpenAPI routes.
	openapi.RegisterOpenAPIService(Name, apiSvr.Router)
}

// GetMaccPerms returns a copy of the module account permissions
//
// NOTE: This is solely to be used for testing purposes.
func GetMaccPerms() map[string][]string {
	dup := make(map[string][]string)
	for _, perms := range moduleAccPerms {
		dup[perms.GetAccount()] = perms.GetPermissions()
	}

	return dup
}
