package keeper

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govkeeper "github.com/cosmos/cosmos-sdk/x/gov/keeper"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	v1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/earth-network/earth/x/shieldedstaking/types"

	storetypes "cosmossdk.io/store/types"
)

// Stake votes.
//
// When a proposal enters voting this module snapshots the stake tree's latest
// root and the stake nullifier tree's (both as of the end of the last block
// that changed them) and, lazily, per validator, the derth supply. A
// derth/v stake note that was in the tree then and unspent then votes WITHOUT
// being spent: MsgStakeVote's vote proof (circuits/vote) shows up to two
// notes of one owner under the snapshot's note root, each one's spend
// nullifier absent from the snapshot's nullifier tree (a low leaf), and
// publishes ONE weight (at most their sum) and each note's vote nullifier
// H(TAG_VNF, nk, rho, position, proposal), which the chain refuses a second
// time on that proposal (UsedVoteNullifiers). The note stays where it is:
// it votes on every other open proposal with another vote nullifier and is
// spent as usual. Votes reveal no spend nullifier, so they are linked neither
// to each other nor to the note's later spend (only by their public weight
// and validator). A note minted after the snapshot (including a spend's
// outputs) is not under its note root; a note spent before it cannot prove
// its nullifier absent; a note spent after it still votes, and its outputs
// do not, so every unit of derth at the snapshot votes at most once per
// proposal. The weight is public; the voter is not.
//
// The tally (StakeTally, x/gov's custom tally function) turns each validator's
// privately voted derth into a fraction of the module's CURRENT shares at v:
// shares_voted = module_shares_v x derth_voted / supply_v(snapshot), capped at
// module_shares_v. In current shares, so a slash or undelegation during the
// vote shrinks private votes with the stake behind them and the total never
// exceeds bonded stake. Those shares are deducted from v, which (as in the
// SDK's default tally) then votes whatever was not deducted: its self-bond,
// the module's un-voted derth, and any delegator that did not vote.
//
// A vote outlives the stake that cast it (audit F6, by design): a note may be
// undelegated after it voted (or after the snapshot, and then vote); the
// vote still counts. The
// chain cannot tell which derth left (the notes are private), so it counts
// a vote as a fraction of the validator's snapshot supply applied to the
// module's current shares: undelegations during the vote shrink every
// private vote at v pro rata (voters' and non-voters' alike), never the
// total past the module's bonded stake at v. A voter that exits therefore
// keeps a diluted voice until the proposal ends, as in a snapshot-weighted
// vote. Tracking each voted note to its exit would mean linking the vote to
// later spends, which the privacy model forbids.

func zeroTally() types.VoteTally {
	z := math.LegacyZeroDec()
	return types.VoteTally{Yes: z, Abstain: z, No: z, NoWithVeto: z}
}

// addToTally adds (sign=+1) or removes (sign=-1) a vote's derth.
func addToTally(t *types.VoteTally, v types.StakeVote, sign int64) {
	d := math.LegacyNewDecFromInt(v.Derth).MulInt64(sign)
	for _, o := range v.Options {
		w, _ := math.LegacyNewDecFromStr(o.Weight)
		x := d.Mul(w)
		switch o.Option {
		case v1.OptionYes:
			t.Yes = t.Yes.Add(x)
		case v1.OptionAbstain:
			t.Abstain = t.Abstain.Add(x)
		case v1.OptionNo:
			t.No = t.No.Add(x)
		case v1.OptionNoWithVeto:
			t.NoWithVeto = t.NoWithVeto.Add(x)
		}
	}
}

func (k Keeper) tally(ctx context.Context, proposalID uint64, valoper string) (types.VoteTally, error) {
	t, err := k.Tallies.Get(ctx, collections.Join(proposalID, valoper))
	if errors.Is(err, collections.ErrNotFound) {
		return zeroTally(), nil
	}
	return t, err
}

// putVote records v, replacing an earlier vote under the same key.
func (k Keeper) putVote(ctx context.Context, v types.StakeVote) error {
	key := collections.Join(v.ProposalId, v.Key)
	if old, err := k.Votes.Get(ctx, key); err == nil {
		t, err := k.tally(ctx, old.ProposalId, old.Validator)
		if err != nil {
			return err
		}
		addToTally(&t, old, -1)
		if err := k.Tallies.Set(ctx, collections.Join(old.ProposalId, old.Validator), t); err != nil {
			return err
		}
	} else if !errors.Is(err, collections.ErrNotFound) {
		return err
	}
	t, err := k.tally(ctx, v.ProposalId, v.Validator)
	if err != nil {
		return err
	}
	addToTally(&t, v, 1)
	if err := k.Tallies.Set(ctx, collections.Join(v.ProposalId, v.Validator), t); err != nil {
		return err
	}
	if err := k.Votes.Set(ctx, key, v); err != nil {
		return err
	}
	for _, vnf := range v.VoteNullifiers {
		if err := k.UsedVoteNullifiers.Set(ctx, collections.Join(v.ProposalId, vnf)); err != nil {
			return err
		}
	}
	attrs := []sdk.Attribute{
		sdk.NewAttribute(types.AttributeKeyProposal, strconv.FormatUint(v.ProposalId, 10)),
		sdk.NewAttribute(types.AttributeKeyValidator, v.Validator),
		sdk.NewAttribute(types.AttributeKeyDerth, v.Derth.String()),
		sdk.NewAttribute(types.AttributeKeyOptions, v1.WeightedVoteOptions(v.Options).String()),
	}
	hs := make([]string, len(v.VoteNullifiers))
	for i, vnf := range v.VoteNullifiers {
		hs[i] = hex.EncodeToString(vnf)
	}
	attrs = append(attrs, sdk.NewAttribute(types.AttributeKeyVoteNFs, strings.Join(hs, ",")))
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeStakeVote, attrs...))
	return nil
}

// StakeTally is x/gov's CalculateVoteResultsAndVotingPowerFn for this chain:
// the SDK default's transparent tally plus private stake votes. It writes
// nothing of its own (x/gov's TallyResult query calls it); like the default
// it removes the proposal's transparent votes, which x/gov relies on.
func (k Keeper) StakeTally() govkeeper.CalculateVoteResultsAndVotingPowerFn {
	return func(ctx context.Context, gk govkeeper.Keeper, proposal v1.Proposal, validators map[string]v1.ValidatorGovInfo,
	) (total math.LegacyDec, results map[v1.VoteOption]math.LegacyDec, err error) {
		// x/gov's EndBlocker returns this function's error, and a panic in
		// it (Backing's or the supply maths on corrupt state) escapes the
		// EndBlocker: either is a chain halt. Instead the tally fails safe
		// (audit 4): an empty result, which no proposal passes (no voting
		// power: below quorum, and all-abstain fails regardless).
		defer func() {
			if r := recover(); r != nil {
				if _, oog := r.(storetypes.ErrorOutOfGas); oog {
					panic(r)
				}
				err = fmt.Errorf("panic: %v", r)
			}
			if err != nil {
				k.failure(ctx, "stake_tally", strconv.FormatUint(proposal.Id, 10), err)
				total, results, err = math.LegacyZeroDec(), emptyResults(), nil
			}
		}()
		return k.stakeTally(ctx, gk, proposal, validators)
	}
}

func emptyResults() map[v1.VoteOption]math.LegacyDec {
	return map[v1.VoteOption]math.LegacyDec{
		v1.OptionYes: math.LegacyZeroDec(), v1.OptionAbstain: math.LegacyZeroDec(),
		v1.OptionNo: math.LegacyZeroDec(), v1.OptionNoWithVeto: math.LegacyZeroDec(),
	}
}

func (k Keeper) stakeTally(ctx context.Context, gk govkeeper.Keeper, proposal v1.Proposal, validators map[string]v1.ValidatorGovInfo,
) (math.LegacyDec, map[v1.VoteOption]math.LegacyDec, error) {
	total := math.LegacyZeroDec()
	results := emptyResults()
	// add counts power once toward the total and split across options,
	// exactly as the default does.
	add := func(power math.LegacyDec, opts []weighted) {
		for _, o := range opts {
			results[o.opt] = results[o.opt].Add(power.Mul(o.w))
		}
		total = total.Add(power)
	}

	// 1. Transparent votes: validators' own and any other delegator's.
	if err := k.transparentTally(ctx, gk, proposal, validators, add); err != nil {
		return math.LegacyDec{}, nil, err
	}

	// 2. Private votes, per validator.
	if err := k.privateTally(ctx, proposal.Id, validators, add); err != nil {
		return math.LegacyDec{}, nil, err
	}

	// 3. Validators vote what was not deducted (inheritance).
	for _, val := range validators {
		if len(val.Vote) == 0 || val.DelegatorShares.IsZero() {
			continue
		}
		power := val.DelegatorShares.Sub(val.DelegatorDeductions).MulInt(val.BondedTokens).Quo(val.DelegatorShares)
		add(power, weightsOf(val.Vote))
	}
	return total, results, nil
}

func (k Keeper) privateTally(ctx context.Context, proposalID uint64, validators map[string]v1.ValidatorGovInfo,
	add func(math.LegacyDec, []weighted),
) error {
	snap, err := k.Snapshots.Get(ctx, proposalID)
	if errors.Is(err, collections.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	return k.Tallies.Walk(ctx, collections.NewPrefixedPairRange[uint64, string](proposalID),
		func(key collections.Pair[uint64, string], t types.VoteTally) (bool, error) {
			valoper := key.K2()
			val, ok := validators[valoper]
			if !ok || val.DelegatorShares.IsZero() {
				return false, nil
			}
			s, snapScale, err := k.snapshotSupplyScaled(ctx, snap, valoper)
			if err != nil {
				return true, err
			}
			if s.IsNil() || !s.IsPositive() {
				return false, nil // not bonded, or no snapshot: no power, as in the default
			}
			valAddr, err := k.valAddr(valoper)
			if err != nil {
				return true, err
			}
			del, err := k.staking.GetDelegation(ctx, k.modAddr, valAddr)
			if errors.Is(err, stakingtypes.ErrNoDelegation) {
				return false, nil
			} else if err != nil {
				return true, err
			}
			voted := t.Yes.Add(t.Abstain).Add(t.No).Add(t.NoWithVeto)
			if !voted.IsPositive() {
				return false, nil
			}
			// Deducted shares: module shares x voted / supply(start), capped at
			// the module's shares and at what v has left to deduct.
			sDec := math.LegacyNewDecFromInt(s)
			ded := del.Shares.Mul(voted).Quo(sDec)
			if ded.GT(del.Shares) {
				ded = del.Shares
			}
			// And at what the voted derth is worth now: voted x rate_now
			// tokens, in v's shares. Stake delegated to v after the snapshot
			// (by holders who did not vote) raises the module's shares; without
			// this cap the snapshot voters' fraction of those shares would take
			// it, when it should follow v's own (inherited) vote.
			b, sNow, err := k.Backing(ctx, valoper)
			if err != nil {
				return true, err
			}
			if sNow.IsPositive() && val.BondedTokens.IsPositive() {
				// voted is denominated in snapScale units while sNow is in
				// curScale (BookScale) units. Rescale voted into curScale units
				// so a BookScale bump during an open proposal never shrinks
				// private stake voting power (CH-H3).
				curScale, err := k.BookScale(ctx, valoper)
				if err != nil {
					return true, err
				}
				votedNow := voted
				if curScale != snapScale {
					if curScale > snapScale && curScale%snapScale == 0 {
						votedNow = voted.MulInt(math.NewIntFromUint64(curScale / snapScale))
					} else {
						votedNow = voted.MulInt(math.NewIntFromUint64(curScale)).QuoInt(math.NewIntFromUint64(snapScale))
					}
				}
				worth := votedNow.MulInt(b).QuoInt(sNow).
					Mul(val.DelegatorShares).QuoInt(val.BondedTokens)
				if ded.GT(worth) {
					ded = worth
				}
			}
			if room := val.DelegatorShares.Sub(val.DelegatorDeductions); ded.GT(room) {
				ded = room
			}
			if !ded.IsPositive() {
				return false, nil
			}
			val.DelegatorDeductions = val.DelegatorDeductions.Add(ded)
			validators[valoper] = val
			power := ded.MulInt(val.BondedTokens).Quo(val.DelegatorShares)
			var split []weighted
			for _, o := range []weighted{
				{v1.OptionYes, t.Yes}, {v1.OptionAbstain, t.Abstain}, {v1.OptionNo, t.No}, {v1.OptionNoWithVeto, t.NoWithVeto},
			} {
				if o.w.IsPositive() {
					split = append(split, weighted{o.opt, o.w.Quo(voted)})
				}
			}
			add(power, split)
			return false, nil
		})
}

// transparentTally is the first pass of x/gov's default tally
// (x/gov/keeper/tally.go, SDK v0.53.6), unchanged in behaviour: a validator's
// own vote is recorded for inheritance, and every voter's delegations are
// deducted from their validators and counted at the voter's option.
func (k Keeper) transparentTally(ctx context.Context, gk govkeeper.Keeper, proposal v1.Proposal,
	validators map[string]v1.ValidatorGovInfo, add func(math.LegacyDec, []weighted),
) error {
	rng := collections.NewPrefixedPairRange[uint64, sdk.AccAddress](proposal.Id)
	var remove []collections.Pair[uint64, sdk.AccAddress]
	err := gk.Votes.Walk(ctx, rng, func(key collections.Pair[uint64, sdk.AccAddress], vote v1.Vote) (bool, error) {
		voter, err := k.addressCodec.StringToBytes(vote.Voter)
		if err != nil {
			return false, err
		}
		valAddrStr, err := k.staking.ValidatorAddressCodec().BytesToString(voter)
		if err != nil {
			return false, err
		}
		if val, ok := validators[valAddrStr]; ok {
			val.Vote = vote.Options
			validators[valAddrStr] = val
		}
		err = k.staking.IterateDelegations(ctx, voter, func(_ int64, d stakingtypes.DelegationI) bool {
			val, ok := validators[d.GetValidatorAddr()]
			if !ok {
				return false
			}
			val.DelegatorDeductions = val.DelegatorDeductions.Add(d.GetShares())
			validators[d.GetValidatorAddr()] = val
			add(d.GetShares().MulInt(val.BondedTokens).Quo(val.DelegatorShares), weightsOf(vote.Options))
			return false
		})
		if err != nil {
			return false, err
		}
		remove = append(remove, key)
		return false, nil
	})
	if err != nil {
		return fmt.Errorf("error while iterating delegations: %w", err)
	}
	for _, key := range remove {
		if err := gk.Votes.Remove(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

type weighted struct {
	opt v1.VoteOption
	w   math.LegacyDec
}

func weightsOf(opts []*v1.WeightedVoteOption) []weighted {
	out := make([]weighted, 0, len(opts))
	for _, o := range opts {
		w, _ := math.LegacyNewDecFromStr(o.Weight)
		out = append(out, weighted{o.Option, w})
	}
	return out
}

// ---- gov hooks --------------------------------------------------------------

// GovHooks snapshots a proposal as it enters voting. x/gov activates voting
// inside AddDeposit and calls AfterProposalDeposit right after, for the
// initial deposit and every later one.
type GovHooks struct{ k Keeper }

var _ govtypes.GovHooks = GovHooks{}

// GovHooks returns the hooks to register with x/gov.
func (k Keeper) GovHooks() GovHooks { return GovHooks{k: k} }

func (h GovHooks) AfterProposalDeposit(ctx context.Context, proposalID uint64, _ sdk.AccAddress) error {
	// Never fail a deposit over the snapshot: a proposal without one simply
	// takes no private votes.
	if err := h.k.guarded(ctx, func(cc context.Context) error { return h.k.snapshotProposal(cc, proposalID) }); err != nil {
		h.k.failure(ctx, "snapshot", "", err)
	}
	return nil
}

func (GovHooks) AfterProposalSubmission(context.Context, uint64) error { return nil }
func (GovHooks) AfterProposalVote(context.Context, uint64, sdk.AccAddress) error {
	return nil
}
func (GovHooks) AfterProposalFailedMinDeposit(context.Context, uint64) error  { return nil }
func (GovHooks) AfterProposalVotingPeriodEnded(context.Context, uint64) error { return nil }
