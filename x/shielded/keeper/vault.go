package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/earth-network/earth/x/shielded/types"
)

// vaultDepositKey marks a context in which x/shielded is legitimately funding
// wasm_vault via ReleaseToModule. SendRestriction refuses every other deposit
// to wasm_vault so its bank balance stays strictly equal to VaultBalances.
type vaultDepositKey struct{}

func vaultDepositCtx(ctx context.Context) context.Context {
	return sdk.UnwrapSDKContext(ctx).WithValue(vaultDepositKey{}, true)
}

func isVaultDeposit(ctx context.Context) bool {
	v, _ := ctx.Value(vaultDepositKey{}).(bool)
	return v
}

// VaultDepositContext authorizes a legitimate transfer into wasm_vault (used
// by x/wasm vault swaps and contract self-deposits). Callers MUST reconcile
// VaultBalances in the same state transition.
func (k Keeper) VaultDepositContext(ctx context.Context) context.Context {
	return vaultDepositCtx(ctx)
}

// WasmVaultAddress is the module account holding all escrowed CosmWasm
// contract vault balances.
func (k Keeper) WasmVaultAddress() sdk.AccAddress { return k.wasmVaultAddr }

// GetVaultBalance returns contract's escrowed balance of denom in wasm_vault.
func (k Keeper) GetVaultBalance(ctx context.Context, contract, denom string) (math.Int, error) {
	amt, err := k.VaultBalances.Get(ctx, collections.Join(contract, denom))
	if errors.Is(err, collections.ErrNotFound) {
		return math.ZeroInt(), nil
	}
	return amt, err
}

// GetAllVaultBalances returns all positive escrowed balances held for contract
// in wasm_vault, sorted by denom.
func (k Keeper) GetAllVaultBalances(ctx context.Context, contract string) (sdk.Coins, error) {
	var out sdk.Coins
	rng := collections.NewPrefixedPairRange[string, string](contract)
	err := k.VaultBalances.Walk(ctx, rng, func(key collections.Pair[string, string], val math.Int) (bool, error) {
		if val.IsPositive() {
			out = append(out, sdk.NewCoin(key.K2(), val))
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	return out.Sort(), nil
}

// CreditVault adds coin to contract's escrowed ledger inside wasm_vault.
// Callers MUST move the backing coins into wasm_vault in the same state transition.
func (k Keeper) CreditVault(ctx context.Context, contract string, coin sdk.Coin) error {
	if !coin.IsValid() || !coin.IsPositive() {
		return errorsmod.Wrapf(types.ErrInvalidVaultAction, "credit amount %s must be positive", coin)
	}
	cur, err := k.GetVaultBalance(ctx, contract, coin.Denom)
	if err != nil {
		return err
	}
	return k.VaultBalances.Set(ctx, collections.Join(contract, coin.Denom), cur.Add(coin.Amount))
}

// DebitVault subtracts coin from contract's escrowed ledger inside wasm_vault,
// removing the store entry when the balance reaches zero.
func (k Keeper) DebitVault(ctx context.Context, contract string, coin sdk.Coin) error {
	if !coin.IsValid() || !coin.IsPositive() {
		return errorsmod.Wrapf(types.ErrInvalidVaultAction, "debit amount %s must be positive", coin)
	}
	cur, err := k.GetVaultBalance(ctx, contract, coin.Denom)
	if err != nil {
		return err
	}
	if cur.LT(coin.Amount) {
		return types.ErrInsufficientVaultBalance.Wrapf("%s has %s%s, needs %s", contract, cur, coin.Denom, coin)
	}
	next := cur.Sub(coin.Amount)
	key := collections.Join(contract, coin.Denom)
	if next.IsZero() {
		return k.VaultBalances.Remove(ctx, key)
	}
	return k.VaultBalances.Set(ctx, key, next)
}

// TransferVault moves coin inside wasm_vault from fromContract to toContract
// without touching any external account or unshielding shielded-only denoms.
func (k Keeper) TransferVault(ctx context.Context, fromContract, toContract string, coin sdk.Coin) error {
	if fromContract == toContract {
		return errorsmod.Wrap(types.ErrInvalidVaultAction, "cannot transfer vault balance to self")
	}
	if err := k.DebitVault(ctx, fromContract, coin); err != nil {
		return err
	}
	return k.CreditVault(ctx, toContract, coin)
}

// MintFromVault debits coin from contract's wasm_vault balance and mints one
// or more shielded notes directly into the shielded pool for pc/ciphertext.
func (k Keeper) MintFromVault(ctx context.Context, contract string, coin sdk.Coin, pc, ciphertext []byte) ([]uint64, error) {
	if err := k.DebitVault(ctx, contract, coin); err != nil {
		return nil, err
	}
	return k.MintNoteSplit(ctx, types.WasmVaultModuleName, coin, pc, ciphertext)
}

// AssertVaultInvariants verifies that wasm_vault's bank balance for every denom
// equals the exact sum of VaultBalances across all contracts, with no negative
// or zero stored entries.
func (k Keeper) AssertVaultInvariants(ctx context.Context) error {
	totals := map[string]math.Int{}
	if err := k.VaultBalances.Walk(ctx, nil, func(key collections.Pair[string, string], val math.Int) (bool, error) {
		if !val.IsPositive() {
			return true, types.ErrInvariant.Wrapf("wasm_vault entry (%s, %s) has non-positive balance %s", key.K1(), key.K2(), val)
		}
		cur, ok := totals[key.K2()]
		if !ok {
			cur = math.ZeroInt()
		}
		totals[key.K2()] = cur.Add(val)
		return false, nil
	}); err != nil {
		return err
	}
	for denom, want := range totals {
		held := k.bankKeeper.GetBalance(ctx, k.wasmVaultAddr, denom).Amount
		if !held.Equal(want) {
			return types.ErrInvariant.Wrapf("wasm_vault %s: bank holds %s, ledger sums to %s", denom, held, want)
		}
	}
	for _, c := range k.bankKeeper.GetAllBalances(ctx, k.wasmVaultAddr) {
		if _, ok := totals[c.Denom]; !ok {
			return types.ErrInvariant.Wrapf("wasm_vault holds %s with no contract ledger entries", c)
		}
	}
	return nil
}
