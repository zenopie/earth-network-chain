package app

import (
	"fmt"

	"cosmossdk.io/core/appmodule"
	storetypes "cosmossdk.io/store/types"
	"github.com/CosmWasm/wasmd/x/wasm"
	wasmkeeper "github.com/CosmWasm/wasmd/x/wasm/keeper"
	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"
	wasmvmtypes "github.com/CosmWasm/wasmvm/v3/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	servertypes "github.com/cosmos/cosmos-sdk/server/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	distrkeeper "github.com/cosmos/cosmos-sdk/x/distribution/keeper"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/spf13/cast"

	allocationmoduletypes "github.com/earth-network/earth/x/allocation/types"
	dexmoduletypes "github.com/earth-network/earth/x/dex/types"
	earthmodulekeeper "github.com/earth-network/earth/x/earth/keeper"
	earthmoduletypes "github.com/earth-network/earth/x/earth/types"
	personhoodmoduletypes "github.com/earth-network/earth/x/personhood/types"
	pkimoduletypes "github.com/earth-network/earth/x/pki/types"
	shieldedmoduletypes "github.com/earth-network/earth/x/shielded/types"
	shieldedstakingmoduletypes "github.com/earth-network/earth/x/shieldedstaking/types"
)

// x/wasm on earth is permissionless: anyone may upload code and anyone may
// instantiate it, paying only gas. That is wasmd's own default
// (wasmtypes.DefaultParams), so the genesis in networks/genesis/app_state.json
// states it explicitly rather than inheriting it — a chain that is open by
// accident and a chain that is open on purpose look identical until someone
// changes the default underneath you.
//
// Two consequences worth holding in mind, neither of them a reason to close it:
//
//   - Code blobs are up to 800KB (wasmtypes.MaxWasmSize) and live in state
//     forever. Gas is the only thing pricing that, and x/earth burns half of
//     every fee rather than paying it to the validators actually storing the
//     bytes. If upload spam ever becomes real, CodeUploadAccess is a governance
//     parameter and can be tightened without a binary upgrade.
//   - A contract address is an ordinary account. It is not a module account, so
//     it is not on blockAccAddrs, and x/dex's solvency invariant is unaffected
//     by anything a contract holds.

// wasmAcceptedQueries is the allowlist of gRPC queries a contract may call.
//
// wasmd rejects every gRPC and Stargate query by default, and that default is
// the right one: a contract that reads a protobuf response is frozen to that
// response's wire shape, so every path listed here is a promise that the
// response type will not change incompatibly for as long as the path is
// allowed. Adding a field is fine; renumbering, removing or repurposing one
// breaks deployed contracts silently, which is far worse than breaking them
// loudly.
//
// Messages need no equivalent list. Contracts dispatch them as
// CosmosMsg::Any, which wasmd routes through the same MsgServiceRouter a
// normal transaction uses (wasmkeeper.EncodeAnyMsg), so every module's own
// validation, authority checks and events apply unchanged. There is nothing a
// contract can send that a user could not have sent themselves.
//
// The list is deliberately short and made of bounded, keyed lookups. Paginated
// list queries — dex ListPool, allocation Options, personhood
// RegistrationCountries — are left out for now: they are deterministic, but
// they let one contract call walk an unbounded amount of state, and nothing has
// asked for them yet. Adding a path later is a one-line change plus an upgrade;
// removing one after contracts depend on it is not.
func wasmAcceptedQueries() wasmkeeper.AcceptedQueries {
	return wasmkeeper.AcceptedQueries{
		// x/personhood — aggregate counts only. There is no "is this address a
		// human" query: personhood is private, and nothing on chain links an
		// address to a registration.
		"/earth.personhood.v1.Query/CaretakerVoterCount": func() proto.Message {
			return &personhoodmoduletypes.QueryCaretakerVoterCountResponse{}
		},
		"/earth.personhood.v1.Query/RegistrationCount": func() proto.Message {
			return &personhoodmoduletypes.QueryRegistrationCountResponse{}
		},
		"/earth.personhood.v1.Query/Params": func() proto.Message {
			return &personhoodmoduletypes.QueryParamsResponse{}
		},

		// Handle resolves a name in the public handle directory (status and
		// shielded address), public by design.
		"/earth.personhood.v1.Query/Handle": func() proto.Message {
			return &personhoodmoduletypes.QueryHandleResponse{}
		},

		// x/shielded — the pool's public face: tree size and root, whether a
		// root is still an anchor, whether a nullifier is spent. Nothing here
		// names an owner; a contract can only learn what any observer can.
		"/earth.shielded.v1.Query/Tree": func() proto.Message {
			return &shieldedmoduletypes.QueryTreeResponse{}
		},
		"/earth.shielded.v1.Query/Root": func() proto.Message {
			return &shieldedmoduletypes.QueryRootResponse{}
		},
		"/earth.shielded.v1.Query/Nullifier": func() proto.Message {
			return &shieldedmoduletypes.QueryNullifierResponse{}
		},
		"/earth.shielded.v1.Query/VaultBalances": func() proto.Message {
			return &shieldedmoduletypes.QueryVaultBalancesResponse{}
		},
		"/earth.shielded.v1.Query/ShieldedIBC": func() proto.Message {
			return &shieldedmoduletypes.QueryShieldedIBCResponse{}
		},

		// x/shieldedstaking — the epoch and one validator's live rate and
		// derth supply (what a derth note is worth), keyed lookups both.
		"/earth.shieldedstaking.v1.Query/Epoch": func() proto.Message {
			return &shieldedstakingmoduletypes.QueryEpochResponse{}
		},
		"/earth.shieldedstaking.v1.Query/Validator": func() proto.Message {
			return &shieldedstakingmoduletypes.QueryValidatorResponse{}
		},

		// x/dex — pool reserves, so a contract can price a swap before sending
		// MsgSwap as an Any message.
		"/earth.dex.v1.Query/GetPool": func() proto.Message {
			return &dexmoduletypes.QueryGetPoolResponse{}
		},
		"/earth.dex.v1.Query/LiquidityAuction": func() proto.Message {
			return &dexmoduletypes.QueryLiquidityAuctionResponse{}
		},
		"/earth.dex.v1.Query/Params": func() proto.Message {
			return &dexmoduletypes.QueryParamsResponse{}
		},
		"/earth.dex.v1.Query/SwapFee": func() proto.Message {
			return &dexmoduletypes.QuerySwapFeeResponse{}
		},
		// The swap itself priced in a discarded cache (pending LP rewards
		// settled first): bounded work, two pools at most, gas metered
		// against the caller like any other read.
		"/earth.dex.v1.Query/SimulateSwapExactIn": func() proto.Message {
			return &dexmoduletypes.QuerySimulateSwapExactInResponse{}
		},

		// x/allocation — a contract that wants to be an allocation option, or
		// to report what a voter has committed, reads it here.
		"/earth.allocation.v1.Query/Option": func() proto.Message {
			return &allocationmoduletypes.QueryOptionResponse{}
		},
		"/earth.allocation.v1.Query/Voter": func() proto.Message {
			return &allocationmoduletypes.QueryVoterResponse{}
		},
		"/earth.allocation.v1.Query/Params": func() proto.Message {
			return &allocationmoduletypes.QueryParamsResponse{}
		},

		// x/earth and x/pki params: emission rate and trust-store settings.
		// Params responses are the safest thing on this list — they are a single
		// keyed read and the type is stable by construction.
		"/earth.earth.v1.Query/Params": func() proto.Message {
			return &earthmoduletypes.QueryParamsResponse{}
		},
		"/earth.pki.v1.Query/Params": func() proto.Message {
			return &pkimoduletypes.QueryParamsResponse{}
		},

		// SDK modules. Bank and staking already have native CosmWasm query
		// variants (BankQuery, StakingQuery) that need no allowlist; these are
		// the ones those variants do not cover.
		"/cosmos.auth.v1beta1.Query/Account": func() proto.Message {
			return &authtypes.QueryAccountResponse{}
		},
		"/cosmos.bank.v1beta1.Query/DenomMetadata": func() proto.Message {
			return &banktypes.QueryDenomMetadataResponse{}
		},
		"/cosmos.staking.v1beta1.Query/Delegation": func() proto.Message {
			return &stakingtypes.QueryDelegationResponse{}
		},
		"/cosmos.staking.v1beta1.Query/UnbondingDelegation": func() proto.Message {
			return &stakingtypes.QueryUnbondingDelegationResponse{}
		},
		"/cosmos.staking.v1beta1.Query/Validator": func() proto.Message {
			return &stakingtypes.QueryValidatorResponse{}
		},
		"/cosmos.distribution.v1beta1.Query/DelegationRewards": func() proto.Message {
			return &distrtypes.QueryDelegationRewardsResponse{}
		},
	}
}

// burnRecorder counts contract-initiated burns into x/earth's burn counters.
//
// CosmWasm's BankMsg::Burn moves a contract's coins into the x/wasm module
// account and destroys them there (wasmd x/wasm/keeper/handler_plugin.go,
// NewBurnCoinMessageHandler). That is a real reduction in ERTH supply and it
// happens entirely inside wasmd, which knows nothing about this chain's
// tokenomics — so without this decorator the coins vanish from supply and no
// counter moves.
//
// It is counted because it is economically real: someone chose to destroy value
// on this chain, which is exactly what /earth/earth/v1/burns is for. x/bank
// records what supply remains, never what left, so an uncounted burn is simply
// gone from the record. Contracts are the one burner this chain does not
// author, and x/wasm is permissionless here — anyone may upload and instantiate
// — so this is not a rare path to be argued away; it is whatever deployed
// contracts choose to do.
//
// Not covered: wasmd's other burn through this account, VestingCoinBurner,
// which fires when a contract is instantiated at an address already holding a
// vesting account and destroys its original vesting balances. Counting it would
// mean recomputing wasmd's own choice of which denoms to burn — it derives them
// from GetOriginalVesting internally and reports nothing back — and a copy of
// that logic would drift silently. It needs a vesting account deliberately
// parked at a contract's future address, so it is an instantiation collision
// rather than a mechanism.
//
// Nor is it the only ERTH burn outside these counters — staking slashing and
// vetoed governance deposits both destroy supply and are deliberately out of
// scope. See x/earth/keeper/burns.go: these counters answer what the tokenomics
// destroyed, not what the total supply did.
//
// The recording deliberately runs AFTER the inner handler and only on success,
// which is what RecordBurn's contract asks for: the counter must live or die
// with the burn it describes. A failed dispatch records nothing, and a burn
// inside a submessage whose parent later reverts takes its counter with it,
// because both are writes to the same context.
type burnRecorder struct {
	inner wasmkeeper.Messenger
	earth earthmodulekeeper.Keeper
}

var _ wasmkeeper.Messenger = burnRecorder{}

func (b burnRecorder) DispatchMsg(
	ctx sdk.Context,
	contractAddr sdk.AccAddress,
	contractIBCPortID string,
	msg wasmvmtypes.CosmosMsg,
) ([]sdk.Event, [][]byte, [][]*codectypes.Any, error) {
	events, data, responses, err := b.inner.DispatchMsg(ctx, contractAddr, contractIBCPortID, msg)
	if err != nil || msg.Bank == nil || msg.Bank.Burn == nil {
		return events, data, responses, err
	}

	// Same conversion the inner handler used to decide what to burn. It cannot
	// fail here: the handler ran it first and returned an error if it did, and
	// this branch is only reached when the handler succeeded.
	coins, convErr := wasmkeeper.ConvertWasmCoinsToSdkCoins(msg.Bank.Burn.Amount)
	if convErr != nil {
		return nil, nil, nil, convErr
	}
	if err := b.earth.RecordBurn(ctx, earthmoduletypes.SourceWasm, coins); err != nil {
		return nil, nil, nil, err
	}
	return events, data, responses, nil
}

// registerWasmKeeper mounts the x/wasm store and builds its keeper.
//
// Called from registerIBCModules rather than standing on its own, because it
// sits in the middle of that wiring: the keeper needs the channel and transfer
// keepers to give contracts IBC, and the IBC routers in turn need the wasm
// handler to deliver packets addressed to a contract. Splitting it into a
// separate pass would mean building the keeper before the routers and the
// routes after, in two places, for no gain.
func (app *App) registerWasmKeeper(appOpts servertypes.AppOptions) error {
	if err := app.RegisterStores(storetypes.NewKVStoreKey(wasmtypes.StoreKey)); err != nil {
		return err
	}

	// Node-local settings — smart query gas limit, memory cache size, contract
	// debug logging. Not consensus: two nodes may differ here without forking,
	// which is why it comes from app.toml and not from genesis. See
	// cmd/earthd/cmd/config.go for the template that writes the section.
	nodeConfig, err := wasm.ReadNodeConfig(appOpts)
	if err != nil {
		return fmt.Errorf("reading wasm node config: %w", err)
	}
	app.WasmNodeConfig = nodeConfig

	govModuleAddr, err := app.AuthKeeper.AddressCodec().BytesToString(authtypes.NewModuleAddress(govtypes.ModuleName))
	if err != nil {
		return err
	}

	// homeDir, not homeDir/wasm: the keeper appends "wasm" itself when it opens
	// the wasmvm cache. Passing the joined path lands the compiled-module cache
	// in ~/.earth/wasm/wasm, which works but is a confusing thing to find.
	homeDir := cast.ToString(appOpts.Get(flags.FlagHome))

	app.WasmKeeper = wasmkeeper.NewKeeper(
		app.appCodec,
		runtime.NewKVStoreService(app.GetKey(wasmtypes.StoreKey)),
		app.AuthKeeper,
		app.BankKeeper,
		app.StakingKeeper,
		distrkeeper.NewQuerier(app.DistrKeeper),
		app.IBCKeeper.ChannelKeeper, // ICS4Wrapper
		app.IBCKeeper.ChannelKeeper,
		app.IBCKeeper.ChannelKeeperV2,
		app.TransferKeeper,
		app.rewardsRouter, // refuses an operator's reward claim: app/operator_router.go
		app.GRPCQueryRouter(),
		homeDir,
		nodeConfig,
		wasmtypes.VMConfig{},
		wasmkeeper.BuiltInCapabilities(),
		govModuleAddr,
		// Open the query door to the allowlist above. Without this option the
		// keeper keeps DefaultQueryPlugins' Reject*Querier and contracts cannot
		// see any chain module — including x/personhood.
		//
		// Both doors, one list. Grpc is what cosmwasm-std 2.x contracts use and
		// answers in protobuf; Stargate is the 1.x spelling and answers in JSON.
		// They are the same queries with the same allowlist, so serving only the
		// modern one would reject perfectly good contracts for the version of a
		// Rust crate they were built against — while the chain advertises the
		// "stargate" capability and accepts them at upload time regardless.
		//
		// The option merges into DefaultQueryPlugins rather than replacing it,
		// so the native Bank, Staking, Distribution, IBC and Wasm queriers are
		// untouched.
		wasmkeeper.WithQueryPlugins(&wasmkeeper.QueryPlugins{
			Grpc:     wasmkeeper.AcceptListGrpcQuerier(wasmAcceptedQueries(), app.GRPCQueryRouter(), app.appCodec),
			Stargate: wasmkeeper.AcceptListStargateQuerier(wasmAcceptedQueries(), app.GRPCQueryRouter(), app.appCodec),
		}),
		// Count BankMsg::Burn into x/earth. A decorator rather than
		// WithMessageHandler so the default handler chain — bank, staking,
		// distribution, IBC, stargate, Any — stays exactly as wasmd built it;
		// this only observes what passes through. See burnRecorder above.
		//
		// app.EarthKeeper is populated by depinject well before this runs, and
		// the keeper is a value holding collections that reference the store
		// service, so copying it here is the same keeper.
		wasmkeeper.WithMessageHandlerDecorator(func(old wasmkeeper.Messenger) wasmkeeper.Messenger {
			return earthCustomMessenger{
				inner:    burnRecorder{inner: old, earth: app.EarthKeeper},
				shielded: app.ShieldedKeeper,
				bank:     app.BankKeeper,
				earth:    app.EarthKeeper,
				dex:      app.DexKeeper,
				wasm:     &app.WasmKeeper,
			}
		}),
		// Expose generalizable, caller-isolated ZK proof-of-personhood membership
		// verification to CosmWasm contracts via QueryRequest::Custom.
		// Runs as a post-option decorator so it wraps the merged QueryPlugins
		// AND receives the authenticated `caller` contract address directly from
		// wasmd (cannot be spoofed by the contract).
		wasmkeeper.WithQueryHandlerDecorator(func(old wasmkeeper.WasmVMQueryHandler) wasmkeeper.WasmVMQueryHandler {
			return appMembershipQuerier{
				inner:      old,
				personhood: app.PersonhoodKeeper,
				shielded:   app.ShieldedKeeper,
			}
		}),
	)

	app.ShieldedKeeper.RegisterPrivateAction(
		shieldedmoduletypes.TypeMsgExecuteContractPrivate,
		wasmPrivateActionHandler{
			shielded:    app.ShieldedKeeper,
			wasm:        &app.WasmKeeper,
			simGasLimit: *SimulationGasLimit(nodeConfig),
		},
	)

	return nil
}

// registerWasmModule adds x/wasm to the module manager. Separate from the
// keeper because it has to run after the IBC routers are set, and because
// RegisterModules is what wires genesis, queries and msg services.
func (app *App) registerWasmModule() error {
	return app.RegisterModules(
		wasm.NewAppModule(
			app.appCodec,
			&app.WasmKeeper,
			app.StakingKeeper,
			app.AuthKeeper,
			app.BankKeeper,
			app.MsgServiceRouter(),
			nil, // no legacy param subspace: this chain has never had one to migrate
		),
	)
}

// registerWasmSnapshotter teaches state sync about contract code.
//
// Contract bytecode is stored outside the IAVL tree, so a node restored from a
// snapshot without this extension comes up with every contract's metadata and
// none of its code, and halts the first time one is called. Must run before
// app.Load — the snapshot manager is built by baseapp and sealed at load.
func (app *App) registerWasmSnapshotter() error {
	manager := app.SnapshotManager()
	if manager == nil {
		// No snapshot store configured (in-memory apps and most tests).
		return nil
	}
	return manager.RegisterExtensions(
		wasmkeeper.NewWasmSnapshotter(app.CommitMultiStore(), &app.WasmKeeper),
	)
}

// initializeWasmPinnedCodes reloads pinned contracts into the wasmvm cache.
//
// Pinning lives in consensus state but the cache it populates is node-local and
// empty on every restart, so it has to be replayed from state after the store
// is loaded. Skipped when the app was built without loading a version — there
// is no state to read yet.
func (app *App) initializeWasmPinnedCodes(loadLatest bool) error {
	if !loadLatest {
		return nil
	}
	ctx := app.NewUncachedContext(true, cmtproto.Header{})
	return app.WasmKeeper.InitializePinnedCodes(ctx)
}

// RegisterWasm mirrors RegisterIBC: x/wasm is wired by hand rather than by
// depinject, so the client side never learns about it from app.AppConfig() and
// has to be told separately.
//
// Without this, three things are quietly missing and none of them fail loudly:
// `earthd init` writes a genesis with no "wasm" section, so the chain starts
// with no wasm params at all; `earthd tx wasm store` does not exist; and
// MsgStoreCode has no interface registration, so a client cannot even decode
// one. The keeper is a zero value on purpose — only AppModuleBasic's genesis,
// codec and CLI methods are reached from here, and none of them touch it.
func RegisterWasm(cdc codec.Codec) map[string]appmodule.AppModule {
	modules := map[string]appmodule.AppModule{
		wasmtypes.ModuleName: wasm.NewAppModule(cdc, &wasmkeeper.Keeper{}, nil, nil, nil, nil, nil),
	}

	for _, m := range modules {
		if mr, ok := m.(module.AppModuleBasic); ok {
			mr.RegisterInterfaces(cdc.InterfaceRegistry())
		}
	}

	return modules
}
