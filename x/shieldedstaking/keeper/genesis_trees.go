package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/earth-network/earth/x/shieldedstaking/types"
	"github.com/earth-network/earth/zk/privacy"
)

// initStakeTree rebuilds the stake note tree from its leaves, its nullifier
// set and its roots. Every root record, and every snapshot's note root, must
// be the rebuilt tree's root at its tree_size, and no record may be dated
// after genesis (audit 4, G1 / L-B: only the last was checked, so any other
// record or a snapshot could carry a forged anchor). The last record is the
// latest and must be the rebuilt tree's root.
func (k Keeper) initStakeTree(ctx context.Context, gs types.GenesisState) error {
	genesisTime := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
	n := uint64(len(gs.StakeCommitments))
	want := map[uint64][][]byte{} // tree_size -> roots claimed there
	for i, r := range gs.StakeRoots {
		if r.Time > genesisTime || r.SupersededAt > genesisTime {
			return fmt.Errorf("stake root %d: time %d (superseded %d) is after genesis time %d", i, r.Time, r.SupersededAt, genesisTime)
		}
		if last := i == len(gs.StakeRoots)-1; last != (r.SupersededAt == 0) || (!last && r.SupersededAt < r.Time) {
			return fmt.Errorf("stake root %d: superseded_at %d does not fit its place (latest: %t) and time %d", i, r.SupersededAt, last, r.Time)
		}
		if r.TreeSize > n {
			return fmt.Errorf("stake root %d: tree_size %d is past the tree's %d", i, r.TreeSize, n)
		}
		want[r.TreeSize] = append(want[r.TreeSize], r.Root)
	}
	for _, s := range gs.Snapshots {
		if len(s.Root) == 0 {
			continue
		}
		if s.TreeSize > n {
			return fmt.Errorf("snapshot %d: tree_size %d is past the stake tree's %d", s.ProposalId, s.TreeSize, n)
		}
		want[s.TreeSize] = append(want[s.TreeSize], s.Root)
	}
	t, err := k.stakeTree(ctx)
	if err != nil {
		return err
	}
	if t.Size() != 0 {
		return fmt.Errorf("stake tree is not empty at genesis")
	}
	check := func() error {
		roots, ok := want[t.Size()]
		if !ok {
			return nil
		}
		root, err := t.Root()
		if err != nil {
			return err
		}
		for _, r := range roots {
			if !bytes.Equal(r, privacy.FieldBytes(root)) {
				return fmt.Errorf("stake root %X is not the root of the first %d stake commitments", r, t.Size())
			}
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	for i, cm := range gs.StakeCommitments {
		leaf, err := privacy.FieldFromBytes(cm)
		if err != nil {
			return fmt.Errorf("stake commitment %d: %w", i, err)
		}
		if _, err := t.Append(leaf); err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
	}
	if err := k.StakeTreeSize.Set(ctx, t.Size()); err != nil {
		return err
	}
	if err := k.initNfTree(ctx, gs); err != nil {
		return err
	}
	for i, r := range gs.StakeRoots {
		if err := k.putStakeRoot(ctx, r, i == len(gs.StakeRoots)-1); err != nil {
			return err
		}
	}
	if t.Size() == 0 {
		return nil
	}
	root, err := t.Root()
	if err != nil {
		return err
	}
	latest, err := k.StakeLatestRoot.Get(ctx)
	if err != nil {
		return err
	}
	if !bytes.Equal(latest, privacy.FieldBytes(root)) {
		return fmt.Errorf("the stake tree's root %X is not its latest recorded root %X", privacy.FieldBytes(root), latest)
	}
	return nil
}

// initNfTree rebuilds the stake nullifier tree by inserting the nullifiers in
// their exported (insertion) order, and checks every snapshot's nf_root
// against the tree as it stood at the snapshot's nf_size. The rebuilt root is
// the latest recorded one (genesis is the end of a block).
func (k Keeper) initNfTree(ctx context.Context, gs types.GenesisState) error {
	want := map[uint64][][]byte{} // nf_size -> the nf_roots snapshots took there
	for _, s := range gs.Snapshots {
		if len(s.NfRoot) > 0 {
			want[s.NfSize] = append(want[s.NfSize], s.NfRoot)
		}
	}
	t, err := k.nfTree(ctx)
	if err != nil {
		return err
	}
	check := func() error {
		roots, ok := want[t.Size()]
		if !ok {
			return nil
		}
		root, err := t.Root()
		if err != nil {
			return err
		}
		for _, r := range roots {
			if !bytes.Equal(r, privacy.FieldBytes(root)) {
				return fmt.Errorf("a snapshot's stake nullifier root %X is not the tree's at size %d (%X)", r, t.Size(), privacy.FieldBytes(root))
			}
		}
		delete(want, t.Size())
		return nil
	}
	if err := check(); err != nil { // size 0: the empty root
		return err
	}
	for i, nf := range gs.StakeNullifiers {
		v, err := privacy.FieldFromBytes(nf)
		if err != nil {
			return fmt.Errorf("stake nullifier %d: %w", i, err)
		}
		if _, err := t.Insert(v); err != nil {
			return fmt.Errorf("stake nullifier %d: %w", i, err)
		}
		if err := check(); err != nil {
			return err
		}
	}
	if len(want) > 0 {
		return fmt.Errorf("%d snapshot stake nullifier root(s) at sizes the tree never had", len(want))
	}
	if err := k.StakeNfSize.Set(ctx, t.Size()); err != nil {
		return err
	}
	if t.Size() == 0 {
		return nil
	}
	root, err := t.Root()
	if err != nil {
		return err
	}
	if err := k.StakeNfLatestRoot.Set(ctx, privacy.FieldBytes(root)); err != nil {
		return err
	}
	return k.StakeNfLatestSize.Set(ctx, t.Size())
}

// initMoves loads the moves, the slash debt tree (rows re-set in insertion
// order: the same tree) and the longest unbonding_time seen. Every move with
// a cut exposure has its row; a move's indexes are rebuilt.
func (k Keeper) initMoves(ctx context.Context, gs types.GenesisState) error {
	t, err := k.debtTree(ctx)
	if err != nil {
		return err
	}
	if t.Size() != 0 {
		return fmt.Errorf("slash debt tree is not empty at genesis")
	}
	for i, r := range gs.DebtRows {
		key, err := privacy.FieldFromBytes(r.Key)
		if err != nil {
			return fmt.Errorf("debt row %d: %w", i, err)
		}
		if _, err := t.Set(key, r.Retained); err != nil {
			return fmt.Errorf("debt row %d: %w", i, err)
		}
	}
	if err := k.DebtSize.Set(ctx, t.Size()); err != nil {
		return err
	}
	for _, mv := range gs.Moves {
		if _, err := k.valAddr(mv.SrcValidator); err != nil {
			return fmt.Errorf("genesis move: %w", err)
		}
		if _, err := k.valAddr(mv.DstValidator); err != nil {
			return fmt.Errorf("genesis move: %w", err)
		}
		r, err := k.DebtRetained.Get(ctx, mv.Key)
		slashed := err == nil
		if err != nil && !errors.Is(err, collections.ErrNotFound) {
			return err
		}
		if slashed && !mv.Retained.Equal(math.NewIntFromUint64(r)) || !slashed && !mv.Retained.Equal(mv.Credited) {
			return fmt.Errorf("genesis move %X: retained %s does not match its debt row", mv.Key, mv.Retained)
		}
		if err := k.putMove(ctx, mv); err != nil {
			return err
		}
	}
	if gs.MaxUnbondingSeconds > 0 {
		if err := CheckUnbondingTime(time.Duration(gs.MaxUnbondingSeconds) * time.Second); err != nil {
			return fmt.Errorf("genesis max_unbonding_seconds: %w", err)
		}
		if err := k.MaxUnbonding.Set(ctx, gs.MaxUnbondingSeconds); err != nil {
			return err
		}
	}
	if gs.MaxClearBefore > 0 {
		// A proof's clear_before is at most its block time less the label
		// window, and the window is at least MoveTimeSlackSeconds: a value
		// above genesis time less that was never named, and would class
		// in-window moves as late (audit 2, I2). The tighter
		// ClearBefore(genesis time) is not a bound: a window lengthened by
		// governance since the proof leaves ClearBefore(now) below a value
		// legitimately named.
		now := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
		if now <= types.MoveTimeSlackSeconds || gs.MaxClearBefore > uint64(now)-types.MoveTimeSlackSeconds {
			return fmt.Errorf("genesis max_clear_before %d: above genesis time %d less the minimum label window (%ds)",
				gs.MaxClearBefore, now, types.MoveTimeSlackSeconds)
		}
		if err := k.MaxClearBefore.Set(ctx, gs.MaxClearBefore); err != nil {
			return err
		}
	}
	return k.noteMaxUnbonding(ctx)
}
