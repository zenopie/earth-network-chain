package types

import (
	"bytes"
	"fmt"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/bech32"

	"github.com/earth-network/earth/zk/merkle"
	"github.com/earth-network/earth/zk/privacy"
)

// DefaultAssets are the denoms admitted at genesis: ERTH (also the fee asset)
// and ANML (which exists only here).
func DefaultAssets() []Asset {
	return []Asset{NewAsset(FeeDenom), NewAsset(AnmlDenom)}
}

// NewAsset derives denom's registry entry.
func NewAsset(denom string) Asset {
	return Asset{Denom: denom, AssetId: privacy.FieldBytes(privacy.AssetID(denom))}
}

// DefaultGenesis returns the default genesis state: an empty pool admitting
// uerth and uanml.
func DefaultGenesis() *GenesisState {
	return &GenesisState{
		Params: DefaultParams(),
		Assets: DefaultAssets(),
	}
}

// Validate performs basic genesis state validation returning an error upon any
// failure.
func (gs GenesisState) Validate() error {
	if err := gs.Params.Validate(); err != nil {
		return err
	}
	denoms := map[string]bool{}
	for _, a := range gs.Assets {
		if err := sdk.ValidateDenom(a.Denom); err != nil {
			return fmt.Errorf("asset %q: %w", a.Denom, err)
		}
		if denoms[a.Denom] {
			return fmt.Errorf("duplicate asset %q", a.Denom)
		}
		denoms[a.Denom] = true
		if !bytes.Equal(a.AssetId, NewAsset(a.Denom).AssetId) {
			return fmt.Errorf("asset %q: asset_id is not AssetID(denom)", a.Denom)
		}
	}
	if !denoms[FeeDenom] {
		return fmt.Errorf("the fee asset %s must be admitted", FeeDenom)
	}
	if uint64(len(gs.Commitments)) > merkle.Capacity {
		return fmt.Errorf("%d commitments exceed the tree's capacity", len(gs.Commitments))
	}
	for i, cm := range gs.Commitments {
		if _, err := privacy.FieldFromBytes(cm); err != nil {
			return fmt.Errorf("commitment %d: %w", i, err)
		}
	}
	seen := map[string]bool{}
	for i, nf := range gs.Nullifiers {
		if _, err := privacy.FieldFromBytes(nf); err != nil {
			return fmt.Errorf("nullifier %d: %w", i, err)
		}
		if seen[string(nf)] {
			return fmt.Errorf("duplicate nullifier %X", nf)
		}
		seen[string(nf)] = true
	}
	roots := map[string]bool{}
	for i, r := range gs.Roots {
		if _, err := privacy.FieldFromBytes(r.Root); err != nil {
			return fmt.Errorf("root %d: %w", i, err)
		}
		if roots[string(r.Root)] {
			return fmt.Errorf("duplicate root %X", r.Root)
		}
		roots[string(r.Root)] = true
		if r.TreeSize > uint64(len(gs.Commitments)) {
			return fmt.Errorf("root %d claims tree_size %d beyond the %d commitments", i, r.TreeSize, len(gs.Commitments))
		}
	}
	turn := map[string]bool{}
	for _, t := range gs.Turnstiles {
		if !denoms[t.Denom] {
			return fmt.Errorf("turnstile for unadmitted denom %q", t.Denom)
		}
		if turn[t.Denom] {
			return fmt.Errorf("duplicate turnstile %q", t.Denom)
		}
		turn[t.Denom] = true
		if t.In.IsNil() || t.Out.IsNil() || t.Out.IsNegative() || t.In.LT(t.Out) {
			return fmt.Errorf("turnstile %q: need 0 <= out <= in", t.Denom)
		}
	}
	vaultSeen := map[string]bool{}
	wantPrefix := sdk.GetConfig().GetBech32AccountAddrPrefix()
	for i, vb := range gs.VaultBalances {
		if vb.Contract == "" || len(vb.Contract) > 128 {
			return fmt.Errorf("vault_balances[%d]: invalid contract %q", i, vb.Contract)
		}
		hrp, bz, err := bech32.DecodeAndConvert(vb.Contract)
		if err != nil {
			return fmt.Errorf("vault_balances[%d]: invalid contract %q: %w", i, vb.Contract, err)
		}
		if hrp != wantPrefix {
			return fmt.Errorf("vault_balances[%d]: contract %q prefix %q, want %q", i, vb.Contract, hrp, wantPrefix)
		}
		if len(bz) != 20 && len(bz) != 32 {
			return fmt.Errorf("vault_balances[%d]: contract %q has %d-byte address", i, vb.Contract, len(bz))
		}
		canon, err := bech32.ConvertAndEncode(hrp, bz)
		if err != nil || canon != vb.Contract {
			return fmt.Errorf("vault_balances[%d]: contract %q is not canonical bech32", i, vb.Contract)
		}
		if err := sdk.ValidateDenom(vb.Denom); err != nil {
			return fmt.Errorf("vault_balances[%d]: invalid denom %q: %w", i, vb.Denom, err)
		}
		if vb.Amount.IsNil() || !vb.Amount.IsPositive() {
			return fmt.Errorf("vault_balances[%d]: amount for (%s, %s) must be positive", i, vb.Contract, vb.Denom)
		}
		key := vb.Contract + "\x00" + vb.Denom
		if vaultSeen[key] {
			return fmt.Errorf("vault_balances[%d]: duplicate entry for (%s, %s)", i, vb.Contract, vb.Denom)
		}
		vaultSeen[key] = true
	}
	ibcSeen := map[string]bool{}
	for i, r := range gs.PendingIbcRefunds {
		if r.Port != "transfer" || r.Channel == "" || len(r.Channel) > 128 || r.Sequence == 0 {
			return fmt.Errorf("pending_ibc_refunds[%d]: port must be %q, channel 1..128 bytes, and sequence positive", i, "transfer")
		}
		if err := sdk.ValidateDenom(r.Denom); err != nil {
			return fmt.Errorf("pending_ibc_refunds[%d]: invalid denom %q: %w", i, r.Denom, err)
		}
		if !denoms[r.Denom] {
			return fmt.Errorf("pending_ibc_refunds[%d]: unadmitted denom %q", i, r.Denom)
		}
		if r.Amount.IsNil() || !r.Amount.IsPositive() {
			return fmt.Errorf("pending_ibc_refunds[%d]: amount must be positive", i)
		}
		if _, err := SplitNoteValues(r.Amount); err != nil {
			return fmt.Errorf("pending_ibc_refunds[%d]: invalid refund amount %s: %w", i, r.Amount, err)
		}
		if _, err := privacy.FieldFromBytes(r.RefundPc); err != nil {
			return fmt.Errorf("pending_ibc_refunds[%d]: invalid refund_pc: %w", i, err)
		}
		if err := CheckBlindCiphertext("refund_ciphertext", r.RefundCiphertext); err != nil {
			return fmt.Errorf("pending_ibc_refunds[%d]: %w", i, err)
		}
		key := fmt.Sprintf("%s\x00%s\x00%d", r.Port, r.Channel, r.Sequence)
		if ibcSeen[key] {
			return fmt.Errorf("pending_ibc_refunds[%d]: duplicate entry for (%s, %s, %d)", i, r.Port, r.Channel, r.Sequence)
		}
		ibcSeen[key] = true
	}
	return nil
}

// Held is what the turnstile says the pool holds: in - out.
func (t Turnstile) Held() math.Int { return t.In.Sub(t.Out) }
