// x/shieldedstaking book rules. Most of these started as an auditor's proof
// of concept and now assert the fail-safe outcome.

package app

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/collections"
	"cosmossdk.io/log"
	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	distrkeeper "github.com/cosmos/cosmos-sdk/x/distribution/keeper"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	allocationkeeper "github.com/earth-network/earth/x/allocation/keeper"
	allocationtypes "github.com/earth-network/earth/x/allocation/types"
	earthtypes "github.com/earth-network/earth/x/earth/types"
	shieldedtest "github.com/earth-network/earth/x/shielded/testutil"
	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
	sskeeper "github.com/earth-network/earth/x/shieldedstaking/keeper"
	sstypes "github.com/earth-network/earth/x/shieldedstaking/types"
	"github.com/earth-network/earth/zk/orchard"
	"github.com/earth-network/earth/zk/privacy"
)

// fundPoolDirect mints uerth into the shielded pool (as if shielded) so
// fake-authorized Delegates can release it.
func (e *stakeEnv) fundPoolDirect(amt int64) {
	ctx := e.ctx()
	coins := sdk.NewCoins(sdk.NewInt64Coin("uerth", amt))
	// The pool's account cannot mint (and refuses plain sends): shield.
	require.NoError(e.t, e.app.BankKeeper.MintCoins(ctx, earthtypes.ModuleName, coins))
	require.NoError(e.t, e.app.BankKeeper.SendCoinsFromModuleToAccount(ctx, earthtypes.ModuleName, e.userAddr(), coins))
	_, _, err := e.app.ShieldedKeeper.Shield(ctx, e.userAddr(), coins[0], privacy.FieldBytes(ssDet("audit-fund", uint64(amt))), shieldedtest.BlindCT("audit-fund"))
	require.NoError(e.t, err)
}

// queueDeposit books a deposit of amt uerth at val in its queue, as one made
// before v1.2.1 waited for the epoch end (and as one a validator that cannot
// take a delegation now still does): its ERTH in the module account, the
// derth it bought in the supply.
func (e *stakeEnv) queueDeposit(val sdk.ValAddress, amt int64) uint64 {
	e.t.Helper()
	ctx := e.ctx()
	d := e.exactDerth(val, uint64(amt))
	coins := sdk.NewCoins(sdk.NewInt64Coin("uerth", amt))
	// Into the module account by a path its send restriction admits
	// (distribution's: in and straight out again).
	require.NoError(e.t, e.app.BankKeeper.MintCoins(ctx, earthtypes.ModuleName, coins))
	require.NoError(e.t, e.app.BankKeeper.SendCoinsFromModuleToModule(ctx, earthtypes.ModuleName, distrtypes.ModuleName, coins))
	require.NoError(e.t, e.app.BankKeeper.SendCoinsFromModuleToModule(ctx, distrtypes.ModuleName, sstypes.ModuleName, coins))
	vs, err := e.app.ShieldedStakingKeeper.ValidatorState(ctx, e.valoper(val))
	require.NoError(e.t, err)
	vs.PendingDelegation = vs.PendingDelegation.AddRaw(amt)
	vs.DerthSupply = vs.DerthSupply.Add(math.NewIntFromUint64(d))
	require.NoError(e.t, e.app.ShieldedStakingKeeper.Validators.Set(ctx, e.valoper(val), vs))
	k := e.app.ShieldedStakingKeeper
	require.NoError(e.t, k.AddVintageSupply(ctx, e.valoper(val), k.CurrentVintage(ctx), math.NewIntFromUint64(d)))
	return d
}

// exactDerth is what amt buys at val's live rate now: floor(amt x S / B),
// amt while nothing is outstanding.
func (e *stakeEnv) exactDerth(val sdk.ValAddress, amt uint64) uint64 {
	b, s, err := e.app.ShieldedStakingKeeper.Backing(e.ctx(), e.valoper(val))
	require.NoError(e.t, err)
	if !s.IsPositive() {
		return amt
	}
	return math.NewIntFromUint64(amt).Mul(s).Quo(b).Uint64()
}

// fakeStake is a well-formed stake proof for a handler driven with the ante
// faked (no proof is read): lane A spends two nullifiers of its own (a note
// and the second slot's padding) and creates a note; with credit, the credit lane likewise (a redelegation's).
func fakeStake(label string, credit bool) sstypes.StakeProof {
	z := make([]byte, 32)
	p := sstypes.StakeProof{Anchor: z, DebtRoot: z,
		Nullifiers:      [][]byte{privacy.FieldBytes(ssDet("fake-snf/"+label, 0)), privacy.FieldBytes(ssDet("fake-snf/"+label, 2))},
		GroundworksTags: [][]byte{privacy.FieldBytes(ssDet("fake-sgw/"+label, 0)), privacy.FieldBytes(ssDet("fake-sgw/"+label, 2))},
		Commitment:      privacy.FieldBytes(ssDet("fake-scm/"+label, 0)), Ciphertext: shieldedtest.StakeCT("fake/" + label),
		CreditNullifier: z, CreditCommitment: z, CreditGroundworksTag: z, VoteTag: z, CreditVoteTag: z, PendingKey: z,
		Rk: orchard.PointBytes(orchard.GSpend), SpendAuthSig: make([]byte, orchard.SpendAuthSigSize)}
	if credit {
		p.CreditNullifier = privacy.FieldBytes(ssDet("fake-snf/"+label, 1))
		p.CreditGroundworksTag = privacy.FieldBytes(ssDet("fake-sgw/"+label, 1))
		p.CreditCommitment = privacy.FieldBytes(ssDet("fake-scm/"+label, 1))
		p.CreditCiphertext = shieldedtest.StakeCT("fake-cr/" + label)
	}
	return p
}

func fakeDelegateMsg(valoper string, amt uint64, label string) *sstypes.MsgDelegate {
	return &sstypes.MsgDelegate{
		Bundle:    stubBundle(label, shieldedtypes.ValueBalance{Denom: "uerth", Amount: amt + 1}),
		Amount:    amt,
		Derth:     amt,
		Validator: valoper,
		Stake:     fakeStake("audit/"+label, false),
	}
}

// tryFakeDelegate runs MsgDelegate's ante action directly (proofs faked).
func (e *stakeEnv) tryFakeDelegate(m *sstypes.MsgDelegate) (*sstypes.MsgDelegateResponse, error) {
	res, err := sskeeper.NewActionHandler(e.app.ShieldedStakingKeeper).ExecutePrivateAction(e.fakeAuthorized(m), m, nil)
	if err != nil {
		return nil, err
	}
	return res.(*sstypes.MsgDelegateResponse), nil
}

// fakeDelegate drives MsgDelegate's ante action (proofs faked) for amt uerth,
// crediting exactly what it buys (the action runs on the state it was
// quoted on: no margin needed).
func (e *stakeEnv) fakeDelegate(val sdk.ValAddress, amt uint64, label string) *sstypes.MsgDelegateResponse {
	m := fakeDelegateMsg(e.valoper(val), amt, label)
	m.Derth = e.exactDerth(val, amt)
	m.Vintage = e.app.ShieldedStakingKeeper.CurrentVintage(e.ctx()) // a delegation credits the current vintage
	res, err := e.tryFakeDelegate(m)
	require.NoError(e.t, err)
	return res
}

// F0: an all-uppercase bech32 alias of a validator's operator address was a
// second book over the same SDK delegation; 1uerth of alias derth undelegated
// everyone's stake. Every entry point must now refuse a non-canonical string.
func TestValoperCaseAliasDrainsDelegation(t *testing.T) {
	e := initStakeEnv(t)
	e.fundPoolDirect(10_000 * ssErth)
	v, _ := e.createValidator(1000 * ssErth)
	e.next(5 * time.Second)
	e.fakeDelegate(v, uint64(1_000*ssErth), "victim")
	e.next(25 * time.Hour)
	canon := e.valoper(v)
	before := e.modDelegation(v)
	require.True(t, before.IsPositive())

	for _, alias := range []string{strings.ToUpper(canon), canon[:5] + strings.ToUpper(canon[5:8]) + canon[8:]} {
		m := fakeDelegateMsg(alias, 1, "atk")
		require.Error(t, m.ValidateBasic(), alias)
		srv := sskeeper.NewMsgServerImpl(e.app.ShieldedStakingKeeper)
		_, err := srv.Delegate(e.fakeAuthorized(m), m)
		require.Error(t, err)
		_, err = sskeeper.NewActionHandler(e.app.ShieldedStakingKeeper).CheckPrivateAction(e.ctx(), m)
		require.Error(t, err)

		u := &sstypes.MsgUndelegate{Validator: alias, Amount: 1,
			Stake: fakeStake("atk", false),
			Pc:    privacy.FieldBytes(ssDet("atk-pc", 1)), Ciphertext: shieldedtest.BlindCT("payout")}
		require.Error(t, u.ValidateBasic())
		_, err = srv.Undelegate(e.fakeAuthorized(u), u)
		require.Error(t, err)

		_, _, err = e.app.ShieldedStakingKeeper.Backing(e.ctx(), alias)
		require.Error(t, err)

		for _, msg := range []interface{ ValidateBasic() error }{
			&sstypes.MsgRestake{Validator: alias},
			&sstypes.MsgStakeVote{Validator: alias, Weight: 1},
		} {
			require.Error(t, msg.ValidateBasic(), "%T", msg)
		}
		_, err = sskeeper.NewQueryServerImpl(e.app.ShieldedStakingKeeper).Validator(e.ctx(), &sstypes.QueryValidatorRequest{Validator: alias})
		require.Error(t, err)
	}
	has, err := e.app.ShieldedStakingKeeper.Validators.Has(e.ctx(), strings.ToUpper(canon))
	require.NoError(t, err)
	require.False(t, has, "no alias book was created")
	e.next(25 * time.Hour)
	require.True(t, e.modDelegation(v).GTE(before), "the honest delegation is intact")
}

// F0 at genesis: a book keyed by a non-canonical validator string is refused.
func TestGenesisRefusesNonCanonicalValoper(t *testing.T) {
	var err error
	defer func() {
		r := recover()
		require.NotNil(t, r, "InitChain refuses it")
		require.Contains(t, fmt.Sprint(r), "not canonical")
	}()
	_, err = initStakeEnvWith(t, func(appState map[string]json.RawMessage, op sdk.AccAddress) {
		var gs map[string]any
		require.NoError(t, json.Unmarshal(appState[sstypes.ModuleName], &gs))
		gs["validators"] = []any{map[string]any{
			"validator": strings.ToUpper(sdk.ValAddress(op).String()), "pending_delegation": "0",
			"pending_undelegation": "0", "epoch_rate": "1.000000000000000000", "derth_supply": "0",
		}}
		bz, err := json.Marshal(gs)
		require.NoError(t, err)
		appState[sstypes.ModuleName] = bz
	})
	require.ErrorContains(t, err, "not canonical")
	panic(err)
}

// F1: with more books than one block processes, the books past the cap
// starved for ever (the epoch end walked from the first key each time). The
// sweep now goes on from a cursor in the following blocks: every book is
// processed within ceil(books / EpochValidatorLimit) blocks of the epoch end.
func TestEpochValidatorStarvation(t *testing.T) {
	e := initStakeEnv(t)
	e.fundPoolDirect(10_000 * ssErth)

	var vals []sdk.ValAddress
	for i := 0; i < sstypes.EpochValidatorLimit+5; i++ {
		v, _ := e.createValidator(1) // 1uerth self-bond: unbonded, not jailed
		vals = append(vals, v)
	}
	e.next(5 * time.Second)
	// Queues to delegate (deposits bond at once; a queue is what the sweep
	// delegates: rewards, a redelegation's queued part).
	for _, v := range vals {
		e.queueDeposit(v, ssErth) // the minimum: 1 ERTH
	}
	sort.Slice(vals, func(i, j int) bool { return e.valoper(vals[i]) < e.valoper(vals[j]) })
	victim := vals[len(vals)-1] // sorts last
	e.queueDeposit(victim, 1_000*ssErth)

	e.next(25 * time.Hour) // epoch end: the first EpochValidatorLimit books
	sweep, err := e.app.ShieldedStakingKeeper.EpochSweep.Get(e.ctx())
	require.NoError(t, err)
	require.True(t, sweep.Active, "the sweep goes on next block")
	require.True(t, e.modDelegation(vals[0]).IsPositive())
	require.True(t, e.modDelegation(victim).IsZero(), "not yet: past the cap")

	e.next(5 * time.Second) // the rest
	sweep, err = e.app.ShieldedStakingKeeper.EpochSweep.Get(e.ctx())
	require.NoError(t, err)
	require.False(t, sweep.Active, "the sweep reached the last book")
	for _, v := range vals {
		require.True(t, e.modDelegation(v).IsPositive(), e.valoper(v))
	}
	require.True(t, e.modDelegation(victim).GTE(math.NewInt(1_000*ssErth)))
	require.True(t, e.state(victim).PendingDelegation.LT(math.NewInt(ssErth)), "only rewards stay queued")
	require.NoError(t, e.app.ShieldedStakingKeeper.AssertInvariants(e.ctx()))
}

// F1: books can no longer be created for dust: a delegation below
// min_delegation (1 ERTH), or one that would mint less than min_delegation
// derth, is refused.
func TestMinDelegation(t *testing.T) {
	e := initStakeEnv(t)
	// Set a 1 ERTH minimum delegation to test enforcement (earth-3 default is 0).
	p, err := e.app.ShieldedStakingKeeper.Params.Get(e.ctx())
	require.NoError(t, err)
	p.MinDelegation = math.NewInt(ssErth)
	require.NoError(t, e.app.ShieldedStakingKeeper.Params.Set(e.ctx(), p))
	e.fundPoolDirect(10_000 * ssErth)
	v, _ := e.createValidator(1)
	e.next(5 * time.Second)
	m := fakeDelegateMsg(e.valoper(v), uint64(ssErth)-1, "dust")
	_, err = e.tryFakeDelegate(m)
	require.ErrorContains(t, err, "at least")
	_, err = sskeeper.NewActionHandler(e.app.ShieldedStakingKeeper).CheckPrivateAction(e.ctx(), m)
	require.ErrorContains(t, err, "at least")
	has, err := e.app.ShieldedStakingKeeper.Validators.Has(e.ctx(), e.valoper(v))
	require.NoError(t, err)
	require.False(t, has)
}

// F2: the snapshot a deposit takes when it activates voting walked every
// book (a reward computation each) inside the deposit tx: enough books made
// every such deposit run out of gas. It is O(1) now: the same gas with 1
// book or 60.
func TestSnapshotGasIndependentOfBooks(t *testing.T) {
	gasWith := func(books int) uint64 {
		e := initStakeEnv(t)
		e.fundPoolDirect(10_000 * ssErth)
		for i := 0; i < books; i++ {
			v, _ := e.createValidator(1)
			e.next(5 * time.Second)
			e.fakeDelegate(v, uint64(ssErth), fmt.Sprintf("g-%d", i))
		}
		e.next(25 * time.Hour)
		e.next(5 * time.Second)
		prop := e.submitProposal()
		k := e.app.ShieldedStakingKeeper
		ctx := e.ctx()
		snap, err := k.Snapshots.Get(ctx, prop)
		require.NoError(t, err)
		require.NoError(t, k.Snapshots.Remove(ctx, prop))
		require.NoError(t, k.SnapshotsBySeq.Remove(ctx, collections.Join(snap.Seq, prop)))
		gctx := ctx.WithGasMeter(storetypes.NewGasMeter(1 << 40))
		require.NoError(t, k.GovHooks().AfterProposalDeposit(gctx, prop, nil))
		require.True(t, must(k.Snapshots.Has(gctx, prop)))
		return gctx.GasMeter().GasConsumed()
	}
	one, sixty := gasWith(1), gasWith(60)
	t.Logf("snapshot gas: 1 book %d, 60 books %d", one, sixty)
	require.Equal(t, one, sixty)
	require.Less(t, sixty, uint64(100_000))
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// F3: zero-height export withdrew the module's rewards unbooked and zeroed
// the SDK unbonding entries' creation heights under the module's records,
// so the exported genesis failed x/shieldedstaking's InitGenesis invariants.
// Now the rewards are booked into the queues first and the records follow
// the reset: the export re-imports, and the unbonding still pays.
func TestZeroHeightExportBreaksInvariants(t *testing.T) {
	e := initStakeEnv(t)
	e.fundPoolDirect(10_000 * ssErth)
	v, _ := e.createValidator(1000 * ssErth)
	e.next(5 * time.Second)
	res := e.fakeDelegate(v, uint64(1_000*ssErth), "z")
	e.next(25 * time.Hour)
	// an unbonding in flight across the export
	u := &sstypes.MsgUndelegate{Validator: e.valoper(v), Amount: res.Derth / 4,
		Stake: fakeStake("audit-pc/z", false),
		Pc:    privacy.FieldBytes(ssDet("audit-pc/z", 1)), Ciphertext: shieldedtest.BlindCT("payout")}
	_, err := sskeeper.NewMsgServerImpl(e.app.ShieldedStakingKeeper).Undelegate(e.fakeAuthorized(u), u)
	require.NoError(t, err)
	e.next(25 * time.Hour)
	for i := 0; i < 20; i++ {
		e.next(5 * time.Second)
	}
	require.True(t, e.pendingRewards(v).IsPositive())
	require.NoError(t, e.app.ShieldedStakingKeeper.AssertInvariants(e.ctx()))

	// prep alone keeps the books whole
	ctx, _ := e.ctx().CacheContext()
	e.app.prepForZeroHeightGenesis(ctx, nil)
	require.NoError(t, e.app.ShieldedStakingKeeper.AssertInvariants(ctx))

	// and the export re-imports
	exported, err := e.app.ExportAppStateAndValidators(true, nil, nil)
	require.NoError(t, err)
	var appState map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(exported.AppState, &appState))
	fresh := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true, simtestutil.AppOptionsMap{flags.FlagHome: t.TempDir()},
		baseapp.SetChainID(ssChainID))
	fctx := fresh.NewUncachedContext(false, cmtproto.Header{ChainID: ssChainID, Height: 1, Time: e.now})
	_, err = fresh.ModuleManager.InitGenesis(fctx, fresh.AppCodec(), appState)
	require.NoError(t, err, "InitGenesis runs AssertInvariants")
	require.NoError(t, fresh.ShieldedStakingKeeper.AssertInvariants(fctx))
	var rec sstypes.UnbondRecord
	require.NoError(t, fresh.ShieldedStakingKeeper.UnbondRecords.Walk(fctx, nil,
		func(_ collections.Pair[string, uint64], r sstypes.UnbondRecord) (bool, error) {
			rec = r
			return true, nil
		}))
	require.Equal(t, sstypes.UNBOND_STATUS_UNBONDING, rec.Status)
	require.Zero(t, rec.CreationHeight)
	gs, err := fresh.ShieldedStakingKeeper.ExportGenesis(fctx)
	require.NoError(t, err)
	q := math.ZeroInt()
	for _, b := range gs.Validators {
		q = q.Add(b.PendingDelegation)
	}
	require.True(t, q.IsPositive(), "the withdrawn rewards are queued")
}

// F5: a book whose last derth left kept the rewards its delegation earned
// after the last notes were minted (and any donation), with no derth against
// them: the next delegator minted at rate 1 and took them. Now a delegation
// to such a book is refused until the epoch end settles it: the last records
// take the whole delegation, and what is left queued goes to the community
// pool; the book empties and is removed.
func TestOrphanBackingNotCaptured(t *testing.T) {
	e := initStakeEnv(t)
	e.fundPoolDirect(10_000 * ssErth)
	v, _ := e.createValidator(1000 * ssErth)
	e.next(5 * time.Second)
	res := e.fakeDelegate(v, uint64(100*ssErth), "o")
	e.next(25 * time.Hour)
	srv := sskeeper.NewMsgServerImpl(e.app.ShieldedStakingKeeper)
	u := &sstypes.MsgUndelegate{Validator: e.valoper(v), Amount: res.Derth,
		Stake: fakeStake("audit-pc/o", false),
		Pc:    privacy.FieldBytes(ssDet("audit-pc/o", 1)), Ciphertext: shieldedtest.BlindCT("payout")}
	ures, err := srv.Undelegate(e.fakeAuthorized(u), u)
	require.NoError(t, err)
	for i := 0; i < 10; i++ {
		e.next(5 * time.Second)
	}
	b, s, err := e.app.ShieldedStakingKeeper.Backing(e.ctx(), e.valoper(v))
	require.NoError(t, err)
	require.True(t, s.IsZero())
	require.True(t, b.IsPositive(), "rewards accrued after the last notes were minted")
	m := fakeDelegateMsg(e.valoper(v), uint64(ssErth), "late")
	_, err = e.tryFakeDelegate(m)
	require.ErrorContains(t, err, "settling")

	e.next(25 * time.Hour) // the epoch end settles the book
	require.True(t, e.modDelegation(v).IsZero(), "the whole delegation went out with the last record")
	vs, err := e.app.ShieldedStakingKeeper.Validators.Get(e.ctx(), e.valoper(v))
	require.NoError(t, err)
	require.True(t, vs.DerthSupply.IsZero() && vs.PendingDelegation.IsZero() && vs.PendingUndelegation.IsZero(), "the book is empty (retained for monotonic BookScale)")
	var rec sstypes.UnbondRecord
	require.NoError(t, e.app.ShieldedStakingKeeper.UnbondRecords.Walk(e.ctx(), nil,
		func(_ collections.Pair[string, uint64], r sstypes.UnbondRecord) (bool, error) {
			rec = r
			return true, nil
		}))
	require.Equal(t, math.NewIntFromUint64(ures.Value), rec.Requested)
	require.True(t, rec.Undelegated.GT(rec.Requested), "the last holders take what their stake earned")
	e.invariants()

	// a new delegator starts at rate 1 with nothing to capture
	e.fakeDelegate(v, uint64(ssErth), "fresh")
	b, s, err = e.app.ShieldedStakingKeeper.Backing(e.ctx(), e.valoper(v))
	require.NoError(t, err)
	require.Equal(t, b, s)
}

// F7: an operator that removed its whole self-bond had its reward escrow
// frozen for as long as any private derth stayed delegated to its validator
// (x/staking keeps the validator until no delegation is left). Now the
// escrow is paid out once the unbonding time has passed.
func TestEscrowReleasedOnRetirement(t *testing.T) {
	e := initStakeEnv(t)
	e.fundPoolDirect(10_000 * ssErth)
	vB, vBKey := e.createValidator(1000 * ssErth)
	e.next(5 * time.Second)
	e.fakeDelegate(vB, uint64(10*ssErth), "dust-forever")
	e.next(25 * time.Hour)
	opB, escB, valoper := sdk.AccAddress(vB), sstypes.RewardEscrowAddress(vB), e.valoper(vB)
	bal := func(a sdk.AccAddress) math.Int { return e.app.BankKeeper.GetBalance(e.ctx(), a, "uerth").Amount }
	d, err := e.app.StakingKeeper.GetDelegation(e.ctx(), opB, vB)
	require.NoError(t, err)
	val, err := e.app.StakingKeeper.GetValidator(e.ctx(), vB)
	require.NoError(t, err)
	e.next(time.Hour)
	fb := e.run(e.signedTx(vBKey, 400_000, 5_000, stakingtypes.NewMsgUndelegate(e.bech(opB), valoper,
		sdk.NewCoin("uerth", val.TokensFromShares(d.Shares).TruncateInt()))))
	require.Equal(t, uint32(0), fb.Code, fb.Log)
	held := bal(escB)
	require.True(t, held.IsPositive())
	op0 := bal(opB)
	var released bool
	for i := 0; i < 25 && !released; i++ {
		r := e.next(24 * time.Hour)
		for _, ev := range eventsOf(r.Events, sstypes.EventTypeEscrowReleased) {
			released = released || ev["validator"] == valoper
		}
	}
	require.True(t, released, "escrow released after retirement")
	_, err = e.app.StakingKeeper.GetValidator(e.ctx(), vB)
	require.NoError(t, err, "the validator lives on: private derth is still delegated to it")
	require.True(t, bal(escB).IsZero())
	require.True(t, bal(opB).Sub(op0).GTE(held), "paid to the operator")
	has, err := e.app.ShieldedStakingKeeper.RewardEscrows.Has(e.ctx(), escB)
	require.NoError(t, err)
	require.True(t, has, "still recorded: the validator exists")
	e.invariants()
}

// F9 (then on positions): a Groundworks vote that weighs nothing at its
// validator is refused, in the ante.
func TestGroundworksVoteNeedsWeight(t *testing.T) {
	e := initStakeEnv(t)
	k := e.app.ShieldedStakingKeeper
	gov := authtypes.NewModuleAddress("gov")
	_, err := allocationkeeper.NewMsgServerImpl(e.app.AllocationKeeper).AddAddressOption(e.ctx(), &allocationtypes.MsgAddAddressOption{
		Submitter: e.bech(gov), Stream: allocationtypes.STREAM_ID_GROUNDWORKS, Description: "a public good", Recipient: e.bech(e.userAddr()),
	})
	require.NoError(t, err)
	e.next(5 * time.Second)
	ctx := e.ctx()
	v := e.valoper(e.genesisValidator())
	vs, err := k.ValidatorState(ctx, v)
	require.NoError(t, err)
	vs.EpochRate = math.LegacyNewDecWithPrec(1, 18) // weight floors to zero
	require.NoError(t, k.Validators.Set(ctx, v, vs))
	st := fakeStake("no-weight", false)
	st.VoteTag, st.VoteWeight = privacy.FieldBytes(ssDet("no-weight-tag", 0)), uint64(ssErth)
	m := &sstypes.MsgRestake{Validator: v, Stake: st, GroundworksSplit: []allocationtypes.AllocationWeight{{OptionId: 1, Percent: 100}}}
	_, err = sskeeper.NewActionHandler(k).CheckPrivateAction(ctx, m)
	require.ErrorIs(t, err, allocationtypes.ErrNoWeight)
}

// F5, legacy books: a delegation with no derth and no record against it (as
// the old epoch end could leave) is undelegated into an orphan record, whose
// payout goes to the community pool when it matures; the book is removed.
func TestOrphanDelegationToCommunityPool(t *testing.T) {
	e := initStakeEnv(t)
	e.fundPoolDirect(10_000 * ssErth)
	v, _ := e.createValidator(1000 * ssErth)
	e.next(5 * time.Second)
	e.fakeDelegate(v, uint64(5*ssErth), "legacy")
	e.next(25 * time.Hour)
	k := e.app.ShieldedStakingKeeper
	ctx := e.ctx()
	vs, err := k.ValidatorState(ctx, e.valoper(v))
	require.NoError(t, err)
	require.NoError(t, k.AddVintageSupply(ctx, e.valoper(v), k.CurrentVintage(ctx), vs.DerthSupply.Neg()))
	vs.DerthSupply = math.ZeroInt() // nobody holds derth/v any more
	require.NoError(t, k.Validators.Set(ctx, e.valoper(v), vs))
	orphan := e.modDelegation(v)
	require.True(t, orphan.IsPositive())

	e.next(25 * time.Hour)
	require.True(t, e.modDelegation(v).IsZero())
	pool0, err := e.app.DistrKeeper.FeePool.Get(e.ctx())
	require.NoError(t, err)
	e.invariants()
	for i := 0; i < 23; i++ {
		e.next(24 * time.Hour)
	}
	e.invariants()
	n := 0
	require.NoError(t, k.UnbondRecords.Walk(e.ctx(), nil, func(collections.Pair[string, uint64], sstypes.UnbondRecord) (bool, error) {
		n++
		return false, nil
	}))
	require.Zero(t, n, "the orphan record was swept")
	vs, err = k.Validators.Get(e.ctx(), e.valoper(v))
	require.NoError(t, err)
	require.True(t, vs.DerthSupply.IsZero() && vs.PendingDelegation.IsZero() && vs.PendingUndelegation.IsZero())
	pool1, err := e.app.DistrKeeper.FeePool.Get(e.ctx())
	require.NoError(t, err)
	require.True(t, pool1.CommunityPool.AmountOf("uerth").Sub(pool0.CommunityPool.AmountOf("uerth")).GTE(math.LegacyNewDecFromInt(orphan)))
}

// F4: a donation to a validator's rewards pool (MsgDepositValidatorRewardsPool)
// raises the rate of its derth. Against a book reduced to 1 derth it made
// the next delegation round to almost nothing, the loss going to the 1
// derth's holder. v1.6.0 removed the min_delegation floor in favor of
// per-vintage scaling; checkCredit still refuses both a zero-derth round-down
// and any pre-donation quote whose credited derth exceeds what the inflated
// rate buys, so a delegation is refused rather than silently rounded away.
func TestDonationInflationHarmless(t *testing.T) {
	e := initStakeEnv(t)
	e.fundPoolDirect(10_000 * ssErth)
	v, _ := e.createValidator(1000 * ssErth)
	e.next(5 * time.Second)
	res := e.fakeDelegate(v, uint64(ssErth), "atk")
	e.next(25 * time.Hour)
	srv := sskeeper.NewMsgServerImpl(e.app.ShieldedStakingKeeper)
	u := &sstypes.MsgUndelegate{Validator: e.valoper(v), Amount: res.Derth - 1,
		Stake: fakeStake("audit-pc/atk", false),
		Pc:    privacy.FieldBytes(ssDet("audit-pc/atk", 1)), Ciphertext: shieldedtest.BlindCT("payout")}
	_, err := srv.Undelegate(e.fakeAuthorized(u), u)
	require.NoError(t, err)
	e.next(25 * time.Hour)
	require.Equal(t, math.OneInt(), e.app.ShieldedStakingKeeper.Supply(e.ctx(), e.valoper(v)))
	_, err = distrkeeper.NewMsgServerImpl(e.app.DistrKeeper).DepositValidatorRewardsPool(e.ctx(), &distrtypes.MsgDepositValidatorRewardsPool{
		Depositor: e.bech(e.userAddr()), ValidatorAddress: e.valoper(v), Amount: sdk.NewCoins(sdk.NewInt64Coin("uerth", 1_000*ssErth)),
	})
	require.NoError(t, err)
	e.next(5 * time.Second)
	b, s, err := e.app.ShieldedStakingKeeper.Backing(e.ctx(), e.valoper(v))
	require.NoError(t, err)
	t.Logf("after the donation: backing %s for %s derth", b, s)
	require.True(t, b.GT(math.NewInt(1000)))

	// A pre-donation 1:1 quote is refused because the inflated rate buys far fewer derth than it credits.
	m := fakeDelegateMsg(e.valoper(v), uint64(100*ssErth), "victim")
	_, err = e.tryFakeDelegate(m)
	require.ErrorContains(t, err, "it credits")
	// Even with v1.6.0's zero min_delegation, a delegation too small to buy 1 derth is refused rather than rounded to 0.
	p, err := e.app.ShieldedStakingKeeper.Params.Get(e.ctx())
	require.NoError(t, err)
	p.MinDelegation = math.ZeroInt()
	require.NoError(t, e.app.ShieldedStakingKeeper.Params.Set(e.ctx(), p))
	tiny := fakeDelegateMsg(e.valoper(v), 100, "tiny")
	tiny.Derth = 1
	_, err = e.tryFakeDelegate(tiny)
	require.ErrorContains(t, err, "buys 0 derth")
	// a delegation that mints enough loses under a millionth to rounding
	big := b.MulRaw(ssErth).Add(b).Uint64()
	e.fundPoolDirect(int64(big) + ssErth)
	vr := e.fakeDelegate(v, big, "big")
	b2, s2, err := e.app.ShieldedStakingKeeper.Backing(e.ctx(), e.valoper(v))
	require.NoError(t, err)
	value := math.NewIntFromUint64(vr.Derth).Mul(b2).Quo(s2)
	loss := math.NewIntFromUint64(big).Sub(value)
	require.True(t, loss.MulRaw(ssErth).LTE(math.NewIntFromUint64(big)), "loss %s of %d", loss, big)
}

// AUDIT3 D: a validator's unbond records can be many, and walking all of them
// twice per validator at the epoch end (orphan sweep, orphan check) would make
// its cost grow with them. Orphans are indexed: the epoch end's cost does not
// grow with a validator's records.
func TestEpochEndCostIndependentOfUnclaimedRecords(t *testing.T) {
	e := initStakeEnv(t)
	vB, _ := e.createValidator(1000 * ssErth)
	e.next(5 * time.Second)
	e.shield(uint64(5_000 * ssErth))
	e.shield(uint64(100 * ssErth))
	e.delegate(vB, uint64(2_000*ssErth))
	e.days(1)
	valoper := e.valoper(vB)

	epochEndGas := func(n int) uint64 {
		cc, _ := e.ctx().CacheContext()
		for i := 0; i < n; i++ {
			r := sstypes.UnbondRecord{
				Validator: valoper, Epoch: 1_000_000 + uint64(i), Status: sstypes.UNBOND_STATUS_MATURED,
				Requested: math.OneInt(), Target: math.OneInt(), Undelegated: math.OneInt(),
				Payout: math.OneInt(), Outstanding: math.OneInt(), Paid: math.ZeroInt(),
			}
			require.NoError(t, e.app.ShieldedStakingKeeper.UnbondRecords.Set(cc, collections.Join(valoper, r.Epoch), r))
		}
		ep, err := e.app.ShieldedStakingKeeper.Epoch.Get(cc)
		require.NoError(t, err)
		ctx := cc.WithBlockTime(time.Unix(ep.EndTime, 0)).WithGasMeter(storetypes.NewGasMeter(1 << 60))
		require.NoError(t, e.app.ShieldedStakingKeeper.EndBlocker(ctx))
		return ctx.GasMeter().GasConsumed()
	}
	// Both past InvariantBookLimit, so the (bounded) invariant check costs
	// the same in each.
	few, many := epochEndGas(sstypes.InvariantBookLimit+100), epochEndGas(sstypes.InvariantBookLimit+5_100)
	t.Logf("epoch end gas: %d records %d, %d records %d", sstypes.InvariantBookLimit+100, few,
		sstypes.InvariantBookLimit+5_100, many)
	require.InDelta(t, float64(few), float64(many), 5_000)
}

// Audit 6 C-L2 (then on positions): a Groundworks vote weighs at most
// 2^63-1 derth, a stake note's bound, as genesis requires; its weight is a
// public u64, so the bound is the chain's.
func TestGroundworksVoteNoteBound(t *testing.T) {
	g := initGwEnv(t)
	_, err := g.tryCastGw(g.v, ^uint64(0)-1, g.split(100), nil)
	require.ErrorIs(t, err, sstypes.ErrAmount)
}

// Audit 6 C-L1: a slash of a validator with no private stake writes no book.
func TestSlashWithoutBookWritesNone(t *testing.T) {
	e := initStakeEnv(t)
	v, _ := e.createValidator(1000 * ssErth)
	e.next(5 * time.Second)
	k := e.app.ShieldedStakingKeeper
	has, err := k.Validators.Has(e.ctx(), e.valoper(v))
	require.NoError(t, err)
	require.False(t, has)
	val, err := e.app.StakingKeeper.GetValidator(e.ctx(), v)
	require.NoError(t, err)
	cons, err := val.GetConsAddr()
	require.NoError(t, err)
	power := val.ConsensusPower(e.app.StakingKeeper.PowerReduction(e.ctx()))
	_, err = e.app.StakingKeeper.Slash(e.ctx(), cons, e.height, power, math.LegacyNewDecWithPrec(1, 2))
	require.NoError(t, err)
	e.next(5 * time.Second)
	has, err = k.Validators.Has(e.ctx(), e.valoper(v))
	require.NoError(t, err)
	require.False(t, has, "no book for a validator with no private stake")
}

// Re-audit R8: x/staking's governance lowers max_entries under the floor the
// module checked at genesis. The epoch end reports it, defers the
// undelegation that would not fit (its record stays PENDING) instead of
// failing the validator's whole book, and settles it once there is room.
func TestEpochEndDefersUndelegationPastMaxEntries(t *testing.T) {
	e := initStakeEnv(t)
	vB, _ := e.createValidator(1000 * ssErth)
	e.next(5 * time.Second)
	e.shield(uint64(5_000 * ssErth))
	e.shield(uint64(100 * ssErth))
	dn := e.delegate(vB, uint64(2_000*ssErth))
	e.days(1)
	un1 := e.undelegate(vB, dn, uint64(500*ssErth))
	dn = e.unspentStake(dn.denom)
	e.days(1)
	require.Equal(t, sstypes.UNBOND_STATUS_UNBONDING, e.record(vB, un1.epoch).Status)

	sp, err := e.app.StakingKeeper.GetParams(e.ctx())
	require.NoError(t, err)
	old := sp.MaxEntries
	sp.MaxEntries = 1
	require.NoError(t, e.app.StakingKeeper.SetParams(e.ctx(), sp))

	un2 := e.undelegate(vB, dn, uint64(300*ssErth))
	r := e.next(24 * time.Hour)
	deferred := false
	for _, ev := range eventsOf(r.Events, sstypes.EventTypeUnbondingDeferred) {
		deferred = deferred || ev[sstypes.AttributeKeyValidator] == e.valoper(vB)
	}
	require.True(t, deferred, "undelegation deferred")
	floor := false
	for _, ev := range eventsOf(r.Events, sstypes.EventTypeEpochFailure) {
		floor = floor || ev[sstypes.AttributeKeyStage] == "unbonding_floor"
	}
	require.True(t, floor, "floor violation reported")
	require.Equal(t, sstypes.UNBOND_STATUS_PENDING, e.record(vB, un2.epoch).Status)

	sp.MaxEntries = old
	require.NoError(t, e.app.StakingKeeper.SetParams(e.ctx(), sp))
	e.days(1)
	require.Equal(t, sstypes.UNBOND_STATUS_UNBONDING, e.record(vB, un2.epoch).Status)
}
