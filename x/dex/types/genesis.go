package types

import (
	"fmt"
	"strings"

	"cosmossdk.io/math"

	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
	"github.com/earth-network/earth/zk/privacy"
)

// DefaultGenesis returns the default genesis state
func DefaultGenesis() *GenesisState {
	return &GenesisState{
		Params:           DefaultParams(),
		PoolMap:          []Pool{},
		PendingLpRewards: math.ZeroInt(),
		VolumeIndex:      math.ZeroInt(),
		DailyFeeVolume:   math.ZeroInt(),
	}
}

// Validate performs basic genesis state validation returning an error upon any
// failure.
func (gs GenesisState) Validate() error {
	poolIndexMap := make(map[string]struct{})
	// Every pool is the hub against one spoke token, and a spoke has one pool:
	// swaps and quotes find a pool by its token denom, so a second pool for the
	// same token is unreachable and its reserves unaccounted for.
	tokenPool := make(map[string]uint64)
	hubDenom := ""

	for _, elem := range gs.PoolMap {
		index := fmt.Sprint(elem.PoolId)
		if _, ok := poolIndexMap[index]; ok {
			return fmt.Errorf("duplicated index for pool")
		}
		poolIndexMap[index] = struct{}{}
		// See SetPool: an LP share denom on the spoke side makes the module's
		// own share holdings read as a surplus and halts the chain from the
		// EndBlocker. Refusing it here means a bad genesis fails to start
		// rather than starting and stopping on the first block.
		if IsLPShareDenom(elem.ReserveToken.Denom) {
			return fmt.Errorf("pool %d: %s is an lp share denom and cannot be a pool asset",
				elem.PoolId, elem.ReserveToken.Denom)
		}
		if IsLPShareDenom(elem.ReserveErth.Denom) {
			return fmt.Errorf("pool %d: %s is an lp share denom and cannot be a pool asset",
				elem.PoolId, elem.ReserveErth.Denom)
		}
		// Reserves must be real numbers before anything prices against them.
		// A nil math.Int survives proto import and panics on first use rather
		// than erroring — payoutUnbonding multiplies by ReserveErth.Amount, and
		// the swap maths divides by both — so a node importing such a genesis
		// dies with no diagnosis. CheckVolumeAccounting already guards
		// VolumeWeight.IsNil() for exactly this reason; the reserves had no
		// equivalent.
		//
		// Zero is allowed, negative is not. Any pool can be drained to 0/0 by
		// withdrawing every share (and a POL schedule that keeps its token
		// side retires the hub side to zero), and a chain's own export must
		// pass its own validation or one permissionless pool blocks every
		// export -> relaunch (audit 4, C4). A drained pool has no shares, so
		// nothing prices against it: the next deposit re-seeds it (deposit,
		// total == 0) and a swap against it rounds to zero and is refused.
		//
		// Above the pool cap is refused: past it the share and swap maths can
		// overflow math.Int (types.MaxPoolAmount).
		if elem.ReserveErth.Amount.IsNil() || elem.ReserveErth.Amount.IsNegative() || !WithinPoolCap(elem.ReserveErth.Amount) {
			return fmt.Errorf("pool %d: reserve_erth must be in [0, %s], got %s",
				elem.PoolId, MaxPoolAmount, elem.ReserveErth.Amount)
		}
		if elem.ReserveToken.Amount.IsNil() || elem.ReserveToken.Amount.IsNegative() || !WithinPoolCap(elem.ReserveToken.Amount) {
			return fmt.Errorf("pool %d: reserve_token must be in [0, %s], got %s",
				elem.PoolId, MaxPoolAmount, elem.ReserveToken.Amount)
		}
		if prev, dup := tokenPool[elem.ReserveToken.Denom]; dup {
			return fmt.Errorf("pools %d and %d both trade %s", prev, elem.PoolId, elem.ReserveToken.Denom)
		}
		tokenPool[elem.ReserveToken.Denom] = elem.PoolId
		if hubDenom == "" {
			hubDenom = elem.ReserveErth.Denom
		}
		if elem.ReserveErth.Denom != hubDenom {
			return fmt.Errorf("pool %d: hub side is %s, other pools use %s",
				elem.PoolId, elem.ReserveErth.Denom, hubDenom)
		}
		if elem.ReserveToken.Denom == hubDenom {
			return fmt.Errorf("pool %d: pairs %s with itself", elem.PoolId, hubDenom)
		}
		if elem.VolumeWeight.IsNil() {
			continue // read as zero on import; see keeper/genesis.go
		}
		if elem.VolumeWeight.IsNegative() {
			return fmt.Errorf("pool %d: volume_weight must not be negative, got %s",
				elem.PoolId, elem.VolumeWeight)
		}
	}

	if a := gs.LiquidityAuction; a != nil {
		if a.ErthForBidders.IsNil() || !a.ErthForBidders.IsValid() || a.ErthForBidders.IsZero() {
			return fmt.Errorf("liquidity auction: erth_for_bidders must be a positive coin")
		}
		if a.ErthForPool.IsNil() || !a.ErthForPool.IsValid() || a.ErthForPool.IsZero() {
			return fmt.Errorf("liquidity auction: erth_for_pool must be a positive coin")
		}
		if a.ErthForBidders.Denom != a.ErthForPool.Denom {
			return fmt.Errorf("liquidity auction: both earmarks must be the hub denom, got %s and %s",
				a.ErthForBidders.Denom, a.ErthForPool.Denom)
		}
		// The two halves must be equal. That equality is the whole reason the
		// pool opens at the price the auction cleared at: bidders pay
		// total_raised for erth_for_bidders, and the pool is seeded with the
		// same ERTH against the same total_raised. Allow them to drift and the
		// pool opens somewhere other than the clearing price, with the gap free
		// to whoever trades first.
		if !a.ErthForBidders.Amount.Equal(a.ErthForPool.Amount) {
			return fmt.Errorf("liquidity auction: earmarks must be equal, got %s and %s",
				a.ErthForBidders, a.ErthForPool)
		}
		if a.Status == AUCTION_STATUS_OPEN && a.BidDenom == "" {
			return fmt.Errorf("liquidity auction: an open auction needs a bid denom")
		}
	}

	seen := make(map[string]struct{}, len(gs.AuctionBids))
	bidTotal := math.ZeroInt()
	for _, b := range gs.AuctionBids {
		// bech32 is case-insensitive: one bidder, one store key.
		if _, ok := seen[strings.ToLower(b.Bidder)]; ok {
			return fmt.Errorf("duplicated auction bid for %s", b.Bidder)
		}
		seen[strings.ToLower(b.Bidder)] = struct{}{}
		if b.Amount.IsNil() || !b.Amount.IsPositive() {
			return fmt.Errorf("auction bid for %s must be positive", b.Bidder)
		}
		bidTotal = bidTotal.Add(b.Amount)
		if b.Claimed && (gs.LiquidityAuction == nil || gs.LiquidityAuction.Status != AUCTION_STATUS_SETTLED) {
			return fmt.Errorf("auction bid for %s is claimed but the auction has not settled", b.Bidder)
		}
	}
	// The bids are what total_raised is the sum of, and every payout divides
	// by it. A total larger than the bids strands the difference's share of the
	// earmark; a smaller one pays bidders out of the pool's reserves, which
	// share the module account. Bids stay on the books after claiming, so the
	// equality holds in every state.
	if a := gs.LiquidityAuction; a != nil {
		raised := a.TotalRaised
		if raised.IsNil() {
			raised = math.ZeroInt()
		}
		if !bidTotal.Equal(raised) {
			return fmt.Errorf("liquidity auction: bids sum to %s, total_raised is %s", bidTotal, raised)
		}
		if !a.Claimed.IsNil() && (a.Claimed.IsNegative() || a.Claimed.GT(a.ErthForBidders.Amount)) {
			return fmt.Errorf("liquidity auction: claimed %s is outside the bidders' earmark %s",
				a.Claimed, a.ErthForBidders.Amount)
		}
	} else if len(gs.AuctionBids) > 0 {
		return fmt.Errorf("%d auction bids with no liquidity auction", len(gs.AuctionBids))
	}

	// A retirement schedule with no pool, or one written twice, would either
	// panic the EndBlocker or retire the position at double speed.
	polSeen := make(map[uint64]struct{}, len(gs.PolBurns))
	for _, b := range gs.PolBurns {
		if _, ok := poolIndexMap[fmt.Sprint(b.PoolId)]; !ok {
			return fmt.Errorf("pol burn: no pool %d", b.PoolId)
		}
		if _, ok := polSeen[b.PoolId]; ok {
			return fmt.Errorf("duplicated pol burn for pool %d", b.PoolId)
		}
		polSeen[b.PoolId] = struct{}{}
		if b.TotalShares.IsNil() || !b.TotalShares.IsPositive() {
			return fmt.Errorf("pol burn for pool %d: total_shares must be positive", b.PoolId)
		}
		if !b.SharesRemaining.IsNil() {
			if b.SharesRemaining.IsNegative() || b.SharesRemaining.GT(b.TotalShares) {
				return fmt.Errorf("pol burn for pool %d: shares_remaining %s is not within total_shares %s",
					b.PoolId, b.SharesRemaining, b.TotalShares)
			}
		}
		if b.DurationSeconds <= 0 {
			return fmt.Errorf("pol burn for pool %d: duration_seconds must be positive", b.PoolId)
		}
		if b.StartTime < 0 {
			return fmt.Errorf("pol burn for pool %d: start_time must not be negative", b.PoolId)
		}
	}

	// The same treatment PolBurns gets, and for a sharper reason: this list had
	// no validation at all, and keeper/genesis.go checked only that the address
	// decoded.
	//
	// Every field here is one the sweep would otherwise trip over at maturity,
	// in the EndBlocker, at a height nobody chose:
	//
	//   - a PoolId with no pool     -> Pool.Get errors
	//   - nil or non-positive shares -> a nil big.Int deref, which PANICS
	//   - a denom that is not this pool's -> burns one pool's supply while
	//     paying out of another's reserves, and trips the invariant pointing at
	//     the wrong module
	//
	// SweepMaturedUnbondings does not halt on any of them — it reports the
	// failure and retries the entry with backoff — but such an entry is a
	// provider's liquidity never returned. Refusing the file is the outcome that
	// loses nobody anything, and it is available here because a genesis is
	// inspected before it is run.
	unbondSeen := make(map[string]struct{}, len(gs.LpUnbondings))
	for _, u := range gs.LpUnbondings {
		if _, ok := poolIndexMap[fmt.Sprint(u.PoolId)]; !ok {
			return fmt.Errorf("lp unbonding for %s: no pool %d", u.Address, u.PoolId)
		}
		// Completion time and pool and address (or a private withdrawal's id)
		// form the store key, so a repeat would silently overwrite rather than
		// restore both.
		k := fmt.Sprintf("%d/%d/%s/%x", u.CompletionTime, u.PoolId, strings.ToLower(u.Address), u.WithdrawalId)
		if _, ok := unbondSeen[k]; ok {
			return fmt.Errorf("duplicated lp unbonding for %s in pool %d at %d",
				u.Address, u.PoolId, u.CompletionTime)
		}
		unbondSeen[k] = struct{}{}
		if u.Shares.Amount.IsNil() || !u.Shares.Amount.IsPositive() {
			return fmt.Errorf("lp unbonding for %s in pool %d: shares must be positive, got %s",
				u.Address, u.PoolId, u.Shares.Amount)
		}
		if want := LPShareDenom(u.PoolId); u.Shares.Denom != want {
			return fmt.Errorf("lp unbonding for %s in pool %d: shares are denominated in %s, not %s",
				u.Address, u.PoolId, u.Shares.Denom, want)
		}
		if u.CompletionTime < 0 {
			return fmt.Errorf("lp unbonding for %s in pool %d: completion_time must not be negative",
				u.Address, u.PoolId)
		}
		// A pc, when present, is where the token leg is minted as a note; a
		// malformed one would fail the payout at maturity, every retry.
		if len(u.Pc) != 0 {
			if _, err := privacy.FieldFromBytes(u.Pc); err != nil {
				return fmt.Errorf("lp unbonding for %s in pool %d: pc: %w", u.Address, u.PoolId, err)
			}
			// Every minted note carries its blind ciphertext (MintNote
			// refuses one without at maturity).
			if err := shieldedtypes.CheckBlindCiphertext("ciphertext", u.Ciphertext); err != nil {
				return fmt.Errorf("lp unbonding for %s in pool %d: %w", u.Address, u.PoolId, err)
			}
		}
		// A private withdrawal: no address, an id (0x00 || a nullifier) as
		// its key, and both legs paid as notes.
		if u.Address == "" {
			if len(u.WithdrawalId) != 33 || u.WithdrawalId[0] != 0 {
				return fmt.Errorf("private lp unbonding in pool %d: withdrawal_id must be 0x00 || 32 bytes", u.PoolId)
			}
			if _, err := privacy.FieldFromBytes(u.ErthPc); err != nil {
				return fmt.Errorf("private lp unbonding in pool %d: erth_pc: %w", u.PoolId, err)
			}
			if err := shieldedtypes.CheckBlindCiphertext("erth_ciphertext", u.ErthCiphertext); err != nil {
				return fmt.Errorf("private lp unbonding in pool %d: %w", u.PoolId, err)
			}
			if len(u.Pc) == 0 {
				return fmt.Errorf("private lp unbonding in pool %d: no pc for the token leg", u.PoolId)
			}
		} else if len(u.WithdrawalId) != 0 || len(u.ErthPc) != 0 || len(u.ErthCiphertext) != 0 {
			return fmt.Errorf("lp unbonding for %s in pool %d: an account's withdrawal carries no withdrawal_id or erth_pc", u.Address, u.PoolId)
		}
	}

	if !gs.PendingLpRewards.IsNil() && gs.PendingLpRewards.IsNegative() {
		return fmt.Errorf("pending_lp_rewards must not be negative, got %s", gs.PendingLpRewards)
	}
	if !gs.VolumeIndex.IsNil() && gs.VolumeIndex.IsNegative() {
		return fmt.Errorf("volume_index must not be negative, got %s", gs.VolumeIndex)
	}
	if !gs.DailyFeeVolume.IsNil() && gs.DailyFeeVolume.IsNegative() {
		return fmt.Errorf("daily_fee_volume must not be negative, got %s", gs.DailyFeeVolume)
	}
	pools := make(map[uint64]struct{}, len(gs.PoolMap))
	for _, p := range gs.PoolMap {
		pools[p.PoolId] = struct{}{}
	}
	stale := make(map[uint64]struct{}, len(gs.PoolStaleDue))
	for _, d := range gs.PoolStaleDue {
		if _, ok := pools[d.PoolId]; !ok {
			return fmt.Errorf("pool_stale_due names pool %d, which does not exist", d.PoolId)
		}
		if _, ok := stale[d.PoolId]; ok {
			return fmt.Errorf("pool_stale_due names pool %d twice", d.PoolId)
		}
		stale[d.PoolId] = struct{}{}
	}
	acc := make(map[uint64]struct{}, len(gs.PriceAccumulators))
	for _, a := range gs.PriceAccumulators {
		if _, ok := pools[a.PoolId]; !ok {
			return fmt.Errorf("price_accumulators names pool %d, which does not exist", a.PoolId)
		}
		if _, ok := acc[a.PoolId]; ok {
			return fmt.Errorf("price_accumulators names pool %d twice", a.PoolId)
		}
		acc[a.PoolId] = struct{}{}
		if a.Cumulative.IsNil() || a.Cumulative.IsNegative() || a.ObservedAt < 0 {
			return fmt.Errorf("price_accumulators: pool %d carries %s at %d", a.PoolId, a.Cumulative, a.ObservedAt)
		}
	}

	return gs.Params.Validate()
}
