package types

import (
	"fmt"
	"math/big"
	"strings"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
)

const (
	// ModuleName defines the module name
	ModuleName = "dex"

	// StoreKey defines the primary module store key
	StoreKey = ModuleName

	// GovModuleName duplicates the gov module's name to avoid a dependency with x/gov.
	// It should be synced with the gov module's name if it is ever changed.
	// See: https://github.com/cosmos/cosmos-sdk/blob/v0.52.0-beta.2/x/gov/types/keys.go#L9
	GovModuleName = "gov"
)

// ParamsKey is the prefix to retrieve all Params
var ParamsKey = collections.NewPrefix("p_dex")

// PoolKey is the prefix to retrieve all Pool
var PoolKey = collections.NewPrefix("pool/value/")

// PoolSeqKey is the prefix for the pool id sequence counter.
var PoolSeqKey = collections.NewPrefix("pool_seq")

// PoolByTokenKey is the prefix for the spoke-token-denom -> pool-id index that
// enforces one pool per token and lets the router find a pool by its token.
var PoolByTokenKey = collections.NewPrefix("pool_by_token")

// Volume-weighted LP reward accounting. Rewards are handed to the dex as a lump
// each block but credited to pools lazily, the same index pattern the allocation
// streams use: the global index advances by reward/totalVolume, and a pool
// collects volume*(index-lastIndex) the next time it is touched.
var (
	// LpRewardIndexKey is the global LP reward index (Int, scaled by 1e18).
	LpRewardIndexKey = collections.NewPrefix("lp_reward_index")
	// LpTotalVolumeKey is the running sum of every pool's stored volume — the
	// denominator the index advances against.
	LpTotalVolumeKey = collections.NewPrefix("lp_total_volume")
	// PoolLpIndexKey is each pool's last settled index (pool id -> Int).
	PoolLpIndexKey = collections.NewPrefix("pool_lp_index")

	// PendingLpRewardsKey is ERTH the allocation stream has already paid into
	// this module for LPs but which no pool has settled into its reserve yet.
	// An obligation like a reserve is: held, spoken for, not yet placed.
	PendingLpRewardsKey = collections.NewPrefix("pending_lp_rewards")
)

// Genesis liquidity auction — see auction.proto. The auction itself is a
// singleton; bids are keyed by bidder address.
var (
	// LiquidityAuctionKey is the prefix for the auction singleton.
	LiquidityAuctionKey = collections.NewPrefix("liquidity_auction")
	// AuctionBidKey is the prefix for bidder address -> AuctionBid.
	AuctionBidKey = collections.NewPrefix("auction_bid")
)

// The price oracle behind every TWAP this chain reads — see keeper/twap.go.
//
// PriceCumulative holds a running sum of each pool's spot price multiplied by
// the seconds that price was in effect (Uniswap-v2's accumulator). No history is
// kept: a consumer stores its own earlier reading, and the average price between
// the two is their difference divided by the seconds between them. That makes a
// TWAP cost two numbers per pool no matter how long the window, and it makes the
// average expensive to move — an attacker has to hold the price away from its
// average for real time, not merely at the instant somebody looks.
var (
	// PriceCumulativeKey is pool id -> the accumulator (LegacyDec, ERTH per
	// token, multiplied by seconds).
	PriceCumulativeKey = collections.NewPrefix("price_cumulative")
	// PriceObservedAtKey is pool id -> the unix second the accumulator was last
	// brought forward. Stored alongside because the accumulator is meaningless
	// without knowing how much time it already covers.
	PriceObservedAtKey = collections.NewPrefix("price_observed_at")
)

// Bounded solvency accounting — see keeper/solvency.go.
//
// The module's obligations decompose by asset, and the decomposition is what
// lets the per-block check cost the same at ten pools and at ten million:
//
//	ERTH   commingled across every pool, so it needs a running total
//	token  one pool per denom, so each pool's own reserve is the whole story
//
// Both are compared against the bank, which is an independent witness: a drift
// in either figure shows up as a mismatch rather than as a number quietly
// agreeing with itself.
var (
	// TotalPoolErthKey is the running sum of every pool's ERTH reserve.
	TotalPoolErthKey = collections.NewPrefix("total_pool_erth")
	// DirtyPoolsKey holds the pools written during the current block.
	//
	// Only these can have moved, because the dex module account is blocked from
	// receiving outside transfers (see blockAccAddrs in app/app_config.go), so a
	// pool nobody touched cannot have become insolvent. Checking the touched set
	// rather than every pool is what bounds the work, and the set is bounded by
	// block gas because touching a pool takes a transaction.
	DirtyPoolsKey = collections.NewPrefix("dirty_pools")
	// SolvencyCursorKey is where the background rotation resumes.
	SolvencyCursorKey = collections.NewPrefix("solvency_cursor")
)

// SolvencyRotationPerBlock is how many untouched pools are re-checked per block.
//
// The dirty set catches anything a block moved, which is every realistic bug.
// This exists for the unrealistic one: code that moves a pool's tokens without
// writing the pool, which would never mark it dirty and so would never be
// caught. Rotating a few pools a block covers the whole set eventually, at a
// fixed cost per block rather than one proportional to how many pools exist.
const SolvencyRotationPerBlock = 8

// PolBurnKey is the prefix for pool id -> PolBurn, the schedules retiring the
// protocol's own liquidity. Entries are deleted when the position reaches zero,
// so the set is empty once every schedule has run out.
var PolBurnKey = collections.NewPrefix("pol_burn")

// LpUnbondingKey is the prefix for in-flight liquidity withdrawals, keyed
// (completion_time, pool_id, address). Completion time leads the key so the
// maturity sweep walks the due prefix in order and stops at the first entry that
// is not ready, instead of scanning every unbonding on the chain.
var LpUnbondingKey = collections.NewPrefix("lp_unbonding")

// LpUnbondingByAddrKey indexes the same withdrawals by (address,
// completion_time, pool_id), so a provider's own can be listed without walking
// everyone's.
var LpUnbondingByAddrKey = collections.NewPrefix("lpu_by_addr")

// Volume scaling and the staleness sweep. See lp_rewards.go for the scheme.
var (
	// VolumeIndexKey is the global scaling index applied to recorded volume, and
	// VolumeIndexDayKey the day it was last advanced.
	VolumeIndexKey    = collections.NewPrefix("vol_index")
	VolumeIndexDayKey = collections.NewPrefix("vol_last_day")
	// PoolStaleQueueKey orders pools by when their volume expires, so the sweep
	// can stop at the first entry that is not due. Keyed by time first for that.
	PoolStaleQueueKey = collections.NewPrefix("pool_stale_queue") // (due unix, pool id)
	// PoolStaleDueKey is the reverse lookup, so a pool that trades again can find
	// and move its own due date without searching the queue.
	PoolStaleDueKey = collections.NewPrefix("pool_stale_due") // pool id -> due unix

	// DailyFeeVolumeKey stores the unscaled 14-day-weighted ERTH volume (in
	// uerth) snapshotted at the start of VolumeIndexDay. Every swap, quote, and
	// POL burn during that UTC day computes the reflexive swap fee from this
	// snapshot so the fee never drifts mid-day or mid-block.
	DailyFeeVolumeKey = collections.NewPrefix("daily_fee_volume")

	// Bounded volume-index rebase state (R2-M1-B / CH-M3): a rebase increments
	// VolumeRebaseEpoch, divides VolumeIndex immediately, and sweeps
	// PoolStaleDue in bounded VolumeRebaseBatchSize chunks via
	// VolumeRebaseCursor while any pool touched mid-rebase syncs lazily via
	// PoolVolumeEpoch.
	VolumeRebaseEpochKey  = collections.NewPrefix("vol_rebase_epoch")
	VolumeRebaseCursorKey = collections.NewPrefix("vol_rebase_cursor")
	PoolVolumeEpochKey    = collections.NewPrefix("pool_vol_epoch")
)

const (
	// VolumeWindowDays is how many days of volume a pool's ERTH depth is allowed
	// to justify — the window in the depth cap, and nothing else. It is not
	// the decay window (VolumeDecayWindowDays): the two answer different
	// questions.
	VolumeWindowDays = 7

	// VolumeDecayWindowDays sets how fast recorded volume loses its weight:
	// each day the scaling index grows by 14/13, so a steady d per day converges
	// to 14d and volume half-lives in about 9.4 days.
	//
	// Two weeks because that is twice DefaultLpUnbondingSeconds. A provider who
	// wants out waits a week, so the reward signal that drew them in has to stay
	// meaningful over at least that long (a 7-day window would halve the
	// weight in 4.5 days).
	VolumeDecayWindowDays = 14

	// VolumeIndexMaxCatchUpDays bounds the index's catch-up after downtime, so a
	// chain resuming from a stale genesis_time cannot spend one block compounding
	// thousands of steps. Ninety days is far past PoolStaleSeconds, so every pool
	// the skipped steps would have applied to has been swept regardless.
	VolumeIndexMaxCatchUpDays = 90

	// VolumeIndexRebaseAt and VolumeIndexRebaseFactor keep the scaling index, and
	// every volume scaled by it, inside a range the arithmetic can carry.
	//
	// The index compounds by 14/13 a day and never comes back down on its own.
	// Left alone, the LP total volume outgrows one block's reward times
	// lpIndexPrecision after some months of trading — the reward index then
	// stops moving and LP rewards stall — and a few years later a multiply
	// passes math.Int's 256 bits and panics. Once the index reaches
	// VolumeIndexRebaseAt times its starting value, EndBlock divides it and every
	// pool's volume by VolumeIndexRebaseFactor. Shares are ratios, so nobody's
	// share moves. At 14/13 a day a factor of a million is about six months.
	VolumeIndexRebaseAt     = 1_000_000
	VolumeIndexRebaseFactor = 1_000_000

	// VolumeRebaseBatchSize caps how many pools RebaseVolumeIndex processes in
	// one EndBlock so dust IBC pools cannot cause unbounded O(N) block work.
	VolumeRebaseBatchSize = 200

	// PoolStaleSeconds is how long a pool keeps its volume weight without
	// trading: sixty days.
	//
	// Scaled volume never reaches zero on its own, so something has to retire it
	// or a pool traded once in 2026 would still be drawing a sliver of every LP
	// reward in 2036. Sixty days rather than the fourteen the decay works over,
	// because by then the pool holds about 1% of the weight it started with —
	// the sweep is meant to collect what is already worthless, not to be a cliff
	// a thin-but-real market has to keep trading to stay ahead of.
	PoolStaleSeconds = 60 * 24 * 60 * 60

	// PoolStaleSweepLimit caps how many pools one block may retire, so a cohort
	// falling due together cannot land unbounded work on a single block. The rest
	// stay at the front of the queue for the next one.
	PoolStaleSweepLimit = 50

	// DefaultLpUnbondingSeconds is how long a liquidity withdrawal waits before
	// it is swept to the provider's wallet: 7 days.
	DefaultLpUnbondingSeconds = 7 * 24 * 60 * 60

	// PolBurnSeconds is how long a protocol-owned liquidity position takes to
	// retire completely: five Julian years. The genesis ANML/ERTH schedule sets
	// this in the genesis file; the auction pool's schedule is created with it
	// at settlement, so its five years run from the day its pool opens rather
	// than from block zero.
	//
	// Five rather than ten because each quarter of the pre-mine is five years of
	// the whole chain's emission, and two of the four quarters sit in POL. So
	// retiring them over five years destroys 1,261,440,000 ERTH against the
	// pillars' 630,720,000 over the same window: supply falls while the schedule
	// runs and only starts growing once it is spent.
	//
	// The cost is the runway — real providers have five years, not ten, to take
	// over the book before there is nothing left of the protocol's.
	PolBurnSeconds = 5 * 36525 * 864 // 157,788,000

	// LpUnbondSweepLimit caps how many matured unbondings are paid out in one
	// block. Each payout settles a pool and moves two coins, so an unbounded
	// sweep would let a large cohort maturing together stall a block. Anything
	// over the cap is picked up by the next block; the ordered key means the
	// backlog drains from the oldest entry first.
	LpUnbondSweepLimit = 50

	// LpUnbondNoteBudget caps the notes one sweep mints: a private leg above
	// a note's maximum (2^63-1) is paid as several notes (up to MaxSplitNotes each), so
	// the entry count alone does not bound the tree appends. A payout whose
	// notes would pass the budget waits for the next block, unless it is the
	// sweep's first (one payout mints at most 2 x MaxSplitNotes = 256).
	LpUnbondNoteBudget = 256

	// LpUnbondRetryBaseSeconds and LpUnbondRetryMaxShift: a payout that fails
	// is retried, never dropped, at now + base << min(attempts-1, max shift):
	// 1h, 2h, 4h, ... capped at 256h (about 10.7 days). A failing entry costs
	// one sweep slot per retry, and the retries thin out geometrically.
	LpUnbondRetryBaseSeconds = 3600
	LpUnbondRetryMaxShift    = 8

	// SwapFeeBpsDenominator is 100% in basis points (10000 = 1.0x) for
	// swap_fee_safety_bps.
	SwapFeeBpsDenominator uint64 = 10_000

	// DefaultSwapFeeSafetyBps is 1.25x (12500 bps): the burned half of the
	// reflexive swap fee stays 25% above the maximum Groundworks LP reward
	// per unit of ERTH volume, keeping wash trading strictly negative-EV across
	// the entire reflexive curve.
	DefaultSwapFeeSafetyBps uint64 = 12_500

	// MinSwapFeeSafetyBps (1.0x) and MaxSwapFeeSafetyBps (10.0x) bound
	// governance's wash-trade safety multiplier. Below 1.0x the burned fee
	// would fall below the maximum Groundworks LP reward per unit of volume.
	MinSwapFeeSafetyBps uint64 = 10_000
	MaxSwapFeeSafetyBps uint64 = 100_000
)

// LpUnbondRetryDelay is how long after its attempts-th failure a payout is
// retried.
func LpUnbondRetryDelay(attempts uint32) int64 {
	shift := uint32(0)
	if attempts > 1 {
		shift = attempts - 1
	}
	if shift > LpUnbondRetryMaxShift {
		shift = LpUnbondRetryMaxShift
	}
	return int64(LpUnbondRetryBaseSeconds) << shift
}

// LPShareDenom returns the LP share coin denom for a given pool id.
func LPShareDenom(poolID uint64) string {
	return fmt.Sprintf("dexlp/%d", poolID)
}

// LPShareDenomPrefix is the shared prefix of every LP share denom.
const LPShareDenomPrefix = "dexlp/"

// IsLPShareDenom reports whether a denom is an LP share rather than an asset.
// The balance invariant needs the distinction: LP shares on the module account
// are claims on reserves already counted, not assets owed to anyone.
func IsLPShareDenom(denom string) bool {
	return strings.HasPrefix(denom, LPShareDenomPrefix)
}

// MaxPoolAmount (2^120) caps every pool reserve, every pool's LP share
// supply, a single swap input and the liquidity auction's raise.
//
// math.Int is 256 bits and its Mul panics (not errors) past that. The dex
// multiplies a share count by a reserve (deposit, withdrawal payout, POL
// retirement) and a reserve by an input (swap), so two factors of 2^120 keep
// every product under 2^240. An IBC voucher is minted at whatever amount the
// counterparty chain says (ICS20 amounts go to 2^256), so without the cap a
// pool seeded with a huge voucher made the EndBlocker's withdrawal payout
// panic: a permanent halt from two ordinary messages. 2^120 is about 1.3e36
// base units: no real asset is near it.
var MaxPoolAmount = math.NewIntFromBigInt(new(big.Int).Lsh(big.NewInt(1), 120))

// WithinPoolCap reports whether a is no more than MaxPoolAmount.
func WithinPoolCap(a math.Int) bool {
	return !a.IsNil() && !a.GT(MaxPoolAmount)
}
