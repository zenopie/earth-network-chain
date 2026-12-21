# earth
**earth** is an application-specific blockchain built with the Cosmos SDK (v0.53) and
scaffolded with [Ignite CLI](https://ignite.com/cli).

- **ERTH** (`uerth`, micro-units: 1 ERTH = 1,000,000 uerth) — the staking coin and the hub
  asset of the built-in AMM (`x/dex`).
- **ANML** (`uanml`) — a proof-of-personhood token: one ANML minted per registered human
  per day, continuously bought back and burned with ERTH.

## The four pillars

Every real polity runs on two axes at once. One is **who decides** — capital or
persons. The other is **who the claim belongs to** — the individual or the
collective. Cross them and you get four quadrants, and institutions fail by
collapsing into one and starving the other three: capital without persons cannot
legitimize, persons without capital cannot build, individual claim without a
commons has nothing shared, a commons without individual claim has no exit.

Earth funds all four at **1 ERTH/sec**, permanently, and lets none of them
defund another.

| | **Individual claim** | **Collective claim** |
| --- | --- | --- |
| **Capital decides** | **Investor** — base staking, paid to whoever bonded, pro rata | **Groundworks** — bonded stake votes a shared budget |
| **Persons decide** | **Individual** — one ANML per registered human per day, bought back and burned | **Caretaker** — one human, one vote over a shared budget |

**The split is not a parameter.** `EmissionPerSecondPerPillar` is a compile-time
constant (`x/earth/types/keys.go`) and there is no message, proposal or param
that moves a rate from one pillar to another. Any split governance is allowed to
set is a fifth decision — and whichever quadrant is strongest in the year it is
taken wins it, which is exactly how the collapse starts. So the one number worth
protecting is the one taken off the ballot. Changing it means shipping a new
binary that every validator chooses to run: forking the chain, not winning a vote
on it.

**The two weight sources cannot be converted into each other.** Buying ERTH
gains no caretaker weight; holding a passport gains no groundworks weight.
Sybils cost passports rather than money, whales cost money rather than
passports, and steering the chain's discretionary spend means capturing both
axes at once — while the two individual-claim pillars keep paying out by rule
regardless, because no vote reaches them. Neither axis is a check bolted onto
the other; they are funded peers.

**Individual claim is paid without anyone's approval.** Staking rewards and ANML
accrue by rule and are taken by the holder — nothing votes on whether you get
them, which is what makes them an exit rather than a grant. Collective claim has
to be pointed somewhere first, but by a continuous vote that any voter can
re-aim in any block, not by a proposal with a deadline and a quorum. That is the
difference between a commons and a treasury.

### The goal, and where it isn't reached yet

The paragraphs above describe the emission, and the emission is finished: the
four rates are constants, and nothing on this chain can move ERTH from one
pillar to another. **Power is not yet as balanced as the money is, and that is a
concession rather than the design.** Stating the intended end state here so the
gap can be measured against it:

*The intent* is that each axis is sovereign over its own half — the persons axis
decides who counts as a person and what the caretaker stream may fund, the
capital axis decides the same for itself, and neither writes the other's rules.

*The persons axis has an organ.* `x/assembly` makes governance bicameral:
every `x/gov` proposal also needs **two thirds of the human votes cast on it**,
one live registration to a vote, and a proposal that does not get them is failed
before x/gov tallies it. There are no capital-only proposals. The two levers
below still sit with stake in the sense that stake alone can *propose* them —
but stake alone can no longer *pass* them:

- `params.verifying_keys` (`x/personhood`) and the DSC registry and CSCA trust
  anchor (`x/pki`, gov-gated in `x/pki/keeper/msg_server.go`) are what a valid
  registration is checked against. Stake still writes what a person is; it can no
  longer write it over the objection of the people it is describing.
- Binary upgrades, which is where the emission constants themselves live.

*The expedited track* asks the chamber for three quarters rather than two
thirds, matching what the stake house asks of the same proposal — the fast track
buys one day of deliberation instead of seven and pays for it in agreement. A
proposal the chamber declines there is demoted to an ordinary one with a full
voting period ahead of it, rather than killed, which is what `x/gov` already does
when its own expedited tally falls short. The practical edge of this is the
trust-store runbook: revoking a compromised Document Signer is expedited
precisely because it is fast, and it now needs human turnout inside a day or it
takes the slow road.

*What the chamber cannot do* is the other half of the design. It originates
nothing, spends nothing and sets no parameter — with one exception below, it can
only refuse. That is what makes handing it the whole of governance affordable: a
body that can only say no cannot direct money to itself, so there is nothing in
it worth capturing for gain, only for obstruction.

*The exception* is that the assembly alone can remove a groundworks allocation
option, by its own ballot, with no stake vote involved. A groundworks option is
paid by a stake-weighted vote; letting stake veto its removal would leave humans
able to object to a capture and unable to end one. The power only ever subtracts
— it takes an option off the slate and can put nothing in its place.

*What it costs, plainly.* There is no quorum and no minimum turnout. A proposal
nobody votes on **fails**, including an upgrade fixing a live bug: apathy now
freezes governance rather than waving things through, and the fallback is what it
has always been for a stuck chain — operators running a binary they choose rather
than one a vote installed. And a single yes vote is one of one, which clears two
thirds, so while the registry is small the chamber's decisions rest on whoever
shows up. Both were chosen over the alternative, which is a quorum that stake
would have to be trusted not to set out of reach.

*Why its rules are constants.* The assembly has no `Params` and no
`MsgUpdateParams` (`x/assembly/types/keys.go`). If governance could set the
threshold the assembly checks it with, it could set it unreachable and the check
would be decorative. Changing it means shipping a binary every validator chooses
to run, which is the same protection the emission split gets and for the same
reason.

*Stake cannot reset the caretaker slate.* `MsgResetAllocations` rejects
`STREAM_ID_CARETAKER` outright. A reset would confiscate nothing — accrued ERTH
stays with its options and humans can vote again — but a stream with no votes
accrues to nothing, so a repeatable reset would be a mute button on the fund, and
registered humans hold no matching power over the groundworks slate. The
caretaker slate is redirected only the way it is meant to be: by humans voting.

*What that costs.* A reset would also be a sybil backstop. A bad verifying key, a
compromised DSC, or a circuit flaw is a sybil break, and a caretaker stream
captured by counterfeit humans cannot be cleared by proposal — recovery is a
binary upgrade. That is deliberate: a reset is a live weapon pointed at the
persons axis every day, while a sybil break is a contingency, and the two
remaining levers still let stake decide what counts as a valid registration
going forward.

*Why the trust anchors still originate with stake.* Proof-of-personhood is the
young half, and its anchors have to be maintained by someone; today that is
stake, which can now only propose a change rather than impose one. The remaining
gap is that the persons axis cannot originate a fix of its own — if the registry
needs updating and no proposal comes, the chamber has no way to write one.

*What retires that.* When a compromised registry is less likely than a captured
governance — a DSC registry that maintains itself from published national
sources rather than by proposal, and verifying keys pinned by something other
than a stake vote — personhood's trust anchors should follow the reset lever off
the stake side entirely. That is a chain upgrade like any other, and until it
ships this section is the honest description.

Everything below is the mechanism: what each pillar emits, who directs it, and
where in the code it lives.

## Tokenomics — 4 ERTH/sec, one per pillar

ERTH is emitted at a **fixed 4 ERTH/sec** (prorated by block time), as four independent
**1 ERTH/sec** streams — one per quadrant above:

| Pillar | Decided by | Claim | Stream (1 ERTH/sec each) | Where |
| --- | --- | --- | --- | --- |
| **Investor** | bonded stake | individual | Base staking → stakers (standard `x/distribution`) | `x/earth` |
| **Groundworks** | bonded stake | collective | Allocation stream, **plutocratic** vote | `x/allocation` |
| **Individual** | personhood | individual | ANML buyback-and-burn (protocol, no vote) | `x/personhood/keeper/abci.go` |
| **Caretaker** | personhood | collective | Allocation stream, **one-human-one-vote** | `x/allocation` |

The **base staking** stream is the only part of issuance that touches the SDK's own
reward machinery, and it uses it unmodified: `x/earth` mints its 1 ERTH/sec into the fee
collector during `BeginBlock` and `x/distribution` takes it from there — split by voting
power, validator commission withheld at each validator's configured rate. Nobody claims it
with a withdraw msg. `x/shieldedstaking` is the only delegator besides each operator's own
self-bond, so delegators' rewards accrue to its per-validator book and raise the rate every
stake note redeems at (a private delegation is bonded in the block it lands in and earns
from that block); an operator's commission and self-bond rewards are compounded into
its self-bond each epoch, and `MsgWithdrawDelegatorReward` (operator),
`MsgWithdrawValidatorCommission` and `MsgSetWithdrawAddress` are refused
([ORCHARD_DESIGN.md](ORCHARD_DESIGN.md) §8, §8.8).

**`community_tax` is 0.** The SDK default skims 2% of staking rewards into a pool
governance then votes to spend; the two allocation streams already do that job, with their
own dedicated 1 ERTH/sec each and a continuous vote rather than a proposal. So the base
staking stream reaches stakers whole, and the emission table above is the complete answer
to where ERTH goes.

Both allocation streams are one engine in **`x/allocation`**, keyed by a stream id
(`caretaker` / `groundworks`). They share the options, the reward-index maths,
the epoch reset and the claim path; they differ only in where a voter's weight
comes from and who is allowed to vote at all.

Both allocation streams mint **when the emission accrues**, not when somebody
collects it. `AdvanceIndex` issues `1 ERTH/sec x elapsed` into the `x/allocation`
module account once per stream per block, and every payment after that — an option
claim, the LP auto-compound, a registration payout, the community pool — is a
transfer out of it. So `x/allocation` is the only thing that issues allocation
ERTH, the amount is a function of the block clock alone, and the reported supply
is what the chain actually owes rather than what has happened to be claimed. A
stream nobody has voted in mints nothing: emission no option is directing is
never created rather than created and stranded.

Every dex swap also **burns** ERTH (half the swap fee), the buyback **burns
ANML**, and protocol-owned liquidity **burns** its way out over five years. Two
of the pre-mine's four quarters sit in POL and each quarter is five years of the
whole chain's emission, so that retirement destroys 8 ERTH/sec against the four
pillars' 4: **ERTH supply falls by 630,720,000 over the first five years**, then
grows at 4 ERTH/sec once the schedule is spent.

## Get started

The shortest path to a running local chain, with no tooling beyond the binary:

```
make install
scripts/testnet-3val.sh up      # three validators, from networks/genesis.json
scripts/testnet-3val.sh down
```

That builds genesis from the same file the live chain launched with, so the local chain
carries the real trust store, verifying keys and pools rather than an
approximation. `GOV_VOTING_PERIOD=30s` shortens governance if you want to drive a
proposal through by hand.

`config.yml` also describes a single-node dev chain in Ignite's format
(`ignite chain serve`); nothing else needs Ignite, and protobuf generation is
`make proto-gen` (buf).

## The `x/dex` AMM module

A constant-product (`x·y=k`) **spoke-and-wheel** AMM. Every pool pairs the hub asset
**ERTH** (the staking/bond denom, resolved via the staking keeper) with a single spoke
token — so there is at most one pool per token, and a `tokenA → tokenB` swap is routed
through ERTH as two hops (`tokenA → ERTH → tokenB`).

- Pool reserves are held in the `dex` module account.
- LP positions are native bank coins (`dexlp/{poolId}`) minted/burned by the module, so
  total LP supply is tracked by `x/bank`.

**Fee model.** The swap fee is a governance parameter (`swap_fee`, updatable via
`MsgUpdateParams` from the gov account). It is a **percentage** (points of percent, e.g.
`0.3` means 0.3%) applied proportionally to the trade — not a flat amount. The fee is
always denominated in ERTH; on every hop it is split **half to the pool** (accrues to
LPs) and **half burned** (ERTH supply is permanently reduced).

**Protocol-owned liquidity, and its five-year exit.** The chain starts owning all of
its own liquidity: the genesis ANML/ERTH pool's LP shares are minted to the `dex`
module account, and the liquidity auction's pool mints its shares there too when it
settles. That account has no key, so nothing — governance included — can withdraw
those positions. They are not permanent, though. Each is retired on a straight line
over **five years**, because running a book is active management whose incentives are
not an ERTH staker's, and a position nobody can adjust is the worst version of that
mismatch. Retiring it makes room for providers who will actually manage the
liquidity, and gives them five years of steadily rising reward share as the reason to
show up. Five years is also the span over which the burn cancels the chain's own
issuance: the two positions hold 1,261,440,000 ERTH, and 4 ERTH/sec of pillar
emission mints exactly that much over the same window.

Retirement is not a withdrawal: a slice of the position is priced against the
reserves exactly as a real withdrawal would be, and then destroyed.

- **ANML/ERTH** burns *both* sides. Both assets are the chain's own, so both are
  destroyed; both reserves shrink by the same fraction, which means retirement never
  moves the pool's price.
- **The auction pool** burns only the **ERTH**. Its spoke side is a bridged asset the
  chain cannot recreate, so it is left in the reserve. That walks the pool's price up
  on purpose: arbitrageurs sell ERTH in and take the spoke asset out, so the auction's
  proceeds end up buying ERTH off the market — and the ERTH they buy is burned by the
  tranches that follow. The protocol never gets a treasury it could spend, because a
  protocol swap against its own pool cannot move the spoke asset out; only an outside
  buyer can.

The target is recomputed from the block clock each block rather than accumulated, so a
chain halt cannot push the end date out and truncation never compounds. Progress is
visible at `earthd q dex pol-burns`; a finished schedule is deleted, so an empty list
means the protocol no longer owns liquidity it is still retiring.

**The module checks its own books every block.** The dex module account holds the
whole pre-mine in one balance, and six paths move it — swap fee burns, LP
unbonding payouts, LP reward minting, deposits, the ANML buyback, and POL
retirement. The EndBlocker asserts that what the module's records say it owes and
what it actually holds are **exactly** equal, in both directions: a shortfall is
a withdrawal that will not be payable, and a surplus is coins that should have
been destroyed and were not — which nothing else would ever notice. A breach
halts the node rather than letting the chain keep trading on mispriced reserves.
The chain's own module accounts are therefore blocked from receiving ordinary
transfers, since an outside deposit would otherwise be indistinguishable from a
bug.

**Parameters** (`earthd q dex params`)
- `swap_fee` — swap fee as a percent (default `0.3` = 0.3%).
- `lp_unbonding_seconds` — how long removed liquidity waits before it pays out (default
  `604800`, 7 days).

**Messages / CLI** (`earthd tx dex ...`)
| Command | Effect |
| --- | --- |
| `create-pool [erth-amount] [token-amount]` | Create an ERTH↔token pool (one side must be ERTH); mints `sqrt(erth*token)` LP shares. Amounts may be given in either order. **Refused until the liquidity auction settles** — see below. |
| `add-liquidity [pool-id] [amount-a] [amount-b]` | Deposit ERTH + token in the pool ratio; mints proportional LP shares (excess is not pulled). |
| `remove-liquidity [pool-id] [shares]` | Burn LP shares; returns a proportional share of both reserves. |
| `swap [token-in] [denom-out] [min-amount-out]` | Swap routed through the ERTH hub (1 or 2 hops), with per-hop fee/burn and a slippage guard. |

**Queries**: `earthd q dex list-pool`, `earthd q dex get-pool [id]`, `earthd q dex params`,
`earthd q dex pol-burns`, `earthd q dex simulate-swap [offer-denom] [offer-amount] [ask-denom]`.

ANML exists only as shielded notes, so these signed commands refuse any ANML leg. ANML
trades through the private msgs `MsgNoteSwap`, `MsgBuyAnml`, `MsgAddLiquidityShielded` and
`MsgRemoveLiquidityShielded`, which wallets build ([ORCHARD_DESIGN.md](ORCHARD_DESIGN.md) §10).

**Pool creation is locked until the liquidity auction settles.** The auction has
to be able to claim its bid denom and cannot defend it on its own: there is one
pool per spoke token, `start-liquidity-auction` refuses a denom that already has
a pool, and no pool can ever be deleted — so a dust pool created beforehand would
block the auction for good, and the proposal to open it publishes the denom a
voting period ahead of time. The lock is blanket rather than denom-specific,
needs nothing configured, and lifts itself the moment settlement creates the
pool; after that the ordinary one-pool-per-token rule protects that denom and
creation is permissionless for good. `MsgCreatePool` returns
`pool creation is locked until the genesis liquidity auction settles` while it
is on. A chain with no auction in genesis is never locked.

Because `config.yml` seeds the auction as `PENDING`, a dev chain starts locked
too, with the genesis ANML/ERTH pool (pool 1) as its only market — traded only through
the private msgs, since its spoke is ANML:
```
earthd q dex list-pool
earthd q dex get-pool 1
earthd q dex simulate-swap uerth 1000000 uanml
```
To exercise a second spoke or a token→token route locally, settle an auction
first (`start-liquidity-auction`, bid, wait out the deadline), or drop the
`liquidity_auction` block from `config.yml` — with no auction configured the
lock is never on.

## Allocation streams — `x/allocation` (2 ERTH/sec)

The two **collective-claim** pillars are the ones directed by *votes* rather than by
protocol rules, one per axis, and both run the same engine in **`x/allocation`**:

| Stream | Who may vote | Weight |
| --- | --- | --- |
| `caretaker` | anyone with a live proof-of-personhood registration | flat, identical for every human |
| `groundworks` | validator operators, and private stake notes that vote | an operator's self-bond while its validator is Bonded; a voting stake note's derth at its validator's epoch rate |

Voters set percentages (summing to 100) across that stream's *allocation options*; each
option accrues ERTH pro-rata to the weight pointed at it, tracked with a reward index
(`x/allocation/keeper/allocation.go`). All state is keyed by stream first, so option ids,
totals and epochs are per stream — the caretaker stream's option #1 and the
groundworks stream's option #1 are two different options, and a governance
reset of one slate leaves the other standing.

Groundworks-stream weights are kept in sync with live stake, no re-vote needed: an
operator's self-bond through the staking hooks (`x/allocation/keeper/hooks.go`), and each
validator's stake note votes through `x/shieldedstaking`, which files them as one weighted
voter (`x/allocation/keeper/external_voters.go`; [ORCHARD_DESIGN.md](ORCHARD_DESIGN.md) §8.6, §9).
A stake note votes in place: a stake msg (delegate, restake, undelegate, redelegate, check-in) that
carries a `groundworks_split` stores a vote under its output note's Groundworks tag, and any
later spend of that note cancels it. A stake note's vote lives with its stake vintage (no
separate lease); checking the note into a new vintage carries the vote forward.
Caretaker splits are cast privately with `x/personhood`'s `MsgSetCaretaker` under a
caretaker nullifier, and cleared when the registration's lease lapses.

There are two kinds of allocation option, differing in how they deliver their ERTH:

- **`ALLOCATION_KIND_INTEGRATED`** — resolved automatically every block by a protocol
  handler named in the option's `handler` field. **Governance-permissioned to add**, since
  each handler is code that ships with the chain; unknown handler names, and handlers
  belonging to the other stream, are rejected at add-time. Integrated options are tracked
  in a dedicated key set, so `BeginBlocker` only ever iterates this bounded set.
  - **groundworks option #1 (`lp_rewards`, seeded at genesis)** — "volume-weighted LP rewards".
    Its ERTH is split across dex pools by trading volume (ERTH-denominated) and
    **auto-compounded into each pool's `reserve_erth`**, raising every LP's redemption
    value pro-rata. Zero-volume pools get nothing. The handler lives in `x/dex`, which
    registers it with `x/allocation`.

    Volume is stored **scaled, not decayed**: one global index grows 14/13 each day and a
    pool records `traded x index`, so recent volume outweighs old volume — half-life about
    9.4 days, twice the LP unbonding period — without anything ever having to go back and
    reduce a stored number (decaying per pool would mean walking a set anyone can add to).
    Scaled volume never reaches zero on its own, so trading starts a
    60-day timer and a capped per-block sweep retires the weight of pools that stop.
  - **caretaker option #1 (`registration_rewards`, seeded at genesis)** — resolves nothing per
    block; the pool stacks and is drawn down on each new registration, **50% registree /
    50% referrer**. Registered by `x/personhood`.
- **`ALLOCATION_KIND_ADDRESS`** — accrues ERTH claimable by a fixed `recipient` via
  `claim-allocation`. Who may add one depends on the stream. **Caretaker is
  permissionless**: any account may add one by burning `params.address_option_fee` ERTH
  (default 1 ERTH) as anti-spam. **Groundworks is governance-gated** and charges no fee.
  These settle *lazily* on claim rather than per-block, so permissionless additions cost no
  per-block work. An optional `--claimer` restricts who may trigger the claim; leave it
  empty (the default) and anyone can trigger it. The payout always goes to `recipient`
  either way — a triggerer only spends the gas.

  *Why the two streams differ.* Groundworks weight is bonded stake, so an option payable to
  whoever listed it makes self-voting dominant: point your own weight at your own option and
  you keep everything it draws, against a diffuse share of anything shared. The equilibrium
  is every staker listing their own address and the fund paying out pro-rata to stake — a
  second staking yield that builds none of the infrastructure it exists for. Revoking votes
  is no discipline, because a self-voter is funded by their own weight and other voters
  leaving raises their share; nor is the fee, priced against volume rather than against a
  perpetual pro-rata claim. One human one vote turns the same move into an equal split among
  registered humans — a dividend rather than a capture, capped at one share each — so
  caretaker entry stays open.

  *The asymmetry this creates.* Governance is bicameral (`x/assembly`), so a groundworks
  listing needs the assent of both houses while a caretaker listing needs neither: humans
  hold a veto over the capital slate's menu and capital holds none over theirs. The
  assembly can also **remove** a live groundworks option on its own, by its own ballot,
  with no stake vote — see `x/allocation/keeper/removal.go`. A removed option is marked
  rather than deleted, because voters still name it in splits that `resyncVoter` replays on
  every stake change; it keeps its record, carries no weight, refuses new votes, and is
  collected by the idle sweep. All of that runs the same direction as the
  `MsgResetAllocations` rule above, deliberately.

**Messages / CLI** — every command names the stream (`caretaker` or `groundworks`):

| Command | Effect |
| --- | --- |
| `earthd tx allocation set-allocations groundworks --percentages '{"option_id":2,"percent":100}'` | Set an operator's split of its self-bond weight (must sum to 100; empty clears it). The caretaker stream is refused: its splits are `MsgSetCaretaker`. |
| `earthd tx allocation claim-allocation [stream] [option-id]` | Pay an ADDRESS option's accrued ERTH to its recipient. |
| `earthd tx allocation add-address-option [stream] [recipient] [description] [--claimer addr]` | Add an ADDRESS option. Permissionless on the caretaker stream (burns the fee); groundworks entry is governance-gated. |
| `earthd tx allocation add-integrated-option` | Governance-gated (authority = x/gov): add an INTEGRATED option. |
| `earthd tx allocation reset-allocations` | Governance-gated: retire the groundworks slate of votes. Caretaker is rejected. |

**The assembly** — the democratic chamber (`x/assembly`). Every msg needs a live
proof-of-personhood registration, proven with a membership proof and paid from a shielded
fee bundle, and each one counts for exactly one vote. They are unsigned private msgs that
wallets build (no CLI):

| Msg / query | What it does |
| --- | --- |
| `MsgVoteProposal` | Vote as a human on a governance proposal. Two thirds of the votes cast are required before x/gov's result takes effect. |
| `MsgProposeRemoval` | Open a ballot to remove a groundworks allocation option. No deposit; stake gets no say. |
| `MsgVoteRemoval` | Vote on an open removal ballot. |
| `earthd q assembly proposal-tally [proposal-id]` | The human tally on a proposal, and whether it clears two thirds. |
| `earthd q assembly removal-ballots` | Open removal ballots. |

There is no abstain: approval is measured against the votes cast, so abstaining and not
voting come to the same arithmetic.

**Queries**: `earthd q allocation options [stream]`, `earthd q allocation option [stream] [id]`,
`earthd q allocation voter [stream] [address]`, `earthd q allocation params`.

```
# an operator votes 100% of its self-bond weight to volume-weighted LP rewards
earthd tx allocation set-allocations groundworks --percentages '{"option_id":1,"percent":100}' \
  --from validator --keyring-backend test --chain-id earth-3 --gas auto --gas-adjustment 1.5 -y
earthd q allocation option groundworks 1
```

## The persons axis — `x/personhood` (proof-of-personhood)

Both persons-decide pillars are gated on **proof-of-personhood registration**: it is
what makes one human one vote in the caretaker stream, and what mints the ANML the
individual pillar buys back. Instead of a trusted backend, the app scans a passport
and generates a **zk proof** on-device; the chain verifies a **Barretenberg
UltraHonk** proof (`zk/ultrahonk`) against the
governance-set verifying key selected by `signature_algorithm`
(`params.verifying_keys`), pins `current_date` to block time, requires the proof's
`address` public input to equal the registration binding (chain id, identity
commitment, the notes it pays and their ciphertexts, the referrer handle), and dedups on
the nullifier. `MsgRegister` is an unsigned private msg: no account is named.
The Document Signer travels with the message: the chain verifies the certificate
against the CSCA trust store in `x/pki`, recomputes its Poseidon2 commitment, and
requires the proof's `dsc_key` to match — which is what binds a proof to one
specific, CSCA-verified signer, and what lets governance revoke one. The passport
register circuits (33 `lean_poa_*` variants, one per DSC key type, signature scheme and
hash profile) live in `earth-network-mobile/circuits`.

- **ANML token** (`uanml`, 1 ANML = 1e6 uanml) — minted 1/day per registered human; a
  day left unclaimed can be claimed for a week (`MsgClaimAnmlDays`).
- **Buyback-and-burn (1 ERTH/sec)** — `BeginBlock` mints ERTH, swaps it for ANML on the
  dex (`dexKeeper.SwapExactInForModule`), and burns the ANML (deflationary for ANML).
- **The caretaker allocation stream (1 ERTH/sec)** — the collective half of the axis —
  lives in `x/allocation`; this module only
  supplies its weight source (one live registration = one vote), clears a lapsed human's
  vote, and draws down the registration-reward pool.

**Messages**: `MsgRegister` (naming a referrer by `affiliate_handle`),
`MsgClaimAnmlDays` (every unclaimed day up to a week, ending today, with one claim proof),
`MsgSetCaretaker` and the handle msgs are private msgs that wallets build; there are no CLI
commands for them. **Queries** (`earthd q personhood ...`): `registration [passport-nullifier-hex]`,
`registration-count`, `identity-tree`, `identity-leaves`, `caretaker-voter-count`,
`lease-bounds`, `params`.

The registration nullifier is derived deterministically in-circuit from the passport
(document number + date of birth), and the proof is bound to its registration binding,
so it cannot be lifted out of a block and replayed with other notes. A renewed
passport therefore yields a *different* nullifier: uniqueness is bounded by the cost
of renewing a passport rather than absolute. That is a deliberate trade for
unlinkability — a name and a birth date are not secrets, so deriving from them would let
anyone holding a candidate pair confirm that person's registration. See
finding #1 in the circuit's SECURITY.md.

## Smart contracts — CosmWasm (`x/wasm`)

The chain runs **permissionless CosmWasm**. Anyone may upload code and anyone may
instantiate it, paying only gas — no governance proposal, no allowlist of
deployers. `code_upload_access` and `instantiate_default_permission` are both
`Everybody` in the launch genesis, and a test in `networks/genesis_test.go` fails
if either is tightened without the change being deliberate.

Contracts get the standard CosmWasm vocabulary (bank, staking, distribution,
gov, IBC, wasm-to-wasm) plus Earth-native extensions:

- **Messages.** A contract sends any module's `Msg` as `CosmosMsg::Any`, routed
  through the same `MsgServiceRouter` a transaction uses — a swap on the dex, for
  example — with the module's own validation applying unchanged. There is nothing
  a contract can send that its sender could not have sent themselves. Private msgs
  (anything carrying a bundle or a proof) pass only the private ante, so a contract
  cannot forge them.
- **Shielded contract vaults (`MsgExecuteContractPrivate` & `CosmosMsg::Custom`).**
  Users invoke contracts anonymously from shielded notes via
  `MsgExecuteContractPrivate`; released funds are escrowed in `wasm_vault` and
  refunded atomically to `refund_pc` if execution reverts on-chain. Contracts
  manage their escrowed balances with `mint_shielded_note`, `transfer_vault`,
  `burn_vault`, `swap_vault`, and `deposit_to_vault` without ever unshielding
  shielded-only assets (`uanml`).
- **Custom queries (`QueryRequest::Custom`).** Caller-isolated ZK
  proof-of-personhood verification (`verify_membership`, scoped to the calling
  contract) and vault queries (`vault_deposit`, `vault_balance`, `vault_balances`,
  `private_caller`).
- **gRPC / Stargate queries.** An allowlist, in `wasmAcceptedQueries` (`app/wasm.go`):
  aggregate personhood counts and handles (there is no "is this address a human"
  query — nothing on chain links an address to a registration), the shielded pool's
  tree, roots, nullifiers and vault balances, a validator's live staking rate, pool
  reserves, swap fee, allocation options and voter splits.

The allowlist is short on purpose: a contract reading a protobuf response is
frozen to that response's wire shape, so every path on it is a compatibility
promise. Paginated list queries are deliberately excluded for now. Adding a path
is a one-line change plus an upgrade; removing one after contracts depend on it
is not.

Contracts can also own IBC ports and be invoked by callbacks on incoming
transfers, so a cross-chain action can be a single user step.

```bash
earthd tx wasm store contract.wasm --from you --gas auto
earthd tx wasm instantiate 1 '{"…":"…"}' --label mine --no-admin --from you
earthd query wasm contract-state smart <addr> '{"…":{}}'
```

## Deployment

How an operator hosts a node (its orchestration, secrets, key handling and
request filtering) is deployment, and none of it lives here. Nothing of that
kind is needed to join the chain: this repository holds the node software, the
genesis, and a minimal image (docker/README.md) that lets anyone run one.

## Running a node

See **[docs.erth.network](https://docs.erth.network/run-a-node/join)** — binary, genesis and its hash, seeds, gas
price, pruning, hardware, and becoming a validator.

Binaries and checksums are on the
[releases page](https://github.com/zenopie/earth-network-chain/releases). The
container image is `ghcr.io/zenopie/earth-network-chain`, pinned by digest.

## Development

Go 1.25.10 (`go.mod`). The proof verifier is cgo over Barretenberg; the
darwin_arm64 library is committed, other platforms build it first.

```bash
# other platforms: build the verifier's native library (linux_amd64, linux_arm64, ...)
(cd third_party/barretenberg-go && ./scripts/build-wrapper.sh --platform linux_amd64)

make install                # earthd into $GOBIN
go vet ./... && go test ./...   # what CI runs (same as make test; make govulncheck runs separately)
make genesis-check          # networks/genesis.json is reproducible from its sources
scripts/testnet-3val.sh up  # local 3-validator chain from networks/genesis.json
```

Tests need no prover: every zero-knowledge proof they verify is a committed
fixture, looked up by its public inputs. Nothing in a normal test run
writes to `testdata/`.

`config.yml` is the single-node dev chain's genesis; the launch genesis is
built from `networks/genesis/` (see [its README](networks/genesis/README.md)),
and `networks/configyml_test.go` fails if the two disagree about anything they
both state.

| | |
| --- | --- |
| `make genesis` | rebuild `networks/genesis.json` from its sources |
| `make genesis-check` | fail if the artifact has drifted |
| `make proto-gen` | regenerate the `.pb.go` files with buf (reproducible byte for byte) |
| `make lint` | golangci-lint |
| `scripts/rehearse-upgrade.sh` | run a governance upgrade end to end locally |
| `scripts/rehearse-cosmovisor.sh`, `rehearse-cosmovisor-restart.sh` | the same through cosmovisor, before and after the halt |
| `docker/entrypoint_test.sh` | exercise the image entrypoint (first start, resume, the genesis hash) |

### Circuits, verifying keys and proof fixtures

The circuits live in the mobile repository (`earth-network-mobile/circuits`;
every script below takes its path, defaulting to the sibling checkout). They
need nargo 1.0.0-beta.22 and bb v5.0.0 on `PATH` (or in `~/.nargo/bin`,
`~/.bb`). Proofs are randomized: regenerating one changes its bytes, so only
regenerate what a change actually invalidated.

| | |
| --- | --- |
| `make privacy-vks-check` | fail unless every committed action, membership, stake, vote, move, claim and passport register key equals what the circuits produce |
| `scripts/privacy-vks.sh` (`make privacy-vks`) | after a circuit change: write those keys to genesis sources, `config.yml` and test copies; then `make genesis` |
| `scripts/shielded-fixtures.sh` | action proofs for x/shielded's scenario and app tests (`x/shielded/testdata/proofs`) |
| `scripts/staking-fixtures.sh` | action, stake and vote proofs for the private staking app tests (`x/shieldedstaking/testdata/proofs`) |
| `scripts/dex-fixtures.sh` | action proofs for the dex note-path app tests (`x/dex/testdata/proofs`) |
| `scripts/personhood-fixtures.sh` | passport proofs per test registration and the membership and action proofs of the personhood and assembly app tests (`x/personhood/testdata`) |
| `scripts/orchard-bundles.sh` | 1/2/3/10-action bundles and the over-note-maximum negative fixture for `zk/ultrahonk`, with prove timings |
| `scripts/privacy-parity.sh` | Go/Noir parity and a proof fixture for the membership circuit (`zk/ultrahonk/testdata/membership`) |
| `scripts/regen-poa-fixtures.sh` | passport circuit fixtures for every variant (`zk/ultrahonk/testdata/lean_poa*`) |

After a circuit change: `scripts/privacy-vks.sh`, then every fixture script
whose circuit changed, then `make genesis`.

## Releasing

Push a tag matching `v[0-9]+.[0-9]+.[0-9]+`. That builds and publishes the
container image, and builds `earthd` natively for Linux amd64 and arm64 with
checksums and the genesis file.

Upgrading a running chain is a different thing entirely — see
[docs.erth.network](https://docs.erth.network/run-a-node/upgrades).

## Documentation

**[docs.erth.network](https://docs.erth.network)** — what Earth is, registering,
emission, using the app, governance. Built with Docusaurus from
[zenopie/earth-network-docs](https://github.com/zenopie/earth-network-docs); every page has an edit link.

Operational guides stay next to the code:

| | |
| --- | --- |
| [docs.erth.network](https://docs.erth.network/run-a-node/join) | running a node |
| [docs.erth.network](https://docs.erth.network/run-a-node/upgrades) | coordinated upgrades, and what goes wrong |
| [trust-store-runbook](https://docs.erth.network) | revoking or adding passport certificates |
| [launch-checklist](https://docs.erth.network) | what still stands between here and a launch |
| [networks/genesis/README.md](networks/genesis/README.md) | how the genesis is built |
| [ORCHARD_DESIGN.md](ORCHARD_DESIGN.md) | the privacy layer's specification: notes, viewing keys, bundles, circuits, staking, slash debt, shielded vaults, wallet formats |
| [CHANGELOG.md](CHANGELOG.md) | release notes for operators |

## License

Apache License 2.0 — see [LICENSE](LICENSE).
