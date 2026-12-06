package app

import (
	"context"

	"cosmossdk.io/math"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/cosmos/cosmos-sdk/types/module"
)

// UpgradeV1_6_0 introduces per-vintage derth scale (auto-splitting validator
// books when a new month opens with rate >= 10) and removes the min_delegation
// floor so any positive delegation crediting >= 1 base unit of derth succeeds.
const UpgradeV1_6_0 = "v1.6.0"

func v1_6_0Handler(app *App) upgradetypes.UpgradeHandler {
	return func(ctx context.Context, _ upgradetypes.Plan, fromVM module.VersionMap) (module.VersionMap, error) {
		vm, err := app.ModuleManager.RunMigrations(ctx, app.Configurator(), fromVM)
		if err != nil {
			return vm, err
		}
		params, err := app.ShieldedStakingKeeper.Params.Get(ctx)
		if err != nil {
			return vm, err
		}
		params.MinDelegation = math.ZeroInt()
		if err := params.Validate(); err != nil {
			return vm, err
		}
		if err := app.ShieldedStakingKeeper.Params.Set(ctx, params); err != nil {
			return vm, err
		}
		return vm, nil
	}
}
