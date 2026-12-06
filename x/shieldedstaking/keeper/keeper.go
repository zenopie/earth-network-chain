package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	corestore "cosmossdk.io/core/store"
	"cosmossdk.io/log"
	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	govkeeper "github.com/cosmos/cosmos-sdk/x/gov/keeper"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	allocationkeeper "github.com/earth-network/earth/x/allocation/keeper"
	shieldedkeeper "github.com/earth-network/earth/x/shielded/keeper"
	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
	"github.com/earth-network/earth/x/shieldedstaking/types"
)

// Keeper is private staking. Its module account is the only delegator x/staking
// has besides validators' own self-bonds: it holds ERTH queued for delegation
// and matured unbondings not yet paid out. What a person owns here (derth) is
// an owner-locked note in this module's stake note tree; an undelegation is a queued payout to a pool pc; nothing here
// is a coin but ERTH.
type Keeper struct {
	storeService corestore.KVStoreService
	cdc          codec.Codec
	addressCodec address.Codec
	authority    []byte

	auth       types.AuthKeeper
	bank       types.BankKeeper
	staking    types.StakingKeeper
	stakingQ   types.StakingValidatorsQuerier
	distr      types.DistrKeeper
	slashing   types.SlashingKeeper
	shielded   shieldedkeeper.Keeper
	allocation allocationkeeper.Keeper

	modAddr  sdk.AccAddress
	poolAddr sdk.AccAddress
	distAddr sdk.AccAddress

	// gov is bound after app construction (x/gov takes this module's tally
	// function, so this module cannot take x/gov's keeper from the container).
	gov *govRef

	Schema collections.Schema
	Params collections.Item[types.Params]
	Epoch  collections.Item[types.Epoch]

	// Validators is the book per validator operator (bech32).
	Validators collections.Map[string, types.ValidatorState]
	// UnbondRecords is each (validator, epoch)'s private undelegation.
	UnbondRecords collections.Map[collections.Pair[string, uint64], types.UnbondRecord]
	// PendingRecords indexes the records still waiting for their SDK
	// undelegation.
	PendingRecords collections.KeySet[collections.Pair[string, uint64]]
	// OrphanRecords indexes the orphan records (requested zero), per
	// validator, until sweepOrphanRecords forgets them.
	OrphanRecords collections.KeySet[collections.Pair[string, uint64]]
	// SlashedValidators are this block's slashed validators (valoper), for
	// EndBlock's re-weigh of their Groundworks votes (reweighSlashed).
	SlashedValidators collections.KeySet[string]
	// MaturityQueue orders UNBONDING records by (completion ns, validator,
	// epoch).
	MaturityQueue collections.KeySet[collections.Triple[int64, string, uint64]]

	// GwVotes: the Groundworks votes by id; GwVoteSeq their id sequence;
	// GwVotesByTag each vote's note tag to its id (groundworks.go).
	GwVotes      collections.Map[uint64, types.GroundworksVote]
	GwVoteSeq    collections.Sequence
	GwVotesByTag collections.Map[[]byte, uint64]

	Snapshots      collections.Map[uint64, types.ProposalSnapshot]
	SnapshotExpiry collections.KeySet[collections.Pair[int64, uint64]]
	// Votes are keyed (proposal, 0x00||vote_nf).
	Votes collections.Map[collections.Pair[uint64, []byte], types.StakeVote]
	// UsedVoteNullifiers are every vote nullifier a note vote used, per
	// proposal (a vote of several notes is keyed by its first).
	UsedVoteNullifiers collections.KeySet[collections.Pair[uint64, []byte]]
	// Tallies aggregate Votes per (proposal, validator).
	Tallies collections.Map[collections.Pair[uint64, string], types.VoteTally]

	// The stake note tree (stake_tree.go).
	StakeTreeNodes collections.Map[collections.Pair[uint32, uint64], []byte]
	StakeTreeSize  collections.Item[uint64]
	// StakeNullifiers maps each spent stake nullifier to its leaf index in
	// the stake nullifier tree (nf_tree.go).
	StakeNullifiers  collections.Map[[]byte, uint64]
	StakeRoots       collections.Map[[]byte, types.StakeRoot]
	StakeRootsByTime collections.KeySet[collections.Pair[int64, []byte]]
	StakeLatestRoot  collections.Item[[]byte]

	// The stake nullifier indexed tree (nf_tree.go).
	StakeNfValues     collections.Map[uint64, []byte]
	StakeNfNodes      collections.Map[collections.Pair[uint32, uint64], []byte]
	StakeNfSize       collections.Item[uint64]
	StakeNfLatestRoot collections.Item[[]byte]
	StakeNfLatestSize collections.Item[uint64]
	// RootsStale: the last end-of-block recording of the stake roots failed,
	// so the latest recorded roots may predate notes spent since (see
	// snapshotProposal). Not exported: InitGenesis records the roots afresh.
	RootsStale collections.Item[bool]

	// RewardEscrows maps each validator's reward escrow account to the
	// validator's address (escrow.go). Rebuilt from x/staking at genesis.
	RewardEscrows collections.Map[[]byte, []byte]

	// Lazy gov snapshots (votes.go).
	SnapshotSeq       collections.Sequence
	SupplyCheckpoints collections.Map[collections.Pair[string, uint64], math.Int]
	ScaleCheckpoints  collections.Map[collections.Pair[string, uint64], uint64]
	CheckpointsBySeq  collections.KeySet[collections.Pair[uint64, string]]
	SnapshotsBySeq    collections.KeySet[collections.Pair[uint64, uint64]]

	// EpochSweep is the epoch-end book sweep's progress (epoch.go).
	EpochSweep collections.Item[types.EpochSweep]
	// GwTotals is, per (validator, vintage, option), the sum of derth x
	// percent over the vintage's live votes at the validator
	// (groundworks.go); GwEpoch the Groundworks allocation epoch each
	// validator's totals belong to.
	GwTotals collections.Map[collections.Triple[string, uint32, uint64], math.Int]
	GwEpoch  collections.Map[string, uint64]
	// GwMatures: (matures_at, vote id) for every vote with a pending
	// exposure (groundworks.go, matureVotes in BeginBlock).
	GwMatures collections.KeySet[collections.Pair[int64, uint64]]
	// GwVotesByVintage indexes the votes by (vintage, validator, id): a
	// retired vintage's are deleted by it (vintages.go, sweepDeadVotes).
	GwVotesByVintage collections.KeySet[collections.Triple[uint32, string, uint64]]
	// GwResync: validators whose voter EndBlock re-files (vintages.go).
	GwResync collections.KeySet[string]

	// Stake vintages (vintages.go): S_{v,m} per (validator, vintage), the
	// retired vintages not fully withdrawn, the base vintage (the unsuffixed
	// denom's) and the monthly retirement sweep.
	VintageSupplies collections.Map[collections.Pair[string, uint32], math.Int]
	VintageScales   collections.Map[collections.Pair[string, uint32], uint64]
	RetiredVintages collections.Map[collections.Pair[string, uint32], types.RetiredVintage]
	BaseVintage     collections.Item[uint32]
	VintageSweep    collections.Item[types.VintageSweep]
	// RetiringEscrows: (release time ns, validator) for operators that
	// removed their whole self-bond; PendingReleases: removed validators
	// whose escrow release failed and is retried (escrow.go).
	RetiringEscrows collections.KeySet[collections.Pair[int64, []byte]]
	PendingReleases collections.KeySet[[]byte]
	// PendingReleaseCursor is where the next retry round of PendingReleases
	// starts (after this entry; escrow.go).
	PendingReleaseCursor collections.Item[[]byte]

	// Undelegation payouts (payouts.go): every queued payout by id; those
	// not yet tried by (validator, epoch, id); those that failed by
	// (retry_at, id); the MATURED records that still have payouts to make;
	// the id sequence.
	UnbondPayouts   collections.Map[uint64, types.UnbondPayout]
	PayoutsByRecord collections.KeySet[collections.Triple[string, uint64, uint64]]
	PayoutRetries   collections.KeySet[collections.Pair[int64, uint64]]
	MaturedRecords  collections.KeySet[collections.Pair[string, uint64]]
	UnbondPayoutSeq collections.Sequence

	// ShelteredUnbondings: the module's unbonding delegations at the
	// destinations of its redelegations from a validator being slashed, set
	// aside for the slash (redelegate.go). Empty outside BeginBlock.
	ShelteredUnbondings collections.Map[[]byte, stakingtypes.UnbondingDelegation]

	// Slash debt of private redelegations (moves.go, debt_tree.go).
	Moves             collections.Map[[]byte, types.Move]
	MovesByEntry      collections.KeySet[collections.Triple[string, int64, []byte]]
	MovesByCompletion collections.KeySet[collections.Pair[int64, []byte]]
	DebtNodes         collections.Map[collections.Pair[uint32, uint64], []byte]
	DebtIndex         collections.Map[[]byte, uint64]
	DebtLeafKeys      collections.Map[uint64, []byte]
	DebtRetained      collections.Map[[]byte, uint64]
	DebtSize          collections.Item[uint64]
	MaxUnbonding      collections.Item[uint64]
	// MaxClearBefore is the highest clear_before an accepted stake proof
	// has named: a label whose move_time is below it may have cleared
	// (moves.go, settleSlash).
	MaxClearBefore collections.Item[uint64]
	WatchSrc       collections.Item[string]
	WatchShares    collections.Map[string, math.LegacyDec]
	WatchCalls     collections.Map[string, uint64]
}

type govRef struct{ k *govkeeper.Keeper }

// NewKeeper builds the keeper.
func NewKeeper(
	storeService corestore.KVStoreService,
	cdc codec.Codec,
	addressCodec address.Codec,
	authority []byte,
	auth types.AuthKeeper,
	bank types.BankKeeper,
	staking types.StakingKeeper,
	stakingQ types.StakingValidatorsQuerier,
	distr types.DistrKeeper,
	slashing types.SlashingKeeper,
	shielded shieldedkeeper.Keeper,
	allocation allocationkeeper.Keeper,
) Keeper {
	if _, err := addressCodec.BytesToString(authority); err != nil {
		panic(fmt.Sprintf("invalid authority address %s: %s", authority, err))
	}
	sb := collections.NewSchemaBuilder(storeService)
	k := Keeper{
		storeService: storeService,
		cdc:          cdc,
		addressCodec: addressCodec,
		authority:    authority,
		auth:         auth,
		bank:         bank,
		staking:      staking,
		stakingQ:     stakingQ,
		distr:        distr,
		slashing:     slashing,
		shielded:     shielded,
		allocation:   allocation,
		modAddr:      authtypes.NewModuleAddress(types.ModuleName),
		poolAddr:     authtypes.NewModuleAddress(shieldedtypes.ModuleName),
		distAddr:     authtypes.NewModuleAddress(distrtypes.ModuleName),
		gov:          &govRef{},

		Params: collections.NewItem(sb, types.ParamsKey, "params", codec.CollValue[types.Params](cdc)),
		Epoch:  collections.NewItem(sb, types.EpochKey, "epoch", codec.CollValue[types.Epoch](cdc)),
		Validators: collections.NewMap(sb, types.ValidatorsKey, "validators", collections.StringKey,
			codec.CollValue[types.ValidatorState](cdc)),
		UnbondRecords: collections.NewMap(sb, types.UnbondRecordsKey, "unbond_records",
			collections.PairKeyCodec(collections.StringKey, collections.Uint64Key), codec.CollValue[types.UnbondRecord](cdc)),
		SlashedValidators: collections.NewKeySet(sb, types.SlashedValidatorsKey, "slashed_validators", collections.StringKey),
		PendingRecords: collections.NewKeySet(sb, types.PendingRecordsKey, "pending_records",
			collections.PairKeyCodec(collections.StringKey, collections.Uint64Key)),
		OrphanRecords: collections.NewKeySet(sb, types.OrphanRecordsKey, "orphan_records",
			collections.PairKeyCodec(collections.StringKey, collections.Uint64Key)),
		MaturityQueue: collections.NewKeySet(sb, types.MaturityQueueKey, "maturity_queue",
			collections.TripleKeyCodec(collections.Int64Key, collections.StringKey, collections.Uint64Key)),
		GwVotes: collections.NewMap(sb, types.GwVotesKey, "gw_votes", collections.Uint64Key,
			codec.CollValue[types.GroundworksVote](cdc)),
		GwVoteSeq:    collections.NewSequence(sb, types.GwVoteSeqKey, "gw_vote_seq"),
		GwVotesByTag: collections.NewMap(sb, types.GwVotesByTagKey, "gw_votes_by_tag", collections.BytesKey, collections.Uint64Value),

		Snapshots: collections.NewMap(sb, types.SnapshotsKey, "snapshots", collections.Uint64Key,
			codec.CollValue[types.ProposalSnapshot](cdc)),
		SnapshotExpiry: collections.NewKeySet(sb, types.SnapshotExpiryKey, "snapshot_expiry",
			collections.PairKeyCodec(collections.Int64Key, collections.Uint64Key)),
		Votes: collections.NewMap(sb, types.VotesKey, "votes",
			collections.PairKeyCodec(collections.Uint64Key, collections.BytesKey), codec.CollValue[types.StakeVote](cdc)),
		UsedVoteNullifiers: collections.NewKeySet(sb, types.UsedVoteNullifiersKey, "used_vote_nullifiers",
			collections.PairKeyCodec(collections.Uint64Key, collections.BytesKey)),
		Tallies: collections.NewMap(sb, types.TalliesKey, "tallies",
			collections.PairKeyCodec(collections.Uint64Key, collections.StringKey), codec.CollValue[types.VoteTally](cdc)),
		StakeTreeNodes: collections.NewMap(sb, types.StakeTreeNodesKey, "stake_tree_nodes",
			collections.PairKeyCodec(collections.Uint32Key, collections.Uint64Key), collections.BytesValue),
		StakeTreeSize:   collections.NewItem(sb, types.StakeTreeSizeKey, "stake_tree_size", collections.Uint64Value),
		StakeNullifiers: collections.NewMap(sb, types.StakeNullifiersKey, "stake_nullifiers", collections.BytesKey, collections.Uint64Value),
		StakeNfValues:   collections.NewMap(sb, types.StakeNfValuesKey, "stake_nf_values", collections.Uint64Key, collections.BytesValue),
		StakeNfNodes: collections.NewMap(sb, types.StakeNfNodesKey, "stake_nf_nodes",
			collections.PairKeyCodec(collections.Uint32Key, collections.Uint64Key), collections.BytesValue),
		StakeNfSize:       collections.NewItem(sb, types.StakeNfSizeKey, "stake_nf_size", collections.Uint64Value),
		StakeNfLatestRoot: collections.NewItem(sb, types.StakeNfLatestRootKey, "stake_nf_latest_root", collections.BytesValue),
		StakeNfLatestSize: collections.NewItem(sb, types.StakeNfLatestSizeKey, "stake_nf_latest_size", collections.Uint64Value),
		RootsStale:        collections.NewItem(sb, types.RootsStaleKey, "roots_stale", collections.BoolValue),
		StakeRoots: collections.NewMap(sb, types.StakeRootsKey, "stake_roots", collections.BytesKey,
			codec.CollValue[types.StakeRoot](cdc)),
		StakeRootsByTime: collections.NewKeySet(sb, types.StakeRootsByTimeKey, "stake_roots_by_time",
			collections.PairKeyCodec(collections.Int64Key, collections.BytesKey)),
		StakeLatestRoot: collections.NewItem(sb, types.StakeLatestRootKey, "stake_latest_root", collections.BytesValue),
		RewardEscrows:   collections.NewMap(sb, types.RewardEscrowsKey, "reward_escrows", collections.BytesKey, collections.BytesValue),
		SnapshotSeq:     collections.NewSequence(sb, types.SnapshotSeqKey, "snapshot_seq"),
		SupplyCheckpoints: collections.NewMap(sb, types.SupplyCheckpointsKey, "supply_checkpoints",
			collections.PairKeyCodec(collections.StringKey, collections.Uint64Key), sdk.IntValue),
		ScaleCheckpoints: collections.NewMap(sb, types.ScaleCheckpointsKey, "scale_checkpoints",
			collections.PairKeyCodec(collections.StringKey, collections.Uint64Key), collections.Uint64Value),
		CheckpointsBySeq: collections.NewKeySet(sb, types.CheckpointsBySeqKey, "checkpoints_by_seq",
			collections.PairKeyCodec(collections.Uint64Key, collections.StringKey)),
		SnapshotsBySeq: collections.NewKeySet(sb, types.SnapshotsBySeqKey, "snapshots_by_seq",
			collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key)),
		EpochSweep: collections.NewItem(sb, types.EpochSweepKey, "epoch_sweep", codec.CollValue[types.EpochSweep](cdc)),
		GwTotals: collections.NewMap(sb, types.GwVintageTotalsKey, "gw_vintage_totals",
			collections.TripleKeyCodec(collections.StringKey, collections.Uint32Key, collections.Uint64Key), sdk.IntValue),
		GwEpoch: collections.NewMap(sb, types.GwEpochKey, "gw_epoch", collections.StringKey, collections.Uint64Value),
		GwMatures: collections.NewKeySet(sb, types.GwMaturesKey, "gw_matures",
			collections.PairKeyCodec(collections.Int64Key, collections.Uint64Key)),
		GwVotesByVintage: collections.NewKeySet(sb, types.GwVotesByVintageKey, "gw_votes_by_vintage",
			collections.TripleKeyCodec(collections.Uint32Key, collections.StringKey, collections.Uint64Key)),
		GwResync: collections.NewKeySet(sb, types.GwResyncKey, "gw_resync", collections.StringKey),
		VintageSupplies: collections.NewMap(sb, types.VintageSuppliesKey, "vintage_supplies",
			collections.PairKeyCodec(collections.StringKey, collections.Uint32Key), sdk.IntValue),
		VintageScales: collections.NewMap(sb, types.VintageScalesKey, "vintage_scales",
			collections.PairKeyCodec(collections.StringKey, collections.Uint32Key), collections.Uint64Value),
		RetiredVintages: collections.NewMap(sb, types.RetiredVintagesKey, "retired_vintages",
			collections.PairKeyCodec(collections.StringKey, collections.Uint32Key), codec.CollValue[types.RetiredVintage](cdc)),
		BaseVintage:  collections.NewItem(sb, types.BaseVintageKey, "base_vintage", collections.Uint32Value),
		VintageSweep: collections.NewItem(sb, types.VintageSweepKey, "vintage_sweep", codec.CollValue[types.VintageSweep](cdc)),
		RetiringEscrows: collections.NewKeySet(sb, types.RetiringEscrowsKey, "retiring_escrows",
			collections.PairKeyCodec(collections.Int64Key, collections.BytesKey)),
		PendingReleases: collections.NewKeySet(sb, types.PendingReleasesKey, "pending_releases", collections.BytesKey),
		PendingReleaseCursor: collections.NewItem(sb, types.PendingReleaseCursorKey, "pending_release_cursor",
			collections.BytesValue),
		UnbondPayouts: collections.NewMap(sb, types.UnbondPayoutsKey, "unbond_payouts", collections.Uint64Key,
			codec.CollValue[types.UnbondPayout](cdc)),
		PayoutsByRecord: collections.NewKeySet(sb, types.PayoutsByRecordKey, "payouts_by_record",
			collections.TripleKeyCodec(collections.StringKey, collections.Uint64Key, collections.Uint64Key)),
		PayoutRetries: collections.NewKeySet(sb, types.PayoutRetriesKey, "payout_retries",
			collections.PairKeyCodec(collections.Int64Key, collections.Uint64Key)),
		MaturedRecords: collections.NewKeySet(sb, types.MaturedRecordsKey, "matured_records",
			collections.PairKeyCodec(collections.StringKey, collections.Uint64Key)),
		UnbondPayoutSeq: collections.NewSequence(sb, types.UnbondPayoutSeqKey, "unbond_payout_seq"),
		ShelteredUnbondings: collections.NewMap(sb, types.ShelteredUnbondingsKey, "sheltered_unbondings", collections.BytesKey,
			codec.CollValue[stakingtypes.UnbondingDelegation](cdc)),
		Moves: collections.NewMap(sb, types.MovesKey, "moves", collections.BytesKey, codec.CollValue[types.Move](cdc)),
		MovesByEntry: collections.NewKeySet(sb, types.MovesByEntryKey, "moves_by_entry",
			collections.TripleKeyCodec(collections.StringKey, collections.Int64Key, collections.BytesKey)),
		MovesByCompletion: collections.NewKeySet(sb, types.MovesByCompletionKey, "moves_by_completion",
			collections.PairKeyCodec(collections.Int64Key, collections.BytesKey)),
		DebtNodes: collections.NewMap(sb, types.DebtNodesKey, "debt_nodes",
			collections.PairKeyCodec(collections.Uint32Key, collections.Uint64Key), collections.BytesValue),
		DebtIndex:      collections.NewMap(sb, types.DebtIndexKey, "debt_index", collections.BytesKey, collections.Uint64Value),
		DebtLeafKeys:   collections.NewMap(sb, types.DebtLeafKeysKey, "debt_leaf_keys", collections.Uint64Key, collections.BytesValue),
		DebtRetained:   collections.NewMap(sb, types.DebtRetainedKey, "debt_retained", collections.BytesKey, collections.Uint64Value),
		DebtSize:       collections.NewItem(sb, types.DebtSizeKey, "debt_size", collections.Uint64Value),
		MaxUnbonding:   collections.NewItem(sb, types.MaxUnbondingKey, "max_unbonding", collections.Uint64Value),
		MaxClearBefore: collections.NewItem(sb, types.MaxClearBeforeKey, "max_clear_before", collections.Uint64Value),
		WatchSrc:       collections.NewItem(sb, types.WatchSrcKey, "watch_src", collections.StringValue),
		WatchShares:    collections.NewMap(sb, types.WatchSharesKey, "watch_shares", collections.StringKey, sdk.LegacyDecValue),
		WatchCalls:     collections.NewMap(sb, types.WatchCallsKey, "watch_calls", collections.StringKey, collections.Uint64Value),
	}
	schema, err := sb.Build()
	if err != nil {
		panic(err)
	}
	k.Schema = schema
	return k
}

// SetGovKeeper binds x/gov after app construction. Until it is bound no
// proposal is snapshotted, so no stake vote can be cast.
func (k Keeper) SetGovKeeper(g *govkeeper.Keeper) { k.gov.k = g }

// GetAuthority returns the module's authority.
func (k Keeper) GetAuthority() []byte { return k.authority }

// ModuleAddress is the delegator.
func (k Keeper) ModuleAddress() sdk.AccAddress { return k.modAddr }

func (k Keeper) logger(ctx context.Context) log.Logger {
	return sdk.UnwrapSDKContext(ctx).Logger().With("module", "x/"+types.ModuleName)
}

// valAddr decodes a validator operator string, refusing any but the
// canonical encoding of its bytes: this module keys its books by the string,
// x/staking by the bytes, so an alias (an uppercase bech32 string decodes to
// the same bytes) would be a second book over the same delegation.
func (k Keeper) valAddr(valoper string) (sdk.ValAddress, error) {
	bz, err := k.staking.ValidatorAddressCodec().StringToBytes(valoper)
	if err != nil {
		return nil, types.ErrValidator.Wrapf("%s: %v", valoper, err)
	}
	canon, err := k.staking.ValidatorAddressCodec().BytesToString(bz)
	if err != nil {
		return nil, types.ErrValidator.Wrapf("%s: %v", valoper, err)
	}
	if canon != valoper {
		return nil, types.ErrValidator.Wrapf("%q is not canonical (%s)", valoper, canon)
	}
	return bz, nil
}
