package keeper

import (
	"context"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"

	allocationtypes "github.com/earth-network/earth/x/allocation/types"
	"github.com/earth-network/earth/x/shieldedstaking/types"
)

// Groundworks votes. A stake note votes in place: a stake proof that creates
// the note may publish its Groundworks tag (circuits/stake gw = H(TAG_GW, nk,
// rho)) and its unexposed amount, and the msg names a split. The chain
// stores a GroundworksVote under the tag; the owner stays unknown. Every
// stake proof publishes its inputs' tags, and the vote stored under each is
// cancelled (applyGroundworks), so a note that is spent stops voting in the
// same block, and a stake msg naming a split re-casts the vote on the note it
// creates. Every unit of derth is in one unspent note, so the live weight
// never exceeds the unspent voted derth. A vote weighs derth x rate_v in the
// Groundworks stream, at the rate of the last epoch end, so every vote of a
// validator moves together once an epoch and not with every block's rewards.
//
// Votes are weighed per validator, not one by one. For each validator v,
// stake vintage m and option o the module keeps T[v][m][o] = sum over the
// live votes of v's vintage m of derth x percent (exact integers: nothing is
// divided until the weight is taken), adjusted by each cast and cancel in
// O(options). All of v's votes are one Groundworks voter
// (types.ValidatorVoterKey) with an absolute weight on each option,
// trunc(rate_v x sum over v's live vintages m of T[v][m][o] x (book_scale / scale_m) / 100)
// (allocation.SetWeightedVoter). An epoch end, a slash or a vintage's
// retirement re-files one voter per validator: the work grows with
// validators (and their 13 live vintages), never with votes, so votes need
// no cap.
//
// A note's exposure (derth a move brought in, labelled: a slash of the
// move's source may still cut it until the move's window closes) votes too,
// pending: stored beside the vote with the move's key and time and not
// counted, then added to the vote's derth once the window closes, at what
// the slash debt tree says it is worth (matureVotes, BeginBlock). Lane A's
// is published by the proof (pending_key/time/exposed, the kept label's), the
// credit lane's is the credit itself (the msg's move). No re-vote is needed
// for moved stake to count.
//
// A vote has no lease of its own (v1.3.0): it lives with its note's stake
// vintage. When the vintage retires (vintages.go) its totals are dropped and
// the voter re-filed, and the vote's record is deleted by the note's
// withdrawal or by the dead-vote sweep. A check-in re-casts it in the
// current vintage. A vote at a jailed or unbonded validator keeps its weight
// meanwhile (audit C-8, decided).
//
// A governance reset of the stream (ResetAllocations) bumps its epoch. A
// vote counts only in the epoch it was cast in (split_epoch), and a
// validator's totals only in the epoch recorded for them (GwEpoch): after a
// reset both are stale, treated as zero, and the owner votes again (a
// restake of the note onto itself with its split), as any voter does.

// setVote stores v, keeping its pending exposure in the maturity queue and
// its tag and vintage indexed.
func (k Keeper) setVote(ctx context.Context, v types.GroundworksVote) error {
	if err := k.unqueueVote(ctx, v.Id); err != nil {
		return err
	}
	if err := k.GwVotesByVintage.Set(ctx, collections.Join3(v.Vintage, v.Validator, v.Id)); err != nil {
		return err
	}
	if hasPending(v) {
		if err := k.GwMatures.Set(ctx, collections.Join(v.MaturesAt, v.Id)); err != nil {
			return err
		}
	}
	if err := k.GwVotesByTag.Set(ctx, v.Tag, v.Id); err != nil {
		return err
	}
	v.Weight = math.ZeroInt() // not stored: withLiveWeight
	return k.GwVotes.Set(ctx, v.Id, v)
}

// removeVote deletes vote v, its queue entries and its tag.
func (k Keeper) removeVote(ctx context.Context, v types.GroundworksVote) error {
	if err := k.unqueueVote(ctx, v.Id); err != nil {
		return err
	}
	if err := k.GwVotesByTag.Remove(ctx, v.Tag); err != nil {
		return err
	}
	return k.GwVotes.Remove(ctx, v.Id)
}

// unqueueVote drops the stored vote id from the vintage index and its
// pending exposure from the maturity queue.
func (k Keeper) unqueueVote(ctx context.Context, id uint64) error {
	old, err := k.GwVotes.Get(ctx, id)
	if errors.Is(err, collections.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	if err := k.GwVotesByVintage.Remove(ctx, collections.Join3(old.Vintage, old.Validator, id)); err != nil {
		return err
	}
	if hasPending(old) {
		return k.GwMatures.Remove(ctx, collections.Join(old.MaturesAt, id))
	}
	return nil
}

func hasPending(v types.GroundworksVote) bool { return !v.Pending.IsNil() && v.Pending.IsPositive() }

// pendingPart is an output's exposure, voting pending: its move's key and
// time and the exposed derth (none: exposed 0).
type pendingPart struct {
	key     []byte
	time    uint64
	exposed uint64
}

// gwOutput is one output's vote: its tag, its weight now, its pending
// exposure, and the validator and vintage it votes at.
type gwOutput struct {
	tag     []byte
	w       uint64
	pending pendingPart
	val     string
	vintage uint32
}

func (o gwOutput) votes() bool { return o.w > 0 || o.pending.exposed > 0 }

// gwOutputs is m's two outputs' votes: lane A's (its pending exposure the
// proof's), the credit lane's (a move's: its pending exposure the credit,
// keyed by the credit lane's nullifier, at the msg's move_time).
func gwOutputs(m types.StakeMsg, vc types.VintageCtx) []gwOutput {
	p := m.StakeProofOf()
	laneA, credit := m.Validators()
	va, vb := m.LaneVintages(vc)
	a := gwOutput{tag: p.VoteTag, w: p.VoteWeight, val: laneA, vintage: va,
		pending: pendingPart{key: p.PendingKey, time: p.PendingTime, exposed: p.PendingExposed}}
	b := gwOutput{tag: p.CreditVoteTag, w: p.CreditVoteWeight, val: credit, vintage: vb}
	if r, ok := m.(*types.MsgRedelegate); ok && !isZeroBytes(p.CreditVoteTag) {
		b.pending = pendingPart{key: p.CreditNullifier, time: r.MoveTime, exposed: r.DstDerth}
	}
	return []gwOutput{a, b}
}

func isZeroBytes(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}
	return true
}

// voteByTag returns the vote stored under tag, if any.
func (k Keeper) voteByTag(ctx context.Context, tag []byte) (types.GroundworksVote, bool, error) {
	id, err := k.GwVotesByTag.Get(ctx, tag)
	if errors.Is(err, collections.ErrNotFound) {
		return types.GroundworksVote{}, false, nil
	} else if err != nil {
		return types.GroundworksVote{}, false, err
	}
	v, err := k.GwVotes.Get(ctx, id)
	if err != nil {
		return v, false, err
	}
	return v, true, nil
}

// gwEpoch is the Groundworks stream's allocation epoch.
func (k Keeper) gwEpoch(ctx context.Context) (uint64, error) {
	return k.allocation.StreamEpoch(ctx, allocationtypes.STREAM_ID_GROUNDWORKS)
}

// voteLive reports whether v counts in Groundworks epoch epoch in month
// cur: its split is of that epoch and its vintage is live.
func voteLive(v types.GroundworksVote, epoch uint64, cur uint32) bool {
	return len(v.Splits) > 0 && v.SplitEpoch == epoch && types.VintageLive(v.Vintage, cur)
}

// withLiveWeight is v with Weight filled in: derth x its validator's epoch
// rate while it counts, else zero (what queries and events show).
func (k Keeper) withLiveWeight(ctx context.Context, v types.GroundworksVote) types.GroundworksVote {
	v.Weight = math.ZeroInt()
	if epoch, err := k.gwEpoch(ctx); err == nil && voteLive(v, epoch, k.currentVintage(ctx)) {
		v.Weight = k.voteWeight(ctx, v.Validator, v.Vintage, v.Derth)
	}
	return v
}

// castVote stores a vote of derth at validator's vintage under tag, split
// by splits (no lease: it ends with its vintage): its contribution goes on
// the vintage's totals in the current epoch and the validator's voter is
// re-filed. The stream is settled first (syncValidatorVoter reads the
// totals after).
func (k Keeper) castVote(ctx context.Context, tag []byte, validator string, vintage uint32, derth math.Int, pending pendingPart, splits []allocationtypes.AllocationWeight) error {
	if err := k.allocation.AdvanceIndex(ctx, allocationtypes.STREAM_ID_GROUNDWORKS); err != nil {
		return err
	}
	epoch, err := k.gwEpoch(ctx)
	if err != nil {
		return err
	}
	id, err := k.GwVoteSeq.Next(ctx)
	if err != nil {
		return err
	}
	v := types.GroundworksVote{
		Id: id, Validator: validator, Derth: derth, Splits: splits, Tag: tag,
		CreatedHeight: sdk.UnwrapSDKContext(ctx).BlockHeight(), Weight: math.ZeroInt(),
		SplitEpoch: epoch, Pending: math.ZeroInt(), Vintage: vintage,
	}
	if pending.exposed > 0 {
		at, err := k.maturesAt(ctx, pending.key, pending.time)
		if err != nil {
			return err
		}
		ex := math.NewIntFromUint64(pending.exposed)
		if sdk.UnwrapSDKContext(ctx).BlockTime().Unix() >= at {
			// Its window closed already (a label not cleared yet): it counts now.
			worth, err := k.exposureWorth(ctx, pending.key, ex)
			if err != nil {
				return err
			}
			v.Derth = v.Derth.Add(worth)
		} else {
			v.Pending, v.PendingKey, v.PendingMoveTime, v.MaturesAt = ex, pending.key, pending.time, at
		}
	}
	// Nothing to weigh (a fully exposed note whose move a slash cut to
	// nothing): no vote.
	if v.Derth.IsZero() && !hasPending(v) {
		return nil
	}
	if err := k.addVoteTotals(ctx, v, 1, epoch); err != nil {
		return err
	}
	if err := k.setVote(ctx, v); err != nil {
		return err
	}
	if err := k.syncValidatorVoter(ctx, validator); err != nil {
		return err
	}
	k.voteEvent(ctx, "cast", v)
	return nil
}

// cancelVote deletes the vote stored under tag, if any: its live
// contribution comes off its validator's totals and the voter is re-filed.
// A tag no vote is stored under (a note that did not vote, a padding input)
// is nothing to cancel.
func (k Keeper) cancelVote(ctx context.Context, tag []byte) error {
	v, ok, err := k.voteByTag(ctx, tag)
	if err != nil || !ok {
		return err
	}
	// Settled before the totals change; a settle never retires a lease
	// (only x/allocation's BeginBlock sweep does), so v is still what is
	// stored when its contribution comes off (audit round 2, CD-1).
	if err := k.allocation.AdvanceIndex(ctx, allocationtypes.STREAM_ID_GROUNDWORKS); err != nil {
		return err
	}
	epoch, err := k.gwEpoch(ctx)
	if err != nil {
		return err
	}
	live := voteLive(v, epoch, k.currentVintage(ctx))
	if live {
		if err := k.addVoteTotals(ctx, v, -1, epoch); err != nil {
			return err
		}
	}
	if err := k.removeVote(ctx, v); err != nil {
		return err
	}
	if live {
		if err := k.syncValidatorVoter(ctx, v.Validator); err != nil {
			return err
		}
	}
	k.voteEvent(ctx, "cancelled", v)
	return nil
}

// applyGroundworks is a stake proof's Groundworks effect, after the proof's
// spends: every input tag cancels the vote stored under it, then each output
// that votes casts one with the msg's split (lane A's at its validator, the
// credit lane's at the credited validator). checkGroundworks refused, in the
// ante, everything this would.
func (k Keeper) applyGroundworks(ctx context.Context, m types.StakeMsg) error {
	p := m.StakeProofOf()
	for _, tag := range p.InputTags() {
		if err := k.cancelVote(ctx, tag); err != nil {
			return err
		}
	}
	vc, err := k.vintageCtx(ctx)
	if err != nil {
		return err
	}
	split := m.GroundworksSplitOf()
	for _, o := range gwOutputs(m, vc) {
		if !o.votes() {
			continue
		}
		if err := k.castVote(ctx, o.tag, o.val, o.vintage, math.NewIntFromUint64(o.w), o.pending, split); err != nil {
			return err
		}
	}
	return nil
}

// checkGroundworks refuses, in the ante, a msg whose Groundworks effect
// applyGroundworks would refuse: a split the stream does not take, a vote
// below min_groundworks_vote ((derth + pending) x epoch rate), beyond a note's value or
// weighing nothing at its validator, or under a tag a vote is already stored under that this
// proof does not cancel.
func (k Keeper) checkGroundworks(ctx context.Context, m types.StakeMsg) error {
	p := m.StakeProofOf()
	split := m.GroundworksSplitOf()
	if len(split) == 0 {
		return nil
	}
	if err := k.allocation.ValidateSplit(ctx, allocationtypes.STREAM_ID_GROUNDWORKS, split); err != nil {
		return err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	cancelled := map[string]bool{}
	for _, t := range p.InputTags() {
		cancelled[string(t)] = true
	}
	vc, err := k.vintageCtx(ctx)
	if err != nil {
		return err
	}
	for _, o := range gwOutputs(m, vc) {
		if !o.votes() {
			continue
		}
		// Weighed with its pending exposure: what it counts once matured.
		d := math.NewIntFromUint64(o.w).Add(math.NewIntFromUint64(o.pending.exposed))
		if err := fitsNote(d); err != nil {
			return err
		}
		weight := k.voteWeight(ctx, o.val, o.vintage, d)
		if !weight.IsPositive() {
			return allocationtypes.ErrNoWeight
		}
		if weight.LT(params.MinPosition) {
			return types.ErrGroundworksVote.Wrapf("a vote weighs at least %s", params.MinPosition)
		}
		if _, ok, err := k.voteByTag(ctx, o.tag); err != nil {
			return err
		} else if ok && !cancelled[string(o.tag)] {
			return types.ErrGroundworksVote.Wrap("a vote is already stored under this tag")
		}
	}
	return nil
}

// epochRate is v's rate at the last epoch end, 1 before its first.
func (k Keeper) epochRate(ctx context.Context, valoper string) math.LegacyDec {
	vs, err := k.ValidatorState(ctx, valoper)
	if err != nil || vs.EpochRate.IsNil() || !vs.EpochRate.IsPositive() {
		return math.LegacyOneDec()
	}
	return vs.EpochRate
}

// voteWeight is derth (in vintage's raw units) x factor x epoch rate, truncated.
func (k Keeper) voteWeight(ctx context.Context, valoper string, vintage uint32, derth math.Int) math.Int {
	factor, err := k.vintageFactor(ctx, valoper, vintage)
	if err != nil {
		factor = 1
	}
	return k.epochRate(ctx, valoper).MulInt(derth.MulRaw(int64(factor))).TruncateInt()
}

// GroundworksWeightSource is the Groundworks stream's weight source:
//
//   - a validator's votes voter (types.ValidatorVoterKey): zero here;
//     this module files its option weights itself (SetWeightedVoter);
//   - this module's own account: zero. Its delegations are the private stake,
//     already counted through the votes; counting them again as an
//     account's bond would weigh that stake twice;
//   - any other account: its stake at Bonded validators. Transparent
//     delegation is refused except a validator operator's self-bond, so that
//     is all it can be: a validator's self-bond votes like any stake, while
//     its validator is in the active set.
type GroundworksWeightSource struct{ k Keeper }

// NewGroundworksWeightSource returns the source to register with x/allocation.
func NewGroundworksWeightSource(k Keeper) GroundworksWeightSource {
	return GroundworksWeightSource{k: k}
}

var (
	_ allocationtypes.WeightSource  = GroundworksWeightSource{}
	_ allocationtypes.BondedTracker = GroundworksWeightSource{}
)

func (s GroundworksWeightSource) Weight(ctx context.Context, key []byte) (math.Int, error) {
	if !s.TracksBonded(key) {
		return math.ZeroInt(), nil
	}
	// Bonded validators only (audit 7, D7-L2), as x/allocation resyncs it.
	return s.k.allocation.BondedWeight(ctx, sdk.AccAddress(key))
}

// TracksBonded: x/allocation's staking hooks resync an account voter's weight
// from its bonded stake when a delegation changes. Not for a validator's
// votes voter (this module files its option weights itself,
// SetWeightedVoter) and never for this module's account, whose delegations
// change every epoch and carry no weight.
func (s GroundworksWeightSource) TracksBonded(key []byte) bool {
	if types.IsValidatorVoterKey(key) {
		return false
	}
	return !sdk.AccAddress(key).Equals(s.k.modAddr)
}

// splitsAttr is a split as an event attribute: option:percent, comma-separated.
func splitsAttr(splits []allocationtypes.AllocationWeight) string {
	parts := make([]string, len(splits))
	for i, w := range splits {
		parts[i] = strconv.FormatUint(w.OptionId, 10) + ":" + strconv.FormatUint(w.Percent, 10)
	}
	return strings.Join(parts, ",")
}

// voteEvent emits a Groundworks vote's change: cast, cancelled, matured or
// retired (its vintage retired; a dead vote deleted).
func (k Keeper) voteEvent(ctx context.Context, action string, v types.GroundworksVote) {
	v = k.withLiveWeight(ctx, v)
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeGroundworksVote,
		sdk.NewAttribute(types.AttributeKeyAction, action),
		sdk.NewAttribute(types.AttributeKeyVoteID, strconv.FormatUint(v.Id, 10)),
		sdk.NewAttribute(types.AttributeKeyTag, hex.EncodeToString(v.Tag)),
		sdk.NewAttribute(types.AttributeKeyValidator, v.Validator),
		sdk.NewAttribute(types.AttributeKeyDerth, v.Derth.String()),
		sdk.NewAttribute(types.AttributeKeyWeight, v.Weight.String()),
		sdk.NewAttribute(types.AttributeKeyOptions, splitsAttr(v.Splits)),
		sdk.NewAttribute(types.AttributeKeyVintage, strconv.FormatUint(uint64(v.Vintage), 10)),
		sdk.NewAttribute(types.AttributeKeyPending, pendingAttr(v)),
		sdk.NewAttribute(types.AttributeKeyMaturesAt, strconv.FormatInt(v.MaturesAt, 10)),
	))
}

func pendingAttr(v types.GroundworksVote) string {
	if v.Pending.IsNil() {
		return "0"
	}
	return v.Pending.String()
}
