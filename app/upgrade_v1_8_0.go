package app

import (
	"context"

	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/cosmos/cosmos-sdk/types/module"

	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
)

// UpgradeV1_8_0 adds generalizable CosmWasm ZK proof-of-personhood verification
// (VerifyMembership custom query) and shielded contract vaults (wasm_vault +
// MsgExecuteContractPrivate + MintShieldedNote/TransferVault/BurnVault/SwapVault/
// DepositToVault) so dApps can natively hold, swap, and pay shielded ANML while
// keeping human ANML 100% shielded.
const UpgradeV1_8_0 = "v1.8.0"

func v1_8_0Handler(app *App) upgradetypes.UpgradeHandler {
	return func(ctx context.Context, _ upgradetypes.Plan, fromVM module.VersionMap) (module.VersionMap, error) {
		vm, err := app.ModuleManager.RunMigrations(ctx, app.Configurator(), fromVM)
		if err != nil {
			return vm, err
		}
		// Materialize the new module accounts with their configured permissions
		// (InitGenesis does not re-run on an in-place upgrade).
		app.AuthKeeper.GetModuleAccount(ctx, shieldedtypes.WasmVaultModuleName)
		app.AuthKeeper.GetModuleAccount(ctx, shieldedtypes.WasmPrivateCallerModuleName)
		if err := app.ShieldedKeeper.AssertInvariants(ctx); err != nil {
			return vm, err
		}
		return vm, nil
	}
}
