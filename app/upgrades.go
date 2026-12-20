package app

import (
	"context"
	"fmt"

	storetypes "cosmossdk.io/store/types"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/cosmos/cosmos-sdk/types/module"
)

// Upgrade is one named, governance-scheduled chain upgrade.
//
// When a MsgSoftwareUpgrade proposal passes, the chain halts at the plan height
// with `UPGRADE "<name>" NEEDED`. Operators then swap in a binary whose Upgrades
// list contains an entry with a matching Name; that binary migrates state and
// continues. A binary without the matching entry halts again at the same height.
type Upgrade struct {
	// Name must exactly match the name in the passed MsgSoftwareUpgrade plan.
	Name string

	// CreateHandler runs once, at the upgrade height, before any block is
	// processed. Return RunMigrations to execute the registered module
	// migrations; add bespoke state fixes around it as needed.
	CreateHandler func(app *App) upgradetypes.UpgradeHandler

	// StoreUpgrades declares module stores added, renamed or deleted by this
	// upgrade. This is NOT optional when the module set changes: the commit
	// multistore has to be told about a new store key before it can be loaded,
	// and the chain will fail to start otherwise.
	StoreUpgrades storetypes.StoreUpgrades
}

// Upgrades lists every upgrade this binary can perform. Entries are kept after
// they have been applied, so a node syncing from genesis replays each one in
// turn.
//
// To add an upgrade named "v2" that introduces a new module store:
//
//	{
//	    Name: "v2",
//	    CreateHandler: func(app *App) upgradetypes.UpgradeHandler {
//	        return func(ctx context.Context, plan upgradetypes.Plan, fromVM module.VersionMap) (module.VersionMap, error) {
//	            return app.ModuleManager.RunMigrations(ctx, app.Configurator(), fromVM)
//	        }
//	    },
//	    StoreUpgrades: storetypes.StoreUpgrades{Added: []string{"newmodule"}},
//	}
//
// earth-2 launched from a fresh genesis on v1.3.1; every earlier upgrade
// belongs to the chains it replaced.
// UpgradeV1_5_0 bundles the post-v1.4.0 security and protocol fixes: atomic
// MsgDelegate execution in the private ante, proof identity binding in
// SighashFields across x/personhood and x/assembly, revocation exclusion
// hardening, auction POL buyback-and-burn, LP volume depth re-clamping,
// snapshot supply preservation, and halt-emission accrual caps.
const UpgradeV1_5_0 = "v1.5.0"

// UpgradeV1_7_0 introduces the flat reflexive DEX swap fee (x/dex): one
// universal swap fee per hop that starts at params.swap_fee (0.30%) and
// compresses automatically once per UTC day toward params.min_swap_fee
// (0.02%, 2 bps) as chain-wide DEX volume grows, while keeping wash-trading
// Groundworks LP rewards strictly negative-EV across the curve. Adds
// Query/SwapFee (also allowlisted for CosmWasm). Existing stored Params decode
// nil/zero for the new fields and fall back to compiled-in defaults via
// *OrDefault(), so no state migration is required.
const UpgradeV1_7_0 = "v1.7.0"

var Upgrades = []Upgrade{
	{Name: UpgradeV1_4_0, CreateHandler: v1_4_0Handler},
	{Name: UpgradeV1_5_0, CreateHandler: defaultUpgradeHandler},
	{Name: UpgradeV1_6_0, CreateHandler: v1_6_0Handler},
	{Name: UpgradeV1_7_0, CreateHandler: defaultUpgradeHandler},
	{Name: UpgradeV1_8_0, CreateHandler: v1_8_0Handler},
}

// setupUpgrades registers the upgrade handlers and, if the node is restarting
// into a pending upgrade, installs the store loader that applies its
// StoreUpgrades.
//
// MUST be called before app.Load(): the store loader has to be in place before
// the multistore is read, and BaseApp panics if it is set afterwards.
func (app *App) setupUpgrades() {
	for _, u := range Upgrades {
		app.UpgradeKeeper.SetUpgradeHandler(u.Name, u.CreateHandler(app))
	}

	upgradeInfo, err := app.UpgradeKeeper.ReadUpgradeInfoFromDisk()
	if err != nil {
		panic(fmt.Sprintf("failed to read upgrade info from disk: %v", err))
	}
	// No pending upgrade, or the operator explicitly chose to skip this height.
	if upgradeInfo.Name == "" || app.UpgradeKeeper.IsSkipHeight(upgradeInfo.Height) {
		return
	}

	for _, u := range Upgrades {
		if u.Name != upgradeInfo.Name {
			continue
		}
		// Copy: the loader keeps the pointer past this loop iteration.
		storeUpgrades := u.StoreUpgrades
		app.SetStoreLoader(upgradetypes.UpgradeStoreLoader(upgradeInfo.Height, &storeUpgrades))
		return
	}
}

// defaultUpgradeHandler runs the standard module migrations and nothing else.
// Suitable for any upgrade that changes logic or parameters but not the set of
// modules.
//
// Used by migration-only upgrades in Upgrades, and spliced in by
// scripts/rehearse-*.sh.
func defaultUpgradeHandler(app *App) upgradetypes.UpgradeHandler {
	return func(ctx context.Context, _ upgradetypes.Plan, fromVM module.VersionMap) (module.VersionMap, error) {
		return app.ModuleManager.RunMigrations(ctx, app.Configurator(), fromVM)
	}
}
