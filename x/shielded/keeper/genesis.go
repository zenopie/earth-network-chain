package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/earth-network/earth/x/shielded/types"
	"github.com/earth-network/earth/zk/privacy"
)

// InitGenesis loads the pool. The tree's inner nodes are rebuilt from the
// leaves; each exported root record is checked against the rebuilt tree at
// its tree_size (and must not postdate genesis) and loaded, and the rebuilt root is
// recorded as the latest anchor if it is not already (a fresh chain records
// the empty root here). Turnstiles are checked against the balances the bank
// module has already loaded.
func (k Keeper) InitGenesis(ctx context.Context, gs types.GenesisState) error {
	if err := k.Params.Set(ctx, gs.Params); err != nil {
		return err
	}
	// Ensure the pool, wasm_vault, wasm_private_caller, and shielded_ibc module
	// accounts exist, with their permissions, before anything reads or pays them.
	k.authKeeper.GetModuleAccount(ctx, types.ModuleName)
	k.authKeeper.GetModuleAccount(ctx, types.WasmVaultModuleName)
	k.authKeeper.GetModuleAccount(ctx, types.WasmPrivateCallerModuleName)
	k.authKeeper.GetModuleAccount(ctx, types.ShieldedIBCModuleName)

	for _, a := range gs.Assets {
		id, err := k.RegisterAsset(ctx, a.Denom)
		if err != nil {
			return err
		}
		if !bytes.Equal(id, a.AssetId) {
			return fmt.Errorf("asset %q: id mismatch", a.Denom)
		}
	}

	// Every root record must be the root of the first tree_size commitments
	// and must not be dated after genesis: a record is an anchor, and a root
	// taken on faith (or dated into the future, which keeps it inside the
	// anchor window for as long as it likes) would make any note "in" it
	// spendable against the pool. Records are checked as the tree is rebuilt.
	genesisTime := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
	want := make(map[uint64][]byte, len(gs.Roots))
	for i, r := range gs.Roots {
		if r.Time > genesisTime || r.SupersededAt > genesisTime {
			return fmt.Errorf("root %d: time %d (superseded %d) is after genesis time %d", i, r.Time, r.SupersededAt, genesisTime)
		}
		// The latest (last) is not superseded; every other one is, no
		// earlier than it was recorded.
		if last := i == len(gs.Roots)-1; last != (r.SupersededAt == 0) || (!last && r.SupersededAt < r.Time) {
			return fmt.Errorf("root %d: superseded_at %d does not fit its place (latest: %t) and time %d", i, r.SupersededAt, last, r.Time)
		}
		if prev, dup := want[r.TreeSize]; dup && !bytes.Equal(prev, r.Root) {
			return fmt.Errorf("root %d: tree_size %d already has a different root", i, r.TreeSize)
		}
		want[r.TreeSize] = r.Root
	}
	t, err := k.tree(ctx)
	if err != nil {
		return err
	}
	if t.Size() != 0 {
		return fmt.Errorf("note tree is not empty at genesis")
	}
	checkRoot := func() error {
		r, ok := want[t.Size()]
		if !ok {
			return nil
		}
		got, err := t.Root()
		if err != nil {
			return err
		}
		if !bytes.Equal(privacy.FieldBytes(got), r) {
			return fmt.Errorf("root record %X is not the root of the first %d commitments", r, t.Size())
		}
		return nil
	}
	if err := checkRoot(); err != nil {
		return err
	}
	for i, cm := range gs.Commitments {
		leaf, err := privacy.FieldFromBytes(cm)
		if err != nil {
			return fmt.Errorf("commitment %d: %w", i, err)
		}
		if _, err := t.Append(leaf); err != nil {
			return err
		}
		if err := checkRoot(); err != nil {
			return err
		}
	}
	if err := k.TreeSize.Set(ctx, t.Size()); err != nil {
		return err
	}

	for _, nf := range gs.Nullifiers {
		if err := k.Nullifiers.Set(ctx, nf); err != nil {
			return err
		}
	}

	// Oldest first, so the last record is the latest anchor.
	for i, r := range gs.Roots {
		if err := k.putRoot(ctx, r, i == len(gs.Roots)-1); err != nil {
			return err
		}
	}
	if err := k.recordRoot(ctx); err != nil {
		return err
	}

	for _, ts := range gs.Turnstiles {
		if err := k.Turnstiles.Set(ctx, ts.Denom, ts); err != nil {
			return err
		}
	}
	for _, vb := range gs.VaultBalances {
		if !vb.Amount.IsPositive() {
			return fmt.Errorf("vault balance (%s, %s) must be positive", vb.Contract, vb.Denom)
		}
		if err := k.VaultBalances.Set(ctx, collections.Join(vb.Contract, vb.Denom), vb.Amount); err != nil {
			return err
		}
	}
	for _, r := range gs.PendingIbcRefunds {
		if r.Amount.IsNil() || !r.Amount.IsPositive() {
			return fmt.Errorf("pending IBC refund (%s, %s, %d) amount must be positive", r.Port, r.Channel, r.Sequence)
		}
		if err := k.SetPendingIBCRefund(ctx, r); err != nil {
			return err
		}
	}
	return k.AssertInvariants(ctx)
}

// ExportGenesis exports the pool.
func (k Keeper) ExportGenesis(ctx context.Context) (*types.GenesisState, error) {
	var err error
	gs := types.GenesisState{
		VaultBalances:     []types.ContractVaultBalance{},
		PendingIbcRefunds: []types.PendingIBCRefund{},
	}
	if gs.Params, err = k.Params.Get(ctx); err != nil {
		return nil, err
	}
	if err := k.Assets.Walk(ctx, nil, func(denom string, id []byte) (bool, error) {
		gs.Assets = append(gs.Assets, types.Asset{Denom: denom, AssetId: id})
		return false, nil
	}); err != nil {
		return nil, err
	}

	t, err := k.tree(ctx)
	if err != nil {
		return nil, err
	}
	gs.Commitments = make([][]byte, 0, t.Size())
	for i := uint64(0); i < t.Size(); i++ {
		l, err := t.Leaf(i)
		if err != nil {
			return nil, err
		}
		gs.Commitments = append(gs.Commitments, privacy.FieldBytes(l))
	}

	if err := k.Nullifiers.Walk(ctx, nil, func(nf []byte) (bool, error) {
		gs.Nullifiers = append(gs.Nullifiers, nf)
		return false, nil
	}); err != nil {
		return nil, err
	}

	latest, err := k.LatestRoot.Get(ctx)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return nil, err
	}
	var latestRec *types.RootRecord
	if err := k.RootsByTime.Walk(ctx, nil, func(key collections.Pair[int64, []byte]) (bool, error) {
		rec, err := k.Roots.Get(ctx, key.K2())
		if err != nil {
			return true, err
		}
		if bytes.Equal(rec.Root, latest) {
			latestRec = &rec
		} else {
			gs.Roots = append(gs.Roots, rec)
		}
		return false, nil
	}); err != nil {
		return nil, err
	}
	if latestRec != nil {
		gs.Roots = append(gs.Roots, *latestRec)
	}

	if err := k.Turnstiles.Walk(ctx, nil, func(_ string, ts types.Turnstile) (bool, error) {
		gs.Turnstiles = append(gs.Turnstiles, ts)
		return false, nil
	}); err != nil {
		return nil, err
	}
	if err := k.VaultBalances.Walk(ctx, nil, func(key collections.Pair[string, string], val math.Int) (bool, error) {
		gs.VaultBalances = append(gs.VaultBalances, types.ContractVaultBalance{
			Contract: key.K1(),
			Denom:    key.K2(),
			Amount:   val,
		})
		return false, nil
	}); err != nil {
		return nil, err
	}
	if err := k.PendingIBCRefunds.Walk(ctx, nil, func(_ collections.Triple[string, string, uint64], val types.PendingIBCRefund) (bool, error) {
		gs.PendingIbcRefunds = append(gs.PendingIbcRefunds, val)
		return false, nil
	}); err != nil {
		return nil, err
	}
	return &gs, nil
}
