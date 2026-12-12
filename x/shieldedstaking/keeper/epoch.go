package keeper

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/earth-network/earth/x/shieldedstaking/types"

	"github.com/earth-network/earth/internal/safeexec"
)

// The EndBlocker runs after x/gov and before x/staking. It NEVER returns an
// error and never panics out: every piece of work runs in its own cache
// context behind a recover, and a failure is logged, emitted as an event and
// retried later. A halt here would stop the chain over one validator's
// bookkeeping.
//
//  0. slashed: validators slashed this block take their live (post-slash)
//     rate as their epoch rate, and their Groundworks votes re-weigh at it;
//  1. payouts: mint the payouts of records matured in earlier blocks
//     (payouts.go), bounded;
//     mature: records whose SDK unbonding entry completes in this block read
//     the entry's balance now — x/staking's EndBlocker, next, pays and deletes
//     it (so their payouts wait for the next block).
//  2. epoch end, once end_time has passed: per validator withdraw rewards,
//     delegate the queue plus the rewards, undelegate the epoch's private
//     undelegations; compound every active validator's self-bond rewards and
//     commission into its self-bond;
//     re-weigh Groundworks votes; sweep non-ERTH rewards to the community pool.
//  3. forget proposals whose voting has ended (x/gov has tallied them).
//
// Before those it settles any unfinished slash watch, restores sheltered
// unbondings, prunes matured moves, and records the stake tree's root and the
// stake nullifier tree's if the block moved them (a root is an anchor from the
// end of the block that made it; a snapshot takes both from the end of the
// same block).
func (k Keeper) EndBlocker(ctx context.Context) error {
	// Never needed (the BeginBlocker did both), but nothing below may see a
	// slash unsettled or the module's unbondings set aside.
	k.finishSlashWatch(ctx)
	k.restoreSheltered(ctx)
	// Moves whose x/staking entry matured can no longer be slashed; the
	// label window follows the longest unbonding_time seen (moves.go).
	if err := k.guarded(ctx, func(cc context.Context) error {
		if err := k.pruneMoves(cc, 1000); err != nil {
			return err
		}
		return k.noteMaxUnbonding(cc)
	}); err != nil {
		k.failure(ctx, "moves", "", err)
	}
	// The note root and the nullifier root in ONE guarded call (audit 4,
	// L-A): a snapshot pairs the latest of each as of the same block's end
	// (a note in the root is unspent iff its nullifier is not under the nf
	// root). Recorded separately, one could fail and the other not, and a
	// snapshot would pair roots of different blocks.
	if err := k.guarded(ctx, func(cc context.Context) error {
		if err := k.recordStakeRoot(cc); err != nil {
			return err
		}
		return k.recordNfRoot(cc)
	}); err != nil {
		k.failure(ctx, "stake_roots", "", err)
		// A snapshot taken before the next successful recording would pair
		// roots of different blocks. Snapshots take no roots until then
		// (audit 6 C-L4).
		if err := k.RootsStale.Set(ctx, true); err != nil {
			k.failure(ctx, "stake_roots_stale", "", err)
		}
	} else if err := k.RootsStale.Remove(ctx); err != nil {
		k.failure(ctx, "stake_roots_stale", "", err)
	}
	k.reweighSlashed(ctx)
	// Voters whose totals this block's retirement dropped (BeginBlock).
	k.resyncRetired(ctx)
	k.sweepPayouts(ctx)
	k.matureRecords(ctx)
	epoch, err := k.Epoch.Get(ctx)
	if err != nil {
		k.failure(ctx, "epoch", "", err)
	} else if sdk.UnwrapSDKContext(ctx).BlockTime().Unix() >= epoch.EndTime {
		k.endEpoch(ctx, epoch)
	} else if epoch.Number > 0 {
		k.continueSweep(ctx, epoch.Number-1)
	}
	k.sweepSnapshots(ctx)
	k.releaseRetiredEscrows(ctx)
	return nil
}

// guarded runs fn in a cache context, writing it only on success. A panic is
// an error, except out-of-gas: in a tx context that is the gas meter's
// control flow (the tx must fail out of gas, not carry on with the work
// skipped), so safeexec re-panics it. Block hooks run on an infinite meter.
func (k Keeper) guarded(ctx context.Context, fn func(cc context.Context) error) error {
	return safeexec.Cached(sdk.UnwrapSDKContext(ctx), func(cc sdk.Context) error { return fn(cc) })
}

func (k Keeper) failure(ctx context.Context, stage, validator string, err error) {
	k.logger(ctx).Error("private staking: deferred", "stage", stage, "validator", validator, "err", err)
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeEpochFailure,
		sdk.NewAttribute(types.AttributeKeyStage, stage),
		sdk.NewAttribute(types.AttributeKeyValidator, validator),
		sdk.NewAttribute(types.AttributeKeyError, err.Error()),
	))
}

// endEpoch starts (or, if the last one has not finished, goes on with) the
// sweep over the validator books, and starts the next epoch. The epoch
// advances whatever happened to individual validators: what failed stays
// queued.
func (k Keeper) endEpoch(ctx context.Context, epoch types.Epoch) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	sweep := k.sweepState(ctx)
	if !sweep.Active {
		sweep = types.EpochSweep{Active: true}
	}
	k.checkUnbondingFloor(ctx)
	k.resyncBooks(ctx, k.sweepBooks(ctx, sweep, epoch.Number))
	k.compoundSelfBonds(ctx)
	if err := k.guarded(ctx, k.sweepForeignRewards); err != nil {
		k.failure(ctx, "sweep", "", err)
	}
	k.retryEscrowReleases(ctx)
	k.reportInvariants(ctx)

	params, err := k.Params.Get(ctx)
	if err != nil {
		k.failure(ctx, "params", "", err)
		return
	}
	now := sdkCtx.BlockTime().Unix()
	next := types.Epoch{Number: epoch.Number + 1, StartTime: now, EndTime: now + int64(params.EpochSeconds)}
	if err := k.Epoch.Set(ctx, next); err != nil {
		k.failure(ctx, "epoch", "", err)
		return
	}
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(types.EventTypeEpoch,
		sdk.NewAttribute(types.AttributeKeyEpoch, strconv.FormatUint(epoch.Number, 10)),
	))
}

// checkUnbondingFloor re-checks, at each epoch end, the floor genesis and
// MsgUpdateParams enforce (checkUnbondingEntries): x/staking's governance may
// have changed unbonding_time or max_entries since. A violation is reported,
// never fatal: processValidator defers an undelegation that would not fit.
func (k Keeper) checkUnbondingFloor(ctx context.Context) {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return
	}
	if err := k.checkUnbondingEntries(ctx, params); err != nil {
		k.failure(ctx, "unbonding_floor", "", err)
	}
}

func (k Keeper) sweepState(ctx context.Context) types.EpochSweep {
	sweep, err := k.EpochSweep.Get(ctx)
	if err != nil {
		return types.EpochSweep{}
	}
	return sweep
}

// continueSweep goes on with an epoch-end sweep in a block after the epoch
// end.
func (k Keeper) continueSweep(ctx context.Context, maxEpoch uint64) {
	sweep := k.sweepState(ctx)
	if !sweep.Active {
		return
	}
	k.resyncBooks(ctx, k.sweepBooks(ctx, sweep, maxEpoch))
}

// resyncBooks re-files the Groundworks voter of each book the sweep just
// processed (at the epoch rate processValidator set), for those with
// Groundworks votes. The voters re-weigh with the bounded sweep, EpochValidatorLimit
// a block, never in one walk over every validator at the epoch end: until
// its book's turn, a validator's voter keeps the previous epoch's rate.
func (k Keeper) resyncBooks(ctx context.Context, vals []string) {
	for _, v := range vals {
		if _, err := k.GwEpoch.Get(ctx, v); err == nil {
			k.resyncValidatorVoter(ctx, v)
		}
	}
}

// sweepBooks processes up to EpochValidatorLimit books after sweep's cursor,
// in key order, settling their unbond records of epochs up to maxEpoch, and
// records how far it got: the sweep ends when it reaches the last book.
// Books the cap leaves out are processed in the next blocks, so none waits
// on how its key sorts (audit F1). Returns the books processed.
func (k Keeper) sweepBooks(ctx context.Context, sweep types.EpochSweep, maxEpoch uint64) []string {
	var rng collections.Ranger[string]
	if sweep.Cursor != "" {
		rng = new(collections.Range[string]).StartExclusive(sweep.Cursor)
	}
	var vals []string
	if err := k.guarded(ctx, func(cc context.Context) error {
		return k.Validators.Walk(cc, rng, func(v string, _ types.ValidatorState) (bool, error) {
			vals = append(vals, v)
			return len(vals) >= types.EpochValidatorLimit, nil
		})
	}); err != nil {
		k.failure(ctx, "sweep_walk", sweep.Cursor, err)
		return nil
	}
	for _, v := range vals {
		// Stake vintages retired by now leave the book first, into the
		// records processValidator undelegates (vintages.go), in one guarded
		// unit: a booking is committed only with the undelegation that takes
		// its value out of the bond (audit 2, L1). If either fails, the
		// booking rolls back and the vintage stays in the book, earning for
		// its own holders, until the next epoch end retries it; the book's
		// other records still go out, in processValidator alone.
		stage := "retire_vintage"
		err := k.guarded(ctx, func(cc context.Context) error {
			if err := k.retireDue(cc, v, maxEpoch); err != nil {
				return err
			}
			stage = "validator"
			return k.processValidator(cc, v, maxEpoch)
		})
		if err == nil {
			continue
		}
		perr := k.guarded(ctx, func(cc context.Context) error { return k.processValidator(cc, v, maxEpoch) })
		if stage == "retire_vintage" || perr == nil {
			// The booking failed, or failed only together with the
			// undelegation: it alone is deferred. (If processValidator
			// fails alone too, its "validator" failure covers the book.)
			k.failure(ctx, "retire_vintage", v, err)
		}
		if perr != nil {
			k.failure(ctx, "validator", v, perr)
		}
	}
	if len(vals) < types.EpochValidatorLimit {
		sweep = types.EpochSweep{}
	} else {
		sweep.Cursor = vals[len(vals)-1]
	}
	if err := k.EpochSweep.Set(ctx, sweep); err != nil {
		k.failure(ctx, "sweep_cursor", "", err)
	}
	return vals
}

// reportInvariants runs AssertInvariants at the epoch end, bounded (skipped,
// with an event, past InvariantBookLimit books, unbond records, Groundworks votes,
// validators (counted by their reward escrows, twice: invariant 5 walks
// both), moves and redelegation entries) and
// guarded: it reports a broken invariant or a panic, it never halts EndBlock.
func (k Keeper) reportInvariants(ctx context.Context) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	n := 0
	_ = k.Validators.Walk(ctx, nil, func(string, types.ValidatorState) (bool, error) {
		n++
		return n > types.InvariantBookLimit, nil
	})
	if n <= types.InvariantBookLimit {
		_ = k.UnbondRecords.Walk(ctx, nil, func(collections.Pair[string, uint64], types.UnbondRecord) (bool, error) {
			n++
			return n > types.InvariantBookLimit, nil
		})
	}
	if n <= types.InvariantBookLimit {
		// Payouts are walked twice (invariant 8).
		_ = k.UnbondPayouts.Walk(ctx, nil, func(uint64, types.UnbondPayout) (bool, error) {
			n += 2
			return n > types.InvariantBookLimit, nil
		})
	}
	if n <= types.InvariantBookLimit {
		// Groundworks votes are uncapped: the walks over them count against
		// the same bound.
		_ = k.GwVotes.Walk(ctx, nil, func(uint64, types.GroundworksVote) (bool, error) {
			n++
			return n > types.InvariantBookLimit, nil
		})
	}
	if n <= types.InvariantBookLimit {
		// Invariant 5 walks every x/staking validator and every reward
		// escrow (one per validator; validators are permissionless): the
		// escrows count against the same bound, standing in for both.
		_ = k.RewardEscrows.Walk(ctx, nil, func(_, _ []byte) (bool, error) {
			n += 2
			return n > types.InvariantBookLimit, nil
		})
	}
	if n <= types.InvariantBookLimit {
		// Invariants 9 and 10 decode each redelegation once and walk its
		// entries and their moves: every move counts (up to
		// MaxEntryHeightsPerPair entries a record), and the moves once more
		// (invariant 10 walks them all; audit 7, A7-L1).
		_ = k.Moves.Walk(ctx, nil, func([]byte, types.Move) (bool, error) {
			n += 2
			return n > types.InvariantBookLimit, nil
		})
	}
	if n <= types.InvariantBookLimit {
		_ = k.staking.IterateRedelegations(ctx, func(_ int64, r stakingtypes.Redelegation) bool {
			n += 1 + len(r.Entries)
			return n > types.InvariantBookLimit
		})
	}
	if n > types.InvariantBookLimit {
		sdkCtx.EventManager().EmitEvent(sdk.NewEvent(types.EventTypeInvariant,
			sdk.NewAttribute(types.AttributeKeyError, "skipped: too many books, unbond records and groundworks votes for one block")))
		return
	}
	err := func() (err error) {
		cc, _ := sdkCtx.CacheContext() // read only: never written
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("panic: %v", r)
			}
		}()
		return k.AssertInvariants(cc)
	}()
	if err != nil {
		k.logger(ctx).Error("private staking invariant broken", "err", err)
		sdkCtx.EventManager().EmitEvent(sdk.NewEvent(types.EventTypeInvariant, sdk.NewAttribute(types.AttributeKeyError, err.Error())))
	}
}

// processValidator is one validator's epoch end: its unbond records of
// epochs up to maxEpoch (the epoch that ended; a record of the epoch under
// way stays PENDING, Undelegate is still adding to it).
//
// Accounting is by balance deltas: x/distribution pays the module's rewards
// as a side effect of every delegation change (its
// BeforeDelegationSharesModified hook), not only on the explicit withdraw.
// Whatever arrives beyond the withdraw is v's reward too and joins v's queue
// for the next epoch.
//
// A book left with no derth (S_v == 0) and no later records owns nothing it
// backs: the module's whole delegation goes out with its last records (the
// rewards accrued since their derth was credited are theirs: their stake
// earned them), or, with no records at all, into an orphan record whose
// payout goes to the community pool; and what is queued is sent to the
// community pool. So the next delegator to v never buys backing nobody owns
// (audit F5), and the book empties and is removed.
func (k Keeper) processValidator(ctx context.Context, valoper string, maxEpoch uint64) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	vs, err := k.ValidatorState(ctx, valoper)
	if err != nil {
		return err
	}
	val, err := k.valAddr(valoper)
	if err != nil {
		return err
	}
	if err := k.sweepOrphanRecords(ctx, valoper); err != nil {
		return err
	}
	balance := func() math.Int { return k.bank.GetBalance(ctx, k.modAddr, types.BondDenom).Amount }

	bal0 := balance()
	_, del, _, found, err := k.delegation(ctx, val)
	if err != nil {
		return err
	}
	if found && del.Shares.IsPositive() {
		if _, err := k.distr.WithdrawDelegationRewards(ctx, k.modAddr, val); err != nil {
			return err
		}
	}
	bal1 := balance()
	rewards := bal1.Sub(bal0)
	queue := vs.PendingDelegation.Add(rewards)

	// Delegate the queue, unless the validator cannot take it: gone, or
	// slashed to nothing. Jailed and tombstoned validators still take the
	// queue: the msgs that filled it were checked when they were sent, and the
	// derth they credited is backed by it either way.
	delegated := math.ZeroInt()
	if v2, err := k.staking.GetValidator(ctx, val); err == nil && queue.IsPositive() &&
		v2.Tokens.IsPositive() && !v2.InvalidExRate() {
		if _, err := k.staking.Delegate(ctx, k.modAddr, queue, stakingtypes.Unbonded, v2, true); err != nil {
			return err
		}
		delegated = queue
	} else if err != nil && !errors.Is(err, stakingtypes.ErrNoValidatorFound) {
		return err
	}

	// Undelegate the ended epochs' undelegations (and any a failed epoch left).
	records, err := k.pendingRecordsUpTo(ctx, valoper, maxEpoch)
	if err != nil {
		return err
	}
	all, err := k.pendingRecords(ctx, valoper)
	if err != nil {
		return err
	}
	// settling: nobody holds derth/v and every pending record is in this
	// batch, so nothing left at v is owed to anyone but these records.
	settling := !vs.DerthSupply.IsPositive() && len(all) == len(records)
	target := math.ZeroInt()
	for _, r := range records {
		target = target.Add(r.Target)
	}
	fromQueue := math.ZeroInt()
	// x/staking refuses an undelegation past max_entries entries for one
	// (delegator, validator); governance can lower max_entries or raise
	// unbonding_time after the floor was checked (checkUnbondingEntries).
	// Rather than fail the whole book every block, the undelegation waits:
	// its records stay PENDING for the next epoch end, everything else here
	// goes ahead.
	if len(records) > 0 || settling {
		full, err := k.unbondingEntriesFull(ctx, val)
		if err != nil {
			return err
		}
		if full {
			sdkCtx.EventManager().EmitEvent(sdk.NewEvent(types.EventTypeUnbondingDeferred,
				sdk.NewAttribute(types.AttributeKeyValidator, valoper),
				sdk.NewAttribute(types.AttributeKeyAmount, target.String()),
			))
			records, target, settling = nil, math.ZeroInt(), false
		}
	}
	if len(records) > 0 || settling {
		tokens, _, _, found, err := k.delegation(ctx, val)
		if err != nil {
			return err
		}
		switch {
		case found && tokens.IsPositive() && (settling || target.IsPositive()):
			var shares math.LegacyDec
			if settling {
				d, err := k.staking.GetDelegation(ctx, k.modAddr, val)
				if err != nil {
					return err
				}
				shares = d.Shares
			} else if shares, err = k.staking.ValidateUnbondAmount(ctx, k.modAddr, val, math.MinInt(target, tokens)); err != nil {
				return err
			}
			if len(records) == 0 {
				if err := k.orphanUnbonding(ctx, valoper, maxEpoch, val, shares); err != nil {
					return err
				}
				break
			}
			completion, returned, err := k.staking.Undelegate(ctx, k.modAddr, val, shares)
			if err != nil {
				return err
			}
			if err := k.startUnbonding(ctx, records, returned, sdkCtx.BlockHeight(), completion); err != nil {
				return err
			}
		case len(records) > 0:
			// Nothing bonded to undelegate from (the validator is gone or
			// slashed to nothing), or nothing to undelegate (a slash took
			// the records' whole target): pay what the queue holds, now.
			fromQueue = math.MinInt(target, queue.Sub(delegated))
			if err := k.matureFromQueue(ctx, records, fromQueue); err != nil {
				return err
			}
		}
	}

	bal2 := balance()
	late := bal2.Sub(bal1.Sub(delegated)) // rewards paid by the delegation changes
	vs.PendingDelegation = queue.Sub(delegated).Add(late).Sub(fromQueue)
	vs.PendingUndelegation = vs.PendingUndelegation.Sub(target)
	if vs.PendingUndelegation.IsNegative() {
		vs.PendingUndelegation = math.ZeroInt()
	}
	if settling && vs.PendingDelegation.IsPositive() {
		// Owned by nobody: no derth, no record left to pay.
		if err := k.distr.FundCommunityPool(ctx, sdk.NewCoins(sdk.NewCoin(types.BondDenom, vs.PendingDelegation)), k.modAddr); err != nil {
			return err
		}
		sdkCtx.EventManager().EmitEvent(sdk.NewEvent(types.EventTypeOrphan,
			sdk.NewAttribute(types.AttributeKeyValidator, valoper),
			sdk.NewAttribute(types.AttributeKeyAmount, vs.PendingDelegation.String()),
		))
		vs.PendingDelegation = math.ZeroInt()
	}
	// Stored before Backing reads it: the delegation already includes the
	// queue just delegated and excludes the target just undelegated, so the
	// stored pre-epoch P_v and U_v would count both twice (the epoch rate
	// 1.914 against a true 1.565 at earth-1's epoch end at height 50679,
	// the 86,000 ERTH queue over again).
	if err := k.Validators.Set(ctx, valoper, vs); err != nil {
		return err
	}
	// If the current UTC month has no stake yet and rate >= 10, bump book scale
	// cleanly at epoch end so the new month stays in [1, 10).
	if err := k.maybeBumpScale(ctx, valoper, k.currentVintage(ctx)); err != nil {
		return err
	}
	vs, err = k.ValidatorState(ctx, valoper)
	if err != nil {
		return err
	}
	b, s, err := k.Backing(ctx, valoper)
	if err != nil {
		return err
	}
	vs.EpochRate = rateOf(b, s)
	if err := k.Validators.Set(ctx, valoper, vs); err != nil {
		return err
	}
	orphans, err := k.hasOrphanRecords(ctx, valoper)
	if err != nil {
		return err
	}
	if !s.IsPositive() && vs.PendingDelegation.IsZero() && vs.PendingUndelegation.IsZero() && !b.IsPositive() &&
		len(all) == len(records) && !orphans {
		// Flush any pending governance snapshot supply checkpoint before
		// deleting the book so active proposals retain SupplyAtBlockStart.
		if err := k.checkpointSupply(ctx, &vs); err != nil {
			return err
		}
		// Nothing left to account for at v (an orphan record keeps the book
		// until its payout is swept).
		if err := k.VintageScales.Clear(ctx, collections.NewPrefixedPairRange[string, uint32](valoper)); err != nil {
			return err
		}
		if err := k.Validators.Remove(ctx, valoper); err != nil {
			return err
		}
	}
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(types.EventTypeEpochValidator,
		sdk.NewAttribute(types.AttributeKeyValidator, valoper),
		sdk.NewAttribute(types.AttributeKeyRewards, rewards.Add(late).String()),
		sdk.NewAttribute(types.AttributeKeyDelegated, delegated.String()),
		sdk.NewAttribute(types.AttributeKeyUndelegated, target.String()),
		sdk.NewAttribute(types.AttributeKeyRate, vs.EpochRate.String()),
		sdk.NewAttribute(types.AttributeKeySupply, s.String()),
	))
	return nil
}
