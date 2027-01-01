# Earth privacy design (Orchard-style bundles, stake notes, slash debt)

The current specification of Earth's privacy layer (`earth-4`): the shielded
pool and its bundles, diversified shielded addresses, spend-authorization keys
and viewing keys, the stake note tree, the circuits, shielded contract vaults,
shielded IBC, and how every module uses them. Release notes are in
[CHANGELOG.md](CHANGELOG.md).

Principle throughout: **people are private; power and public money are
public.** Balances, owners and links between a person's txs are hidden;
module books, validator stake, pool reserves, allocation weights and every
amount the chain itself computes are public.

Genesis: `networks/genesis.json` sha256
`df45eef7d99063a6b855b936a605a18773a79f50f05d7c3851a812775dc81d28`, carrying
the action, claim, membership, move, stake, and vote verifying keys
(`networks/genesis/shielded-verifying-keys/*.vk.b64`) and the passport keys
(`networks/genesis/verifying-keys/`, 33 register circuits). `make genesis-check` and
`make privacy-vks-check` pin them.

Contents

1. Primitives (field, hashes, tags, curve, value bases)
2. Notes and bundles (action, bundle, sighash, binding signature,
   verification, soundness)
3. Trees and roots
4. Circuits
5. The private tx: ante, fees, gas, caps
6. Personhood and handles
7. Assembly
8. Staking
9. Allocation (Groundworks)
10. Dex
11. Genesis, invariants, exports
12. Wallet formats
13. Known limitations and audit notes

---

## 1. Primitives

### 1.1 Field and hash

All circuit values live in the BN254 scalar field `p`. `H` is Poseidon2
(`zk/poseidon2`, the circuit's `Poseidon2::hash`); the sponge absorbs the
input length, so hashes of different arity never collide. Field values are
encoded as exactly 32 big-endian bytes below the modulus
(`privacy.FieldFromBytes` refuses anything else, so byte-keyed sets have one
spelling per value).

- `U64(v)`: a u64 lifted into the field.
- `Bytes(b) = H(TAG_BYTES, len(b), c_0, …, c_k)`, `c_i` the 31-byte big-endian
  chunks; `Bytes(nil) = H(TAG_BYTES, 0)`.
- `AssetID(denom) = H(TAG_ASSET, len(denom), c_0, …)` over the denom's bytes,
  31-byte chunks. uerth's value is hard-coded in privacy_core as `ASSET_ERTH`.

### 1.2 Domain tags

Tags are ASCII strings read as big-endian integers (`"earth.id"` ->
`0x65617274682e6964`). Append only; never change or reuse a value.

| Tag | String | Use |
| --- | --- | --- |
| TAG_ID | `earth.id` | idc = H(TAG_ID, id_secret) |
| TAG_OWNER | `earth.owner` | owner_pk = H(TAG_OWNER, ak.x, ak.y, nk) |
| TAG_LEAF | `earth.leaf` | identity leaf |
| TAG_SN | `earth.sn` | membership scope nullifier |
| TAG_PC | `earth.pc` | pool note owner commitment |
| TAG_CM | `earth.cm` | pool note commitment |
| TAG_NF | `earth.nf` | pool note nullifier |
| TAG_VOTE | `earth.vote` | reserved (never reuse) |
| TAG_REG | `earth.reg` | registration binding |
| TAG_ASSET | `earth.asset` | AssetID |
| TAG_STAKE | `earth.stake` | stake note commitment |
| TAG_SPC | `earth.spc` | stake note owner commitment |
| TAG_SNF | `earth.snf` | stake note nullifier |
| TAG_OTAG | `earth.otag` | reserved (never reuse) |
| TAG_GW | `earth.gw` (`0x65617274682e6777`) | stake note Groundworks tag |
| TAG_SNFL | `earth.snfl` (`0x65617274682e736e666c`) | stake nullifier tree leaf |
| TAG_VNF | `earth.vnf` | stake vote nullifier |
| TAG_VPAD | `earth.vpad` (`0x65617274682e76706164`) | padding vote nullifier of an unused vote slot |
| TAG_SLABEL | `earth.slabel` | stake note slash label |
| TAG_DEBTL | `earth.debtl` | slash debt tree leaf |
| TAG_SUCC | `earth.succ` | identity succession leaf |
| TAG_SIGNAL | `earth.signal` | Signal / sighash (chain and wallet only) |
| TAG_BYTES | `earth.bytes` | Bytes |
| TAG_SCOPE | `earth.scope` | membership scopes |
| TAG_AFFILIATE | `earth.affiliate` | registration referrer field |
| TAG_REFERRAL | `earth.referral` | referral note opening |
| TAG_GEN | `earth.gen` (`0x65617274682e67656e`) | value bases |
| TAG_CV_R | `earth.cv.r` (`0x65617274682e63762e72`) | value-commitment randomness base R |
| TAG_BSIG | `earth.bsig` | binding signature challenge |
| TAG_SPEND_G | `earth.spend.g` (`0x65617274682e7370656e642e67`) | spend-authorization base G_SPEND |
| TAG_SASIG | `earth.sasig` (`0x65617274682e7361736967`) | spend-authorization signature challenge |
| TAG_BUNDLE | `earth.bundle` | bundle digest |
| TAG_IVK | `earth.ivk` | incoming viewing scalar ivk = H(TAG_IVK, owner_pk, rivk) |
| TAG_DIV | `earth.div` | diversified address generator g_d = hash_to_point(TAG_DIV, Fr(d)) |
| TAG_DPK | `earth.dpk` | diversified owner key dpk = H(TAG_DPK, g_d.x, g_d.y, pk_d.x, pk_d.y) |
| TAG_STAKE_G | `earth.stake.g` | stake-note encryption base G_STAKE = hash_to_point(TAG_STAKE_G, 0) |
| TAG_MSG_G | `earth.msg.g` (`0x65617274682e6d73672e67`) | off-chain message-signing base G_MSG = hash_to_point(TAG_MSG_G, 0) |
| TAG_MSIG | `earth.msig` | off-chain earth.sign.v2 Schnorr challenge |

Go: `zk/privacy/privacy.go`, `zk/orchard/curve.go` (`TAG_GEN`..`TAG_BUNDLE`).

### 1.3 Curve

Grumpkin, Noir's embedded curve: `y² = x³ − 17` over `p`, prime order `n` (the
BN254 base modulus), cofactor 1. Go uses `gnark-crypto/ecc/grumpkin`; its
generator is Noir's `(1, sqrt(−16))`; infinity is `(0, 0)` on both sides.
Noir's default generator is never used.

    hash_to_point(tag, input):
        for ctr = 0, 1, ...:
            x = Poseidon2(tag, input, ctr)
            if x³ − 17 is a square in F_p:
                y = sqrt(x³ − 17), negated if y > (p−1)/2
                return (x, y)

    G_a     = hash_to_point(TAG_GEN, AssetID(denom)) per-asset value base
    R       = hash_to_point(TAG_CV_R, 0)             ctr 0:
              x = 0x07fc551d28471de4eb62cf956996e963f8a0877bb97afd963ad5f296973401ce
              y = 0x17bbea25d2f097a980174168aaffe0d61e97da2edeb3eec90c3a5e8a3b9328a4
    G_SPEND = hash_to_point(TAG_SPEND_G, 0)          ctr 0:
              x = 0x2b484d8b090a9daa84cd3ef668487e4da10a2c9554796636bf5a80e59436d031
              y = 0x0b11f4a0cb6acc0a44e19fc9bf178291011a67ac375bf1f6aae67a35d5fa90d0
    G_MSG   = hash_to_point(TAG_MSG_G, 0)            ctr 0:
              x = 0x15fe110c5e0df4da9208e343abc3ba6bef88196e1d28b3986dd59807406659d9
              y = 0x02d76fb1fd37694afb351d702bd289e5dea2dc6907203f7f9f5b1b0b563d96a6
    G_uerth: ctr 0, x = 0x16cbb7…eae68;  G_uanml: ctr 3, x = 0x18a0d7…587a5

The chain and wallets use the least ctr (`orchard.ValueBase`, memoized; no
registry state). The circuit takes `(ctr, y)` as a Brillig hint and
constrains `x = H(TAG_GEN, asset, ctr)`, `y² = x³ − 17` and `y ≤ (p−1)/2`
(the canonical sign: section 2.6).

---

## 2. Notes and bundles

### 2.1 Pool notes

    ak       = ask · G_SPEND                          (ask ∈ [1, n−1], spend-authorization secret)
    owner_pk = H(TAG_OWNER, ak.x, ak.y, nk)
    ivk      = H(TAG_IVK, owner_pk, rivk)             (incoming viewing scalar, mod n_grumpkin)
    g_d      = HashToPoint(TAG_DIV, Fr(d))            (11-byte diversifier d)
    pk_d     = ivk · g_d                              (diversified transmission key)
    dpk      = H(TAG_DPK, g_d.x, g_d.y, pk_d.x, pk_d.y)
    pc       = H(TAG_PC, dpk, rho, rcm)
    cm       = H(TAG_CM, AssetID(denom), value, pc)
    nf       = H(TAG_NF, nk, rho, position)

Separating `ask` (spend authority) and `msg_sk` (off-chain `earth.sign.v2`
message-signing authority) — neither of which ever appears in a viewing key —
from `(ak, nk, rivk, msg_pk)` (129-byte full viewing key `erthfvk1…`, from
which `ivk`, `dk`, and `ovk` are derived) lets a strictly read-only watch-only
wallet or auditor derive unlimited unlinkable full `(d, pk_d, auth_d)`
`erthz1…` receiving addresses and detect every incoming note, outgoing output,
and spent nullifier without being able to spend notes or forge spend-authorization
or `earth.sign.v2` message signatures.

Every note value is at most `MaxNoteValue = 2^63 − 1`: every wallet (Android
Long, iOS Int64, web) holds values only up to it, so the circuits range-check
every note value to 63 bits (`NOTE_VALUE_BITS = 63` in `note_cm`) and every
chain mint refuses a larger one (`types.FitsNote`). The nullifier includes
the position, so two notes with the same rho still have distinct nullifiers.

### 2.2 Action circuit (`circuits/action`)

One spend and one output, either may be a dummy.

    private  ak_x, ak_y, alpha, nk, rivk, s_gd_x, s_gd_y,
             s_asset, s_value (u64), s_rho, s_rcm, s_pos (u32), s_path[32],
             o_asset, o_value (u64), o_pc, rcv
    public   anchor, nf, cm_out, cv_x, cv_y, rk_x, rk_y, sighash    (8, in this order)

    rk       = randomize_ak(ak, alpha) = ak + alpha · G_SPEND   (checks ak on curve, ≠ O)
    owner_pk = H(TAG_OWNER, ak_x, ak_y, nk);  ivk = H(TAG_IVK, owner_pk, rivk)
    s_gd     on curve, ≠ O;  pk_d = ivk · s_gd
    dpk      = H(TAG_DPK, s_gd.x, s_gd.y, pk_d.x, pk_d.y)
    pc       = H(TAG_PC, dpk, s_rho, s_rcm)
    s_value, o_value < 2^63
    cm_in    = H(TAG_CM, s_asset, s_value, pc)
    s_value ≠ 0  ⇒  merkle_root(cm_in, s_pos, s_path) == anchor
    nf       = H(TAG_NF, nk, s_rho, s_pos)               always (dummies too)
    cm_out   = H(TAG_CM, o_asset, o_value, o_pc)
    cv       = MSM([G(s_asset), −G(o_asset), R], [s_value, o_value, rcv])
    bind(sighash)

`rcv` and `alpha` are Fields (< p < n) lifted with `EmbeddedCurveScalar::from_field`;
the bias against uniform mod n is ~2^-127. Spend and output may be different
assets: each term uses its own asset's canonical base.

Dummies: a dummy spend has `s_value = 0` (path not checked, so `s_asset` and
`s_pos` are free; the wallet uses a fresh random rho and a throwaway `ask`/`nk`,
so `nf` is unique and `rk` + `spend_auth_sig` verify like a real spend; the
chain records `nf` like any nullifier). A dummy output has `o_value = 0`, a
random `o_pc`, a ciphertext to a throwaway key, and 112 random bytes of
`out_ciphertext`. Neither needs a flag: a value-0 term adds nothing to cv.

Known lint: nargo's "Brillig call isn't properly covered" fires on the two
hint calls; a false positive (every hint output enters a constraint: ctr feeds
the Poseidon2 defining x; y the curve equation and the sign check).

### 2.3 Bundle

    Action  { anchor, nullifier, commitment, cv (x‖y, 64 B), ciphertext (676 B),
              proof (14,656 B), rk (x‖y, 64 B), spend_auth_sig (96 B),
              out_ciphertext (112 B) }
    Balance { denom, amount: u64 > 0 }                         value LEAVING the pool
    Bundle  { actions[2..32], balances[], binding_sig (96 B) }

Stateless rules (`types.Bundle.ValidateBasic`, `orchard.Bundle.ValidateBasic`):

- `MinActionsPerBundle = 2` .. `orchard.MaxActions = 32` actions (padding with
  dummies); param `max_actions_per_bundle` (2..32, default 16) caps lower.
- Every field canonical; every `cv` a Grumpkin point; every `rk` an on-curve
  non-infinity Grumpkin point; nullifiers distinct.
- **One anchor per bundle**: every action proves against the same anchor
  (dummies included), so dummies cannot be told from real spends by anchor.
- Every action ciphertext is exactly `NoteCiphertextBytes` = 676 (a v2 note
  ciphertext with 512-byte encrypted memo; dummies too).
- Every `out_ciphertext` is exactly `OutCiphertextBytes` = 112 (outgoing
  viewing ciphertext `earth.out.v2`; random 112 bytes for dummies).
- Every `spend_auth_sig` is exactly `SpendAuthSigSize` = 96 bytes.
- Every proof exactly `ProofBytes` = 14,656.
- Balances positive, one per denom, valid denoms, at most `2 × actions` (a
  balance of an asset no action touches has no discrete log a signer could
  know).
- Binding signature exactly 96 bytes.
- `MaxBundlesPerMsg = 1`: every private msg carries exactly one bundle.
- Gas params are bounded together: `bundle_gas + max_actions_per_bundle x
  (proof_verification_gas + 2 x note_gas)` must be at most
  `MaxBundleShapeGas` (60M of the 100M block), so the largest msg the
  params allow can always be included.

Only positive balances exist: value enters the pool through `MsgShield` and
chain mints (`MintNote`), never through a bundle. Only registered denoms may
carry a balance.

### 2.4 Digest and sighash

    digest(bundle) = H(TAG_BUNDLE, N,
                       anchor_0, nf_0, cm_0, cvx_0, cvy_0, rkx_0, rky_0,
                       Bytes(ct_0), Bytes(out_ct_0), …,
                       M, AssetID(denom_0), amount_0, …)

    Signal(type, chain, fields…) = H(TAG_SIGNAL, Bytes(type), Bytes(chain), fields…)

    sighash = Signal(msg_type_url, chain_id,
                     K, digest(bundle_0), …, digest(bundle_K−1),
                     Bytes(memo), timeout_height, gas_limit,
                     msg fields…)

N, M, K are counts (K keeps a digest from posing as a field). `memo` is the tx
body's memo (UTF-8 bytes; `Bytes("")` for none), `timeout_height` the body's,
`gas_limit` the auth info's fee gas limit, both u64 (0 when unset)
(`orchard.Sighash`, `types.SighashOf(ctx, msg, ac)`; the private ante records
the tx fields with `types.WithTxFields`). Nothing left in an unsigned private
tx can change without changing the sighash.

Every action proof binds the sighash; every binding signature and every
spend-authorization signature signs it; every other proof in the msg
(membership, passport via its signal, stake, vote, claim, move) binds it as
its signal. The per-msg fields are listed with each msg below.

### 2.5 Binding and spend-authorization signatures

**Binding signature** (proves value conservation across the bundle):

    bvk = Σ_i cv_i − Σ_a amount_a · G_a
    bsk = Σ_i rcv_i  mod n                              (wallet)
    sig = Rn.x ‖ Rn.y ‖ s   (96 bytes)
          k  = SHA-512(bsk ‖ sighash ‖ 32 random bytes) mod n,   Rn = k·R
          e  = Poseidon2(TAG_BSIG, Rn.x, Rn.y, bvk.x, bvk.y, sighash)
          s  = k + e·bsk mod n
    verify: Rn on curve and ≠ O, s < n, bvk ≠ O, s·R == Rn + e·bvk

`bvk = O` is refused (with bsk = 0 anyone could re-sign another sighash).

**Spend-authorization signature** (RedDSA-style Schnorr over `G_SPEND`, proves
knowledge of `ask` on every bundle action, stake proof, and stake vote):

    rk  = ak + alpha · G_SPEND                          (in-circuit public input)
    rsk = ask + alpha  mod n                            (wallet; rsk ≠ 0)
    sig = Rn.x ‖ Rn.y ‖ s   (96 bytes)
          k  = SHA-512("earth.sasig.nonce" ‖ rsk ‖ sighash ‖ 32 random bytes) mod n,
          Rn = k · G_SPEND
          e  = Poseidon2(TAG_SASIG, Rn.x, Rn.y, rk.x, rk.y, sighash)
          s  = k + e·rsk mod n
    verify: rk on curve and ≠ O, Rn on curve and ≠ O, s < n,
            s · G_SPEND == Rn + e · rk

`rk = O` is refused (`ErrIdentityRk`). Because `alpha` is freshly sampled per
action/proof, `rk` is unlinkable to `ak` and across spends of the same owner.
Go: `zk/orchard/binding.go`.

### 2.6 Soundness

Claim: if every action proof and the binding signature verify, then for every
asset a, Σ spent notes of a = Σ created notes of a + public amount_a.

1. **Notes.** A real spend (value ≠ 0) opens a commitment in the tree under
   the anchor; its nullifier is a function of the note (nk, rho, position),
   so it is spent once: duplicates are refused within a bundle and across
   txs (nullifier set). A value-0 spend contributes nothing.
2. **Value.** Each `cv_i = Σ_B α_iB·B + rcv_i·R` over bases
   B = hash_to_point(TAG_GEN, a, c) with α = +s_value for the spend's base and
   −o_value for the output's. A valid signature gives knowledge of bsk with
   bvk = bsk·R, hence Σ_B (Σ_i α_iB − pub_B)·B + (Σ rcv_i − bsk)·R = O. The
   bases and R are independent random-oracle points, so under discrete log
   every coefficient is 0 mod n. Per base |Σ| ≤ MaxActions × 2 × (2^63−1) +
   (2^64−1) < 2^70 ≪ n, so they are 0 over the integers: per base, spent =
   created + public. `MaxActions = 32` is part of this argument.
3. **Per base ⇒ per asset.** A base is bound to one asset (hashed into x; the
   circuit uses the same asset for the commitment). A non-least ctr is
   harmless: its base carries no public balance and no known relation to
   anything, so value under it cancels only against value under it.
4. **The −G case.** Try-and-increment yields two points per (asset, ctr),
   (x, y) and (x, −y) = −G_a, with the known relation G + (−G) = O; outputting
   v under G_a and v under −G_a would net to zero and the binding signature
   would verify (Go: `TestNegatedBaseInflation`). The circuit's
   `y ≤ (p−1)/2` leaves one of the two (nargo tests
   `test_negated_output_base_rejected`, `test_negated_spend_base_rejected`).
   **The chain cannot detect this; the circuit check is the only defence.**
   Grumpkin has prime order (no torsion); its GLV endomorphism maps G_a to
   λ·G_a (canonicality preserved); a base equal to another's image needs a
   targeted Poseidon2 preimage or a ~2^127 birthday search.
5. **Non-malleability.** Every proof binds the sighash, which binds every
   field of every bundle, the msg and the tx fields. A relayer can neither
   re-sign (needs bsk) nor move proofs; dropping or adding actions breaks bvk.
6. **Value bound.** No circuit opens or creates a commitment to a value above
   2^63−1 (`note_cm` and `stake_cm` range-check before hashing): the output
   bound is what stops a bundle making a note no wallet sees; the input bound
   makes the argument need no induction over the tree's history.
   `TestOrchardOutputAboveNoteMax` (zk/ultrahonk): a balanced bundle with a
   2^63 output does not verify. Not notes, not bounded: the stake circuit's
   public `v_in`/`v_out` and a bundle's public Balance (u64), which the chain
   sees.

---

## 3. Trees and roots

All note trees are append-only depth-32 Poseidon2 Merkle trees
(`zk/merkle`, `Depth = 32`).

### 3.1 Pool note tree (x/shielded)

Pool notes (`MsgShield`, bundle outputs, chain mints). Its root is recorded at
the end of every block that changed it; an anchor is valid for
`root_window_seconds` (default 14 days, at most a year) after it stopped being
the latest. CheckTx (and recheck) refuses an anchor that lapses within
`AnchorCheckTxMarginSeconds` (120 s) of the last block's time (pick a newer
one); PrepareProposal leaves out a private tx certain to fail on a lapsed
anchor. At most `RootPruneLimit` (20) roots are pruned a block.

### 3.2 Identity tree (x/personhood)

Identity leaves `H(TAG_LEAF, idc, dsc_key, country, activated_at,
predecessor_at)` (country = `CountryField`: the two ASCII bytes of an ISO
3166-1 alpha-2 code, 0 for unknown; predecessor_at the switch or re-entry that
created the leaf, 0 for a passport never registered). A switch or expiry
zeroes the old leaf. Membership proofs prove against a recent identity root.

**Succession leaves.** When a passport registers to `idc_new` and its last
registration (live, or lapsed: `PassportsSeen` keeps the last idc) was to
another `idc_old`, the chain appends `H(TAG_SUCC, idc_old, idc_new)` (`TAG_SUCC`
= "earth.succ") to the identity tree right after the new identity leaf. It is
never zeroed and is exported in genesis (`successions`, with `passports`
carrying each passport's last idc). Every idc is registered at most once, by
one passport (6.1, `used_idcs`), so a succession always links two identities
of one passport and an identity appears in at most one chain, once. Another tag and arity than an identity
leaf, so no membership proof can use one. Both idcs are already public in
the passport's registration records, so the leaf discloses nothing new; a
move proof shows one is in the tree without saying which.

### 3.3 Stake note tree (x/shieldedstaking)

    spc    = H(TAG_SPC, owner_pk, rho, rcm)
    label  = 0, or H(TAG_SLABEL, move_key, move_time, exposed)
    cm     = H(TAG_STAKE, AssetID(stake denom), amount, spc, label)
    nf     = H(TAG_SNF, nk, rho, position)
    gw     = H(TAG_GW, nk, rho)                 Groundworks tag (8.6)

The stake denom names the validator and the note's **stake vintage** (the UTC
month its stake was last checked in, 8.9): `derth/<valoper>/<YYYYMM>`, or the
unsuffixed `derth/<valoper>` for the base vintage (the chain's genesis
month). Every `derth/` denom,
either form, is not a coin and not a pool asset (`ExcludeAssetPrefix`:
shielded-only for every transparent path; the dex refuses it). Stake notes are
**owner-locked**: the stake circuit outputs only stake pcs of the spender's
own owner_pk. **The chain mints no stake note**: every stake note is an
output of a stake proof (section 8). Root window `stake_root_window_seconds`
(default 14 days, from when a root stopped being the latest, as in 3.1). The tree records its empty root at the first block (a
first delegation pads its input and proves against an anchor before any note
exists). Roots and size are recorded at the end of every block that changed
them (`StakeLatestRoot`).

### 3.4 Stake nullifier tree (`zk/indexed`, keeper `nf_tree.go`)

An indexed (sorted, Aztec-style) tree on a depth-32 Poseidon2 Merkle tree,
holding every spent stake nullifier:

    leaf_i     = H(TAG_SNFL, value, next_value, next_index)
    sentinel   = leaf 0 = (0, smallest value, its index); written by the first insert
    empty slot = 0 (no tagged hash is 0, so it is never a leaf)
    next_value = 0 (next_index 0) for the largest value

Insert nf (nonzero, absent): low = the leaf with the largest value < nf (the
sentinel if none); append (nf, low.next_value, low.next_index) at the next
index n; set low to (low.value, nf, n). nf is absent iff some leaf has
value < nf and (nf < next_value or next_value = 0). Values compare as
integers (32-byte big-endian encodings sort the same way).

Empty root (sentinel alone, size 0 or 1): `indexed.EmptyRoot` =
`0x18f5a2d2d3273f584793e90ac9bf77abf0ff2a05a101cd5943eaf7bbd0bd5b10`.

State: value -> leaf index (`StakeNullifiers`), leaf index -> value
(`StakeNfValues`, insertion order), nodes, size (sentinel included), and the
root and size recorded at the end of every block that changed it
(`StakeNfLatestRoot/Size`). No root window: only snapshots prove against it.
Each insert rewrites two paths.

### 3.5 Slash debt tree (`zk/debt`, keeper `debt_tree.go`)

An indexed depth-32 Poseidon2 tree with one row per **slashed** redelegation
move (section 8.7):

    leaf = H(TAG_DEBTL, key, next_key, next_index, retained)    sentinel leaf 0

A move with a row is worth its row's `retained`; a move absent (low leaf
below it, successor above or none) is worth its whole exposure. Rows are
written only in BeginBlock (so the root is stable through a block's txs) and
never removed. Proofs use the **current** root only. Empty root (`debt.EmptyRoot`)
= `0x0cea3d3e26cd2710109d7cbff5bf48570ba54332f812d538893f0958007f6903`.

### 3.6 Proposal snapshots

When an x/gov proposal enters voting, x/shieldedstaking takes a
`ProposalSnapshot`: the stake note tree's latest recorded root and size
(`root`, `tree_size`) and the nullifier tree's (`nf_root`, `nf_size`), each as
of the end of the last block that changed it, so they describe one moment. A
note under `root` was unspent then iff its nullifier is absent under
`nf_root`. A snapshot taken after a failed root recording (`RootsStale`) takes
no roots: no note votes on that proposal. A proposal x/gov cancelled takes
no stake votes. Per-validator supply is
checkpointed lazily (`SupplyCheckpoints`) for the tally.

---

## 4. Circuits

All proofs are bb v5.0.0 UltraHonk ZK (noir-recursive), exactly **14,656
bytes** (458 field elements) for every circuit; `zk/ultrahonk.Verify` and
every stateless check (`CheckProofLength`) require exactly that length. Gate
counts (`bb gates`, nargo 1.0.0-beta.22):

| Circuit | Public inputs (in order) |
| --- | --- |
| action | anchor, nf, cm_out, cv_x, cv_y, rk_x, rk_y, sighash (8) |
| stake | anchor, asset, nf_0, nf_1, cm_out, v_in, v_out, clear_before, debt_root, cr_asset, cr_nf, cr_cm, cr_v_in, cr_move_time, gw_0, gw_1, cr_gw, gw_out, w_out, cr_gw_out, cr_w_out, p_key, p_time, p_ex, rk_x, rk_y, sighash (27) |
| vote | note_root, nf_root, debt_root, asset, weight, proposal_id, vnf_0, vnf_1, rk_x, rk_y, sighash (11) |
| membership | root, scope, nullifier, signal, excluded_dsc, excluded_country, max_activation, max_predecessor (8) |
| move | root, scope, old_nullifier, new_nullifier, signal (5) |
| claim | root, scopes[0..6], nullifiers[0..6], signal, max_activation (17) |
| passport (33 `lean_poa_*` variants) | current_date, address, nullifier, dsc_key, idc (5, fixed in code; `address` carries the registration binding, `current_date` is pinned to block time) |

All shielded circuits fit the bundled SRS (`2^15 + 1` points); the prover's
SRS hint must be at least the circuit's dyadic size.

### 4.1 Stake circuit (`circuits/stake`)

Two lanes, one owner (`ak, nk`), every input under `anchor`; every note amount
≤ 2^63−1; proves `rk = randomize_ak(ak, alpha)` (enforcing `ak` on curve and
non-infinity) and `owner_pk = H(TAG_OWNER, ak_x, ak_y, nk)`.

- **Lane A** (`asset`): up to two inputs, one output; `v_in` credited,
  `v_out` leaving. At most one labelled input, which either
  - **keeps** its label: the output carries the same label and exposure, and
    `in_0 + in_1 − exposed + v_in == out − exposed + v_out` (only unexposed
    value moves); or
  - **clears** it, once its window has closed (`move_time < clear_before`):
    the exposure is worth `retained` (`debt_retained` against `debt_root`),
    and the output is unlabelled:
    `in_0 + in_1 − exposed + retained + v_in == out + v_out`.
- **Lane B, the credit lane** (`cr_asset`): one unlabelled input (or
  padding), one output = `cr_in + cr_v_in`. With `cr_move_time ≠ 0` (a
  redelegation) the output is labelled (`move_key = cr_nf`, the lane's own
  nullifier; `move_time = cr_move_time`; `exposed = cr_v_in`).
- **Padding.** An amount-0 input publishes 0 or its own would-be nullifier
  (still derived from nk); an amount-0 output publishes 0 or the zero note's
  commitment.
- **Groundworks tags.** Every input publishes `gw = H(TAG_GW, nk, rho)`
  (`gw_0`, `gw_1`, `cr_gw`; a padding input 0 or its own, as for
  nullifiers). Each output may vote: `gw_out` (`cr_gw_out`) is its own tag
  and `w_out` (`cr_w_out`) its unexposed amount, the weight that counts now
  (lane A `out − exposed`; lane B, when labelled, the input's part `cr_in`),
  or both 0. A padding output cannot vote. A tag needs no tree position.
- **Pending exposure.** A voting lane-A output that keeps a label publishes
  it as `(p_key, p_time, p_ex)` = the label's (move_key, move_time,
  exposed); otherwise all three are 0. The credit lane's exposure is the
  credit itself (`cr_nf`, `cr_move_time`, `cr_v_in`), public already. The
  chain counts both once the move's window closes (8.6).
- Binds sighash.

The chain fixes per msg the assets, `v_in`, `v_out`, `cr_v_in`,
`cr_move_time`, `debt_root`, `clear_before` and which slots must be zero.
`clear` is a witness: the circuit checks `clear_before` and `debt_root` only
when it clears; the chain checks them on every proof (section 8.2).

### 4.2 Vote circuit (`circuits/vote`)

`MAX_NOTES = 2` slots, one owner (`ak, nk`):

    private  ak_x, ak_y, alpha, nk; per slot i: amount_i, rho_i, rcm_i, pos_i, path_i[32],
             label fields, low_value_i, low_next_value_i, low_next_index_i, low_index_i,
             low_path_i[32], debt witness
    public   note_root, nf_root, debt_root, asset, weight (u64), proposal_id (u64),
             vnf[0..1], rk_x, rk_y, sighash

    rk = randomize_ak(ak, alpha)                             (checks ak on curve, ≠ O)
    owner_pk = H(TAG_OWNER, ak_x, ak_y, nk)
    slot used (amount_i ≠ 0):
      cm_i = H(TAG_STAKE, asset, amount_i, H(TAG_SPC, owner_pk, rho_i, rcm_i), label_i)
      merkle_root(cm_i, pos_i, path_i) == note_root
      nf_i = H(TAG_SNF, nk, rho_i, pos_i) absent under nf_root (low leaf, as 3.4)
      vnf_i = H(TAG_VNF, nk, rho_i, pos_i, proposal_id)
      value_i = amount_i, or for a labelled note amount_i − exposed + retained
                (debt tree under debt_root, the CURRENT root)
    slot unused (amount_i = 0): vnf_i = H(TAG_VPAD, nk, r_i, proposal_id)   (r_i = rho_i, fresh random)
    0 < weight ≤ Σ value_i;  amounts < 2^63
    bind(sighash)

**Padding.** Every vote publishes two vote nullifiers. An unused slot's
padding nullifier is a Poseidon2 output like a real one, so without nk and
r it cannot be told apart: the number of notes voted is hidden, as is which
slot is padding (wallets place it at random). It never equals any note's
vote nullifier (another tag, and arity 4 against 5: the sponge absorbs the
length), so it can neither take a real vnf nor block one; a prover cannot
aim it at a chosen value (a preimage); and once used on a proposal it is
recorded like a real one, so neither a replayed vote nor another vote
reusing it is accepted. At least one slot is a note (weight > 0 ≤ Σ
values).

### 4.3 Membership circuit

Proves an identity leaf under `root` (the chain checks it is a recent
identity anchor), outputs `nullifier = H(TAG_SN, id_secret, scope)`, binds
`signal`, and excludes a DSC and/or a country (`excluded_dsc`,
`excluded_country`; 0 excludes nothing) and identities activated after
`max_activation` or whose predecessor is after `max_predecessor` (u64;
`NoBound` when unused).

Scopes (`H(TAG_SCOPE, Bytes(kind), args…)`):

| Scope | Args | Used by |
| --- | --- | --- |
| `claim` | UTC day | MsgClaimAnmlDays (claim proof, one scope per day, 6.7) |
| `caretaker` | — | MsgSetCaretaker, MsgMoveCaretaker (move proof) |
| `handle` | — | MsgBindHandle, MsgMoveHandle (move proof) |
| `proposal` | proposal_id, round (0, or 1 after the chamber demoted an expedited proposal) | MsgVoteProposal |
| `removal` | ballot_id | MsgVoteRemoval |
| `propose_removal` | option_id, UTC day | MsgProposeRemoval (nullifier not recorded) |
| `app` | Bytes(contract_address), Bytes(app_scope) | CosmWasm `QueryRequest::Custom` `verify_membership` (`app/wasm_membership.go`) |

The signal of every membership proof is the msg's sighash
(`SignalOf = SighashOf`).

### 4.4 Golden vectors (Go = Noir parity)

- `zk/indexed TestNoirParity` (= Noir `test_go_parity`):
  `nf_leaf(1, 2, 3)` = `0x0cdc3a81748c6389efaa3a6c29b7f4609a8e9f860230b70413e8bef512978276`;
  `vote_nf(0x5eed, 0xa1, 1, 7)` = `0x1ada84dad3e6afde3f370e97edf4df2ee4eeb6b1400d5c5f41882552f578ba2f`.
  `vote_pad_nf(0x5eed, 0x77, 7)` = `0x08d195db55c5c0006ae0d2e8ee33df8cd5286226124074ad37c1d5ebe74b6235`.
- `zk/debt TestNoirParity` (= `test_go_parity_debt`):
  `DebtLeaf(1, 2, 3, 4)` = `0x0b28cc858d976ddad0ede75ca9538f9b5ab36538964f6e241b8e89be2711e82a`;
  `StakeLabel(0x4d4b, 1000, 200)` = `0x2dfbc154973d1d3ec6e03137ba41b5c2cf5119f66cc69e3e58c033a77c80a881`;
  `StakeCM(1, 2, 3, 4)` = `0x0ffc538b4162732774bd5026e7a07bd00d2fe406af55231fa0c255c321ad4232`;
  debt EmptyRoot = `0x0cea3d3e…6903` (3.5).
- `zk/orchard`: R, G_SPEND, G_uerth, G_uanml (1.3) and point-arithmetic vectors, pinned
  in privacy_core.

---

## 5. The private tx

### 5.1 Shape

A private tx is unsigned: exactly one `PrivateMsg`, no signatures, no signer
infos (`ante.NewRouter`; a private msg cannot ride along with signed msgs).
Its authorization is its bundles (and its module's proofs), its replay
protection the nullifiers. Refused: `timeout_timestamp` (use
`timeout_height`), unordered, extension options, a tip, a payer, a granter;
the declared fee must equal the msg's fee in uerth; the tx bytes must be the
canonical encoding of what they decode to (one msg, one tx hash).

### 5.2 Ante order (`x/shielded/ante`, `PrivateMsgDecorator`)

1. Record the tx fields; refuse a bundle over `max_actions_per_bundle`;
   charge `PrivateMsgGas` (`bundle_gas` per bundle + `proof_verification_gas
   + 2 × note_gas` per action) plus the action's fixed gas, before anything
   else. Refuse a `gas_limit` above `PrivateGasCeilingFactor` (3) × the gas
   used ("exceeds what this private tx uses"); wallets declare simulated gas
   + 10%.
2. In FinalizeBlock, admit the actions under `max_private_actions_per_block`
   (counted in the ante's own writes: only txs that pass their ante count).
3. Fee floor: fee ≥ `min_fee` always, and ≥ the node's min gas price × gas in
   CheckTx.
4. State checks, cheapest first: anchors, nullifiers, assets registered, room
   in the tree (outputs + 3), the release map (5.3), then the action's own
   (`CheckPrivateAction`).
5. Verify: the action's own proofs and spend-authorization signatures, then
   every bundle's binding signature, then every action's spend-authorization
   signature (`CheckSpendAuths`), then every action proof. In a block
   proofs run in parallel and the
   first failure in bundle/action order is reported (`orchard.VerifyProofs`,
   deterministic). In CheckTx they run one at a time and stop at the first
   failure (`VerifyProofsSequential`), and proofs seen to verify are cached
   (`CheckTxProofCacheSize` 8,192). Re-checked via `VerifiedCache` on recheck
   (O(1) cache hit when unchanged, immediate eviction on VK or credit-vintage
   change); charged but not required in simulate.
6. Spend the nullifiers, append the outputs, pay the fee to fee_collector
   (x/earth burns half, rounded up: 5.3), pay an unshield's receiver, authorize the
   msg and its action (keyed by SHA-256 of the msg's proto bytes:
   `AuthorizedAction/Result/Positions`).
7. Run the action here if its handler must be atomic with the spend
   (`PrivateActionExecutor.ExecutesInAnte`: dex swaps, deposits and LP
   withdrawals, MsgDelegate, MsgRedelegate, MsgExecuteContractPrivate, MsgSendIBC). A refusal there
   fails the tx in the ante: nothing spent, no fee (except
   `MsgExecuteContractPrivate` in FinalizeBlock, which retains the fee and
   atomically refunds deposited coins on contract revert: 5.8).

The ante's writes and events persist when the msg then fails: a failed
private tx's result still carries its nullifier, note and fee events.
**Indexers must read note, nullifier and fee events from failed private
txs.** Every module handler must refuse unless `AuthorizedAction` returns
what CheckPrivateAction prepared for this very msg, and re-checks state it
depends on.

Cost of junk: a tx failing CheckTx pays nothing and a binding signature is no
filter, so CheckTx does the cheap checks first and costs a node at most one
unseen proof verification per junk tx. In a block every proof is paid for
first: the fixed private gas is consumed before any proof and counts toward
max_gas even when the ante fails, so block gas bounds a block's verification
work. bb's per-proof "verification failed" stderr line is silenced
(bb_log_level 3; `BB_VERBOSE` keeps it). Public nodes should rate-limit
CheckTx per peer (sentries, p2p and RPC limits).

Priority: fee / gas, capped at MaxInt64.

### 5.3 Fees and the release map

**One fee rule.** Every private msg pays its fee out of its bundles' uerth
balance: fee = the uerth balance less the uerth the msg itself moves
(`types.FeeAfter`). The fee must be positive. What a msg moves is explicit
where it is uerth: `MsgDelegate.amount`, `MsgNoteSwap.amount_in` when
`denom_in` is uerth, `MsgAddLiquidityShielded.erth_amount`; every other
fee-only msg pays its whole uerth balance. **MsgSend**,
**MsgExecuteContractPrivate**, and **MsgSendIBC** each name `fee` explicitly:
their uerth beyond `fee` (and every other denom) is released to their
destination (`receiver`, `wasm_vault`, or `shielded_ibc`).

**Release map** (`types.Remainders`, `checkReleaseMap`, refused before
anything is spent): every balance beyond the fee must have exactly one
destination.

- MsgSend: every remainder (all denoms) goes to `receiver`, paid in the ante
  (atomic with the spend); a receiver is named exactly when the balances
  exceed the fee. The receiver must be able to take each coin.
- A msg with an action handler: its remainders must be exactly the denoms
  the handler declares (`ReleasedDenoms`), each send-enabled; the handler
  takes the whole remainder once with `ReleaseToModule(ctx, msg, denom,
  module)`. Delegation: uerth. Swap: its denom_in. LP deposit: both legs. LP
  withdrawal: its pool's `dexlp/<pool>` shares. `MsgExecuteContractPrivate`:
  every deposited denom to `wasm_vault`. `MsgSendIBC`: its single released
  denom to `shielded_ibc`. Everything else: nothing.
- Any other msg releases nothing beyond its fee.

**Pool self-dealing.** `MintNote` and `ReleaseToModule` refuse the pool's own
module as the other side; the pool's module account has no Minter or Burner
permission.

**SendEnabled.** A send-disabled denom is refused at every pool edge: shield,
unshield, a module release (in the ante's release-map check) and a module
mint into the pool. Notes shielded before the switch still move privately.

**Turnstile.** Per denom, `ShieldedIn − ShieldedOut == module balance`
(releases and unshields count out; shields and mints count in).

**Fee split (x/earth `SplitCollectedFees`).** Yes, half of every fee is
burned. At each EndBlock x/earth takes what fee_collector holds (that
block's tx fees only: the emission is minted into it and swept by
x/distribution in BeginBlock) and, per denom, burns `ceil(fee / 2)` and
leaves `floor(fee / 2)`: an odd unit is burned, burned + paid = collected
exactly. The paid half is swept by x/distribution at the next BeginBlock
under the standard rules with `community_tax` 0: to validators by voting
power, then commission and delegators (the module's books' rewards W,
operators' reward escrows, 8.8). A fixed shape, not a parameter. Every fee
lands there: transparent tx fees and every private tx's fee (`payFee`).
Event `gas_fees_split {burned, to_validators}`; the burn is recorded under
source `gas_fees`. (The dex swap fee is a separate 50/50 split, `splitFee`.)

### 5.4 x/shielded params

| Param | Default | Bounds |
| --- | --- | --- |
| `min_fee` | 1,000 uerth | |
| `proof_verification_gas` | 2,000,000 | 1..10,000,000 |
| `note_gas` | 150,000 | 1..1,000,000 |
| `bundle_gas` | 100,000 | 1..1,000,000 |
| `root_window_seconds` | 14 days | 1 s..1 year |
| `max_actions_per_bundle` | 16 | 2..32 |
| `max_private_actions_per_block` | 32 | ≥ max_actions_per_bundle, ≤ 256 |
| `verifying_keys` | action (and any known circuit) | non-empty |

### 5.5 MsgSend and MsgShield

    MsgSend { bundle, receiver, fee }
    sighash fields: Bytes(receiver raw address bytes), fee

`receiver`, `MsgExecuteContractPrivate.contract`, and every staking valoper
must be the lowercase canonical bech32; `MsgBindHandle.address` must be
canonical lowercase bech32m (`erthz1...`); `MsgSendIBC.receiver` is the remote
chain's address string. No private msg carries any other address. An unshield of uerth pays
its fee from what it releases.

`MsgShield` (signed) moves coins into the pool as a note to a pc with a
required v2 ciphertext; refuses a value above 2^63−1 and a send-disabled
denom. The gas grant pays through it.

### 5.6 Chain mints

`MintNote` (module -> note, with a required 636-byte v2 blind ciphertext;
refuses a value above 2^63−1), `MintNoteSplit` (a chain-priced value above
2^63−1 minted as `ceil(v / (2^63−1))` notes to one pc and ciphertext, at most
`MaxSplitNotes` = 128, each its own position and `shielded_mint` event; the
owner checks each position's cm with that position's amount), `MintOpenNote`
(the referral note: no ciphertext; the event carries `diversifier`, `pk_d`,
`rho`, `rcm`). Chain mints have no cv: their value is public and enters through the
turnstile. Every note the chain mints to a hidden owner carries a ciphertext
supplied by the msg that asks for it, bound by that msg's sighash (or
signature) and emitted with the note.

Events: `shielded_note {position, commitment, ciphertext, cv, out_ciphertext}`,
`shielded_nullifier {nullifier}`, `shielded_root {root, tree_size, height}`,
`shielded_shield`, `shielded_mint {…, amount, position, ciphertext; diversifier,
pk_d, rho, rcm for an open note}`, `shielded_unshield`, `shielded_spend_to_module`,
`shielded_fee`, `shielded_asset`, `shielded_vault_deposit`, `shielded_vault_refund`,
`shielded_vault_mint`, `shielded_vault_transfer`, `shielded_vault_burn`, `shielded_vault_swap`,
`shielded_ibc_send`, `shielded_ibc_receive`, `shielded_ibc_refund`.

### 5.7 Assets

`RegisterAsset` admits a denom (asset id `AssetID(denom)`); value bases are
derived. `dexlp/<pool>` is admitted on first use and pool-locked
(`RegisterPoolLockedPrefix`: its notes cannot be unshielded). `derth/` is
excluded (`ExcludeAssetPrefix`).

### 5.8 Shielded contract vaults (`MsgExecuteContractPrivate` & `wasm_vault`)

Contracts can receive shielded deposits (including ANML, which cannot exist
as a transparent user balance) and execute anonymously without revealing a
caller address (`app/wasm_vault.go`, `app/wasm_membership.go`).

    MsgExecuteContractPrivate { bundle, contract, msg, wasm_gas_limit, fee,
                                refund_pc, refund_ciphertext }
    sighash fields: Bytes(contract raw address bytes), Bytes(msg),
                    wasm_gas_limit, fee, Bytes(refund_pc), Bytes(refund_ciphertext)

- **Caller & escrow.** All bundle remainders beyond `fee` (excluding
  pool-locked denoms) are released into the `wasm_vault` module account and
  credited to `(contract, denom)` in `VaultBalances`. The contract is executed
  with `info.sender = WasmPrivateCallerAddress()` (deterministic, unspendable)
  and `info.funds = []` inside a `CacheContext` metered to `wasm_gas_limit`
  with the private-ante authorization stripped (`WithoutAuthorization`).
- **Atomic revert refund.** CheckTx/ReCheckTx skip untrusted Wasm execution
  (deferring it to FinalizeBlock); in Simulate a failing or out-of-gas call
  is rejected cleanly. In FinalizeBlock, contract state writes roll back, the
  `uerth` fee stays paid (preventing free-CPU DoS), and every deposited coin is
  atomically minted back to `refund_pc`/`refund_ciphertext` via `MintFromVault`
  (`MintNoteSplit`).
- **Custom messages (`CosmosMsg::Custom`):**
  - `mint_shielded_note`: debits caller's vault balance and mints a shielded
    note (v2 blind ciphertext; split-note metered).
  - `transfer_vault`: moves a vault balance to another contract and optionally
    executes a callback with `vault_deposit` set for the receiver.
  - `burn_vault`: debits caller's vault balance and burns through `x/earth`.
  - `swap_vault`: swaps caller's vault balance through `x/dex`, crediting or
    burning the output.
  - `deposit_to_vault`: moves transparent bank coins held by the contract into
    its own vault balance.
- **Custom queries (`QueryRequest::Custom`):** `verify_membership` (scoped by
  `AppScope(caller, app_scope)` with signal bound to `(chain_id, caller,
  payload)`), `vault_deposit` (shielded coins deposited into the current
  execution frame), `vault_balance`, `vault_balances`, and `private_caller`.
- **Reentrancy isolation.** Before dispatching any non-Custom submessage
  (`Wasm`, `Any`, `Stargate`, `IBC`, etc.), `earthCustomMessenger.DispatchMsg`
  strips the parent's `vault_deposit` frame (`withoutVaultDeposit`), preventing
  a contract from spoofing or double-counting a deposit via reentrancy.

### 5.9 Shielded IBC (`MsgSendIBC` & `shielded_ibc`)

Users can send shielded pool notes over ICS-20 without exposing a transparent
sender (`MsgSendIBC`, executed atomically in the ante via `app/ibc_shielded.go`),
and receive inbound ICS-20 packets directly into the shielded pool by setting the
packet `receiver` to the `shielded_ibc` module account and attaching a strict
`earth_shield` JSON memo (`{ "earth_shield": { "pc": "<64-hex>", "ciphertext": "<base64 636B>" } }`).

    MsgSendIBC { bundle, source_port, source_channel, receiver,
                 timeout_revision_number, timeout_revision_height, timeout_timestamp,
                 memo, fee, refund_pc, refund_ciphertext }
    sighash fields: Bytes(source_port), Bytes(source_channel), Bytes(receiver),
                    U64(timeout_revision_number), U64(timeout_revision_height),
                    U64(timeout_timestamp), Bytes(memo), U64(fee),
                    Bytes(refund_pc), Bytes(refund_ciphertext)

- **Outbound (`MsgSendIBC`)**: Releases a single send-enabled non-excluded denom
  from the bundle into `shielded_ibc`, initiates `ibctransfer.Transfer`, and records
  `(port, channel, sequence) -> (refund_pc, refund_ciphertext, denom, amount)` in
  `PendingIBCRefunds`. Rejects `src_callback` memos and enforces a 1 MiB ante
  result-size cap. Gas (`PrivateActionGas`): `BasePrivateIBCGas` (150,000) +
  `note_gas × refund_notes` + excess result-byte gas. On ack error or timeout,
  `shieldedIBCMiddleware` atomically mints the refunded amount back to
  `(refund_pc, refund_ciphertext)` via `MintNoteSplitRefund` (bypassing
  `IsSendEnabledCoins` so stranded funds always return).
- **Inbound (`shieldedIBCMiddleware`, IBC v1 & v2)**: Middleware order is
  `boundedIBCModule -> PFM -> ibccallbacks -> shieldedIBCMiddleware -> ibctransfer`.
  Direct transfers to `shielded_ibc` are blocked by `x/bank` `SendRestriction`
  outside an explicit `ShieldedIBCDepositContext`. Valid `earth_shield` receives
  execute inside a `CacheContext`, reject `dest_callback` co-occurrence, and mint
  to the shielded pool via `MintNoteSplit`; any failure rolls back state and
  returns an IBC error acknowledgement. `Query/ShieldedIBC` (`/earth/shielded/v1/ibc`)
  reports the module account address.

---

## 6. Personhood and handles

All personhood private msgs carry `Bundle fee = 1` (its only balance is the
uerth fee) and, except MsgRegister, a membership proof whose signal is the
sighash. Gas: `proof_verification_gas + writes × note_gas` with writes:
MsgClaimAnmlDays 1 + days (a claim proof, priced as one; single-day MsgClaimAnml is retired, 0 gas),
MsgSetCaretaker 4, MsgMoveCaretaker 6, MsgBindHandle 9,
MsgMoveHandle 4 (the two moves carry a move proof instead, priced the same);
MsgRegister: passport proof gas + DSC verification gas + 6 × note_gas (one
for a succession leaf).

| Msg | sighash fields |
| --- | --- |
| MsgRegister | idc, pc_anml, Bytes(ciphertext_anml), pc_erth, Bytes(ciphertext_erth), affiliate, Bytes(signature_algorithm), every public signal in order |
| MsgClaimAnml | day, pc, Bytes(ciphertext) |
| MsgClaimAnmlDays | first_day, day, pc, Bytes(ciphertext), claim.root, len(claim.nullifiers), claim.nullifiers… |
| MsgSetCaretaker | (option_id, percent) per entry, membership.root, membership.nullifier, max_predecessor |
| MsgBindHandle | Bytes(handle), Fr(diversifier), Bytes(pk_d), Bytes(auth_d) (0 / empty / empty for a release), membership.root, membership.nullifier, max_predecessor |
| MsgMoveCaretaker | move.root, move.old_nullifier, move.new_nullifier |
| MsgMoveHandle | Bytes(handle), move.root, move.old_nullifier, move.new_nullifier |

### 6.1 Registration

The passport proof's `address` public input must equal

    RegistrationBinding = H(TAG_REG, Bytes(chain_id), idc, pc_anml, Bytes(ciphertext_anml),
                            pc_erth, Bytes(ciphertext_erth), affiliate)
    affiliate = 0, or H(TAG_AFFILIATE, Bytes(affiliate_handle))

so a registration cannot be replayed onto another network, and whoever relays
it cannot swap the notes, ciphertexts or referrer. The chain verifies the DSC
against the CSCA trust store, binds it to the proof's dsc_key, pins
current_date to block time and dedups on the passport nullifier.

**The registrant knows the identity's secret.** The register circuit takes
the identity secret as a private witness and outputs `idc = H(TAG_ID,
id_secret)` as its fifth public input (index 4); the chain requires it to
equal `MsgRegister.idc`, or refuses with `ErrBadPublicInputs`. The register
layout `[current_date, address, nullifier, dsc_key, idc]` is code
(`types.Register*Input`), not a param, and a proof with any other number of
public inputs is refused: a governance swap of the nullifier and idc
positions would otherwise make the fresh idc serve as the passport nullifier,
so one passport could register without limit (audit R3-C3).
This holds for a first registration, a re-entry and a switch alike. Without
it a holder could register her passport to an idc that someone else chose,
whose secret only they know (audit R2-B1): the succession the chain then
writes would let them move her handle or caretaker split to that identity,
from which she could never move it back.

**Fresh identities only.** An idc that has ever been registered, by any
passport, is refused (`ErrIdcUsed` 1130, in the ante, before the proof): the
chain keeps the set `UsedIdcs` (genesis `used_idcs`, field 23, which must
hold every registration's, passport's and succession's idc). So one idc is
never in two passports' chains, and a switch back to an earlier identity
(A → B → A) is refused: it used to carry A's moved-out marks onto the live
identity and strand a handle or split moved to B (audit R2-B2). Every
registration, switch and re-entry uses a fresh identity secret; a wallet
never re-registers a retired one. The set also cannot be used to block
someone: occupying an idc needs its secret.

**Register circuits.** `params.verifying_keys` maps a variant id (the msg's
`signature_algorithm`) to its key; genesis carries 33, one per DSC key
type, signature padding and hash profile (the mobile repo's
`circuits/variants.json` and `PASSPORT_COVERAGE.md`): RSA-2048/3072/4096
with PKCS#1 v1.5 or PSS and any exponent in [3, 2^17), ECDSA on P-224, P-256,
P-384, P-521 and brainpoolP224r1/256r1/384r1/512r1, each with the data-group,
eContent and signature hashes real passports carry (SHA-1 to SHA-512, mixed
where they mix). Every variant has the same five public inputs
(current_date, address, nullifier, dsc_key, idc), so the registration path
is one. The variant a prover names is not trusted for
anything: a proof under a hash or padding the passport does not use needs a
preimage or a forged signature, and the key type is bound by the
commitment. SHA-1 is accepted (issuer-formed inputs: a forgery needs a
second preimage); governance can drop those variants once the last SHA-1
passports expire (about 2027–2028).

**DSC commitment** (`certs.DscCommitmentOf`, `poa_core::dsc_commitment*`):
ECDSA Poseidon2(tag, x‖y) with tags P-256 1, P-384 2, P-521 3,
brainpoolP256r1 4, brainpoolP384r1 5, brainpoolP512r1 6, P-224 8,
brainpoolP224r1 9; RSA Poseidon2(10, e, modulus big-endian), the exponent
being a circuit witness (tag 7, RSA without it, is retired). A curve stated
as explicit ECParameters is that curve only when p, a, b, G and n all match
and the cofactor is 1. x/pki verifies the DSC's CSCA signature natively:
RSA PKCS#1 v1.5 (SHA-1 to SHA-512, SHA-224 included), RSA-PSS (MGF1 over
the message hash and trailer 1 only, else refused), ECDSA on any of those
curves or an explicit one.
`ciphertext_anml`/`ciphertext_erth` are required 636-byte v2 blind ciphertexts.
`MsgRegister` fields: fee 1, proof 2, public_signals 3, signature_algorithm 4,
dsc_der 5, idc 6, pc_anml 7, ciphertext_anml 8, pc_erth 9, ciphertext_erth 10,
affiliate_handle 15; 11–14 reserved.

A new registration (or one re-entering after its last lapsed) appends the
leaf, mints 1 ANML to pc_anml and the registrant's half of the reward to
pc_erth. **Referral note**: when it names `affiliate_handle` (a live handle;
else `ErrNoReferrer` 1121), the chain mints the referrer's half itself, with
`MintOpenNote`, to the address the handle resolves to at execution:

    pc  = PC(dpk(handle diversifier, handle pk_d), rho, rcm)
    rho = H(TAG_REFERRAL, nullifier, leaf_index, 0)
    rcm = H(TAG_REFERRAL, nullifier, leaf_index, 1)       (privacy.ReferralOpening)

(nullifier = the passport nullifier, leaf_index = the new identity leaf:
unique per registration). The note has no ciphertext; its `shielded_mint`
event carries `diversifier`, `pk_d`, `rho`, `rcm` (hex) beside `amount` and `position`;
the handle owner's wallet checks `pk_d == ivk · g_d` (deriving `dpk`) and
checks the cm. Publishing the opening is safe: recipient and amount are
public, and the spend nullifier needs nk. With no referrer only the
registrant's half is drawn; the other half stays in the option's pool. A
handle that stops resolving between the ante and execution lands the
registration unreferred. The `register` event carries `handle`, `referral`
(amount) and `referral_position`.

A registration for a passport with a live registration is a **switch**: the
old leaf is zeroed, the new one appended, nothing paid. A switch to the same
idc is refused (`ErrRegistrationReplay` 1123); to any other idc registered
before, `ErrIdcUsed` 1130. A switch whose DSC differs
from the live registration's is refused (`ErrSwitchSignerMismatch` 1127); a
switch counts against its signer's daily cap (shared with registrations; the
network and country counters do not move; over it, 1113).

**Per-passport switch rule.** A switch's proof must carry a `current_date`
strictly later than the live registration's (`Registration.proof_date`;
otherwise `ErrSwitchProofStale` 1128). Proof dates are days pinned to block
time within the skew, so one passport switches at most once per day (after a
burst of at most the few dates the skew admits): a single holder cannot fill
the signer cap its signer's other holders share; filling it takes about a
cap's worth of distinct passports under that signer. The same rule makes a
registration proof that reached a block but failed (public, binding never
marked used) unreplayable once its holder has registered again that day or
later; a third party cannot force a switch with it. Wallets: prove a switch
on today's UTC date, and keep the id_secret of any broadcast registration
until its `current_date` has left the skew window (a failed one may still
land within it).

Known lag: membership checks the anchor, not the registration's expiry; an
expired registration proves until the expiry sweep zeroes its leaf (at least
budget/8 per block; normally the block it expires).

### 6.2 Handles

A registered human's name in a public directory, resolving to a diversified
shielded address `erthz1...` (`0x02 || diversifier(11) || compress(pk_d)(32) || compress(auth_d)(32)`, 76 bytes / 134 chars).
On-chain `Handle` stores `(diversifier, pk_d, auth_d)`, and `MsgBindHandle` binds `Bytes(auth_d)` in its sighash.
One handle per human: claimed with a membership proof in the handle scope.

- Live while now < expires_at (resolves; the owner renews by binding again:
  now + handle_lease_seconds). Renewal period while expires_at ≤ now <
  expires_at + handle_renewal_seconds: does not resolve, only the same
  nullifier may renew (under the claim bound), cannot be moved. Free after
  that (swept).
- **Renewal rule, exactly.** The holder (the handle-scope nullifier holding
  it) may renew **at any time** while it is live or in its renewal period
  (defaults: lease 365 days, renewal period 30 days; at most 2 years and 1
  year). There is no early window: a renewal is a MsgBindHandle of the same
  handle, and it sets `expires_at = block time + handle_lease_seconds`, so
  the new lease runs from the renewal, not from the old expiry (renewing
  early does not stack; the unused part is dropped). While the handle is
  live the renewal is unbounded (any `max_predecessor`); in the renewal
  period it is treated as a claim and needs the claim bound below, so an
  identity that switched away and back cannot revive it. After the renewal
  period the holder has no priority: the handle is free and anyone may
  claim it (`handleStatus`, `handleClaimable`, `handleStatement`,
  `applyBindHandle`; test `TestHandleLifecycle`).
- **Claim bound**: a claim, or a renewal or change of a handle that is not
  live, needs `max_predecessor < now − the longest handle lease ever in force
  − ActivationMarginSeconds (86,400)`, so anything a predecessor identity held
  has lapsed. A prover holding a live handle renews or changes it unbounded.
  One live handle per passport across identity switches.
- A change frees the old handle at once; a release frees it at once.
- **Moves (MsgMoveHandle, MsgMoveCaretaker).** A live handle, lease and
  all (or a live caretaker split, expiry and percentages), passes from an
  identity to the identity that succeeded it under the same passport, and
  only there. The msg carries a **move proof** (circuits/move, section 6.6);
  the chain fixes its scope (handle or caretaker), takes the msg's sighash as
  its signal, requires a recent identity root, that `old_nullifier` holds the
  handle (live) or split (live), and that `new_nullifier` holds none and
  never moved one away; afterwards `old_nullifier` may never claim or cast
  again (`ErrHandleMovedOut` 1125, `ErrCaretakerMovedOut` 1126). A proof that
  does not verify: `ErrInvalidMove` 1129. Why this keeps one live handle (and
  one split) per passport, daily switchers included: a move needs the
  chain's succession leaf (old, new), which exists only between consecutive
  identities of one passport, and the successor's live leaf; each identity
  holds at most one; a moved-out identity takes no more; and claims and
  casts still need the predecessor bound. A move to another person's
  identity has no succession leaf, so no proof.
- **What a move guarantees, and what it does not (audit R2-B1).** A holder
  cannot make a buyer's identity her successor: registration proves
  knowledge of the idc's secret, and an idc is registered once (6.1). So
  every identity in a passport's chain is one whose secret the passport's
  holder had when she registered it, and whatever moves along the chain
  stays hers to move again: after her next switch she can move it on from
  any identity she held, with secrets she knows. A buyer gets no on-chain
  assurance. To receive a split or handle he needs the secret of her
  successor identity, which she keeps knowing (she can move it away after
  her next switch). Sharing a secret remains possible, but only as an
  unenforceable promise, as with any key. What remains is selling the
  passport itself: a seller who hands the buyer her passport data (DG1 and
  SOD, which NFC reads with the MRZ) and her old secret lets him register
  her passport to his own identity and move her split or handle there, for
  one lease. That is a sale of the personhood, name and document number
  included, which no passport-based scheme can stop; a register proof run
  as a multi-party computation (her passport, his id_secret) would do the
  same without showing him the data. Both are listed in 13.
- **A move is one step.** It goes from an identity to its immediate
  successor, and only while that successor is live (its leaf in a recent
  root). There is no succession (A, C) after A → B → C, and A → B needs B
  live, so a handle or split still at A after the next switch can no
  longer move: it lapses at its lease end. Wallets move before switching
  again, and warn (or block) a switch while the current identity's
  predecessor still holds a handle or split.
- `HandleEntry.owner` (Query/Handle, Query/Handles, field 6): the
  handle-scope nullifier holding it, 64 lowercase hex characters, "" for a
  handle never claimed. Events `handle_bound` and `handle_released` carry
  `owner`; `handle_moved` carries `owner` (new) and `previous_owner`
  (both the move proof's public nullifiers).
- Self-referral residual: a lapsed registrant still holding a live handle may
  re-register and name it, paying the referral half to themself; bounded by
  per-passport re-entry and the referral half.

### 6.3 Caretaker splits

`MsgSetCaretaker` files a split in the caretaker scope (a refresh replaces
it); a new split (one the prover does not hold live) needs
`max_predecessor < now − caretaker lease − activation margin`. A split past
its expiry that the sweep has not reached is not held. `MsgMoveCaretaker`
moves a live split to the successor identity (6.2, moves; event
`move_caretaker` with `nullifier` and `previous_nullifier`).

### 6.4 Lease bounds

`Query/LeaseBounds` (`/earth/personhood/v1/lease_bounds`): `block_time`,
`activation_margin_seconds`, `handle_lease_seconds` (the longest ever in
force), `handle_claim_bound`, `caretaker_lease_seconds` (including a held
longer lease after a cut), `caretaker_cast_bound`,
`caretaker_lease_hold_until`. Wallets compute max_predecessor from these,
never from Params.

### 6.5 Sweeps

Lapsed caretaker splits are swept first on their own limit. Then one
retirement budget per block is shared by four sweeps, in order: revoked-DSC
purge, registration expiry, used bindings, handles. The
purge gets the largest share; each later sweep is guaranteed budget/8 (at
least 1); a second round hands what is left to sweeps that used their whole
allowance. A registration a sweep cannot retire is passed over for
a day, then retried. A recurring identity root moves its by-time entry.

### 6.6 Move proofs (circuits/move)

Private witness: `old_secret`, `new_secret` (the two identity secrets),
`succession_index` and `succession_siblings` (the succession leaf's path),
`dsc_key`, `country`, `activated_at`, `predecessor_at`, `leaf_index`,
`siblings` (the successor's live identity leaf and its path). Public, in
order: `root, scope, old_nullifier, new_nullifier, signal`. Constraints:

    succession = H(TAG_SUCC, H(TAG_ID, old_secret), H(TAG_ID, new_secret))  in the tree at root
    H(TAG_LEAF, H(TAG_ID, new_secret), dsc_key, country, activated_at, predecessor_at)  in the tree at root
    old_nullifier = H(TAG_SN, old_secret, scope)
    new_nullifier = H(TAG_SN, new_secret, scope)
    signal bound (the msg's sighash: chain id, tx fields, fee bundle, handle)

Nothing else is revealed: not which leaves, not the idcs, no passport data.
The successor must still be live at a recent root, so a move is made while
the successor holds the passport's live registration (before it switches
again; one step only, 6.2).

**When to move (wallets).** The successor stays live until the passport's
next switch, so there is no need to move at once, and a move right after a
switch links them by timing: switches are rare public MsgRegister txs (both
idcs and the passport nullifier are on the registration record), and a
`handle_moved` or `move_caretaker` a few blocks later ties the handle, its
shielded address (`erthz1...`), or the split to that passport for anyone who can compute the
passport nullifier. The move's anonymity set is the successions whose
successor is still live, small at first. So the wallet, once a switch has
landed, suggests waiting a random delay (hours to days) before moving and
lets the user choose when to move; it never sends a move on its own (a move
spends a fee, which only the user starts). It reminds the user to move
before switching again, since a move is one step. Replays: the sighash binds the
fee bundle (spent once) and the handle; the scope separates handle from
split moves; the old nullifier is moved out. nargo tests (12): the move,
one step of a chain, and refusals for another passport's identity,
backwards, skipping a successor, a zeroed successor, a succession leaf
passed off as the identity leaf, wrong old or new secret, another scope,
a recipient nullifier not the successor's, and a wrong root.

### 6.7 Claims for a run of days (`circuits/claim`)

MsgClaimAnmlDays claims the consecutive UTC days `first_day..day` at once:
`day` is today, at most `ClaimWindowDays` (7) days, and one ANML per day
minted as one note. The chain fills the claim circuit's seven scope slots
with `ClaimScope(first_day + i)` and zeros, and checks each day's
`(day, nullifier)` is unrecorded: MsgClaimAnml records the same key, so a
day is claimed once whichever msg claims it.

Private witness: as membership (4.3). Public, in order: `root,
scopes[7], nullifiers[7], signal, max_activation`. Constraints:

    H(TAG_LEAF, H(TAG_ID, id_secret), dsc_key, country, activated_at, predecessor_at)  in the tree at root
    nullifiers[i] = H(TAG_SN, id_secret, scopes[i]), or 0 where scopes[i] = 0
    dsc_key != 0
    activated_at <= max_activation
    signal bound (the msg's sighash)

`max_activation` is `(first_day - 1) × 86400 − 1`, MsgClaimAnml's bound for
`first_day`. Each later day's bound is later, so the one bound is each day's
own: a fresh registration still first claims on the day after next, and a
switch's new identity still cannot claim a day its predecessor could have
(4.3's reason for the bound) in a run any more than alone. dsc_key != 0 is
the membership circuit's dsc_key != excluded_dsc with the 0 a claim names:
a leaf without a Document Signer claims by neither msg. The country and the
predecessor are not bounded, as for a claim.

Consecutive by design: a wallet tracks only its last claimed day, and a
claim is everything owed since. A run links its days' nullifiers to one
person, and the one note's amount says how many days it waited: a claiming
habit, never who. Nothing else links (registration, handle, votes and
balances are other scopes). A wallet that does not know a day was claimed
(restored, a second device) learns it from the node's refusal of the
simulate, so that node alone can link that earlier claim to this one.

Claim nullifiers are kept for the window and a day (pruned below
`today - ClaimWindowDays`); `claim_floor_day` (genesis 24) bounds the oldest
claimable day. nargo tests (11).

Single-day `MsgClaimAnml` is retired (`ErrClaimRetired`, 1132): a day's claim
is a run of one via `MsgClaimAnmlDays`, so no claim stands apart by its msg
from those that batch.

---

## 7. Assembly

The chamber: one live registration is one vote, cast anonymously with a
membership proof and a fee bundle (`Bundle fee`, whole uerth balance).

| Msg | scope | sighash fields | gas writes |
| --- | --- | --- | --- |
| MsgVoteProposal | proposal(id, round) | proposal_id, option, membership.root, membership.nullifier | 2 |
| MsgProposeRemoval | propose_removal(option, day) | option_id, membership.root, membership.nullifier | 4 |
| MsgVoteRemoval | removal(ballot_id) | option_id, option, membership.root, membership.nullifier | 2 |

A proposal vote excludes the proposal's subjects (the signer or country it
revokes) and requires `max_predecessor = round opened − activation margin`
(an identity that replaced another after the round opened may not vote; one
never registered before votes even if it registered after). An expedited
proposal the chamber ratifies and x/gov demotes votes again in round 1 (new
nullifier scope; `Query/BallotInputs` reports it). Chamber votes pass the
circuit breaker. Bicameral rule: every gov proposal must also carry the
chamber, `yes × 3 ≥ (yes + no) × 2` of the human votes cast (three quarters
on the expedited track; `types.Approves`, `ApprovesExpedited`; integer
arithmetic, no quorum, a ballot with no votes does not carry). Removal
ballots use the two-thirds bar; the chamber alone can remove Groundworks
options.

---

## 8. Staking (x/shieldedstaking)

The module is the sole non-self delegator to x/staking. A validator's book:
`D` (module delegation), `W` (unwithdrawn rewards), `P` (queue: ERTH waiting
for the epoch end: withdrawn rewards, a redelegation's queued part, a
delegation the validator could not take at once), `U` (pending
undelegation); backing `B = D + W + P − U`,
derth supply `S`, live rate `B / S`. Every conversion is an integer floor
favouring the book. x/staking's MsgDelegate/MsgUndelegate/
MsgCancelUnbondingDelegation are refused except for an operator's own
self-bond, and MsgBeginRedelegate always (`ErrTransparentStaking` 1110: the
ante filter, top level and in authz MsgExec, and the staking hooks, which
nothing routes around).

Params: `epoch_seconds` (1 day), `stake_root_window_seconds` (14 days),
`min_position` (1 ERTH: the smallest Groundworks vote weight, derth × epoch
rate; named for the retired positions, kept so the launch genesis reads),
`min_delegation` (0, no minimum).

### 8.1 One stake note per validator

The chain mints no stake note. Value the chain credits (a delegation's
derth, a redelegation's arrival) is a public `v_in`
the stake proof merges into the owner's existing note: one note per (owner,
validator). The credit follows the live rate, so **the wallet names the
credit and the chain checks the price**: the credited derth is a public input,
refused unless the value buys it at the live rate (`derth ≤ floor(amount × S
/ (B × factor))`, `floor(amount / factor)` while S = 0, where `factor =
book_scale / vintage_scale`, 8.9; `amount ≥ min_delegation`). What the value buys
beyond it stays in the book (every holder's rate). A quote the rate outran is
refused in the ante at no cost.

Padding: every note-moving msg must spend in lane A's first slot (the
owner's note or a padding nullifier: a first delegation looks like a top-up)
and create a note (the merged note, the change or a zero note: a full exit
looks like a partial one). No stake note's amount is ever public.

### 8.2 StakeProof and StakeFields

    StakeProof {proof 1, anchor 2, nullifiers 3 (exactly 2),
                commitment 9, ciphertext 10, credit_nullifier 11, credit_commitment 12,
                credit_ciphertext 13, clear_before 14, debt_root 15,
                groundworks_tags 16 (exactly 2), credit_groundworks_tag 17,
                vote_tag 18, vote_weight 19, credit_vote_tag 20, credit_vote_weight 21,
                pending_key 22, pending_time 23, pending_exposed 24,
                rk 25 (64 B), spend_auth_sig 26 (96 B)}
                reserved 4, 5, 6, 7, 8 ("commitments", "ciphertexts", "spc_mint",
                "owner_tag", "spc_ciphertext")

    StakeFields = anchor, nf_0, nf_1, cm, Bytes(ct), credit_nf, credit_cm, Bytes(credit_ct),
                  clear_before, debt_root, gw_0, gw_1, credit_gw,
                  vote_tag, vote_weight, credit_vote_tag, credit_vote_weight,
                  pending_key, U64(pending_time), U64(pending_exposed), rk_x, rk_y
                  (absent ciphertext: Bytes of nothing)

Every staking msg's sighash binds the StakeFields first, then its own fields.
`ValidateBasic`: proof length, canonical fields, exactly two lane-A
nullifiers and two lane-A Groundworks tags, non-zero nullifiers distinct;
pending_key, pending_time and pending_exposed all set or all zero; lane A's
vote tag exactly when its weight is positive or it has a pending exposure;
a credit vote weight only with its tag (a credit tag with weight 0 votes the
credit pending); the two vote tags distinct, a ciphertext exactly for a non-zero
commitment and exactly **201 bytes** (wallet stake ciphertext; label fields
zero when unlabelled, so the length says nothing), `debt_root` zero when
`clear_before` is 0.

**Every stake proof names the current window** (`checkStakeClear`, in
CheckPrivateAction; refused with `ErrStakeTree` 1113): `clear_before` within
`[ClearBefore(now) − ClearBeforeSlackSeconds (3,600), ClearBefore(now)]`
and `debt_root` the current debt root, whether or not it clears a label, so a
proof that clears looks like every other. `ClearBefore(now)` = block time −
window (0 only while the block time is below the window, when clear_before
must be 0).

The owner tag (field 7, public input `otag`) is unused/reserved.

### 8.3 Msgs

Every staking msg: `bundle` (fee: whole uerth balance, except MsgDelegate),
`fee` fields reserved. Stake proof lanes per msg:

| Msg (fields) | lane A | v_in / v_out | lane B | shape | sighash fields after StakeFields |
| --- | --- | --- | --- | --- | --- |
| Delegate {bundle 1, validator 2, stake 4, amount 5, derth 6, groundworks_split 7, vintage 8} | derth/<v>/<now> | v_in = derth | – | spend + create | Bytes(validator), amount, derth, Bytes(SplitsBytes(groundworks_split)) [, U64(vintage)] |
| Restake {bundle 1, validator 2, stake 4, groundworks_split 5, vintage 6} | derth/<v>/<vintage> (live) | – | – | spend + create | Bytes(validator), Bytes(SplitsBytes(groundworks_split)) [, U64(vintage)] |
| Undelegate {bundle 1, validator 2, amount 3, stake 5, pc 6, ciphertext 7, groundworks_split 8, vintage 9} | derth/<v>/<vintage> (live, or retired: a withdrawal, 8.9) | v_out = amount | – | spend + create | Bytes(validator), amount, pc, Bytes(ciphertext), Bytes(SplitsBytes(groundworks_split)) [, U64(vintage)] |
| Redelegate {bundle 1, src_validator 2, dst_validator 3, amount 4, stake 5, dst_derth 6, move_time 7, groundworks_split 8, vintage 9, credit_vintage 10} | derth/<src>/<vintage> (live) | v_out = amount | derth/<dst>/<credit>, cr_v_in = dst_derth, cr_move_time = move_time | spend + create, both lanes | Bytes(src), Bytes(dst), amount, dst_derth, move_time, Bytes(SplitsBytes(groundworks_split)) [, U64(vintage)] [, U64(credit_vintage)] |
| CheckIn {bundle 1, validator 2, from_vintage 3, amount 4, stake 5, groundworks_split 6, credit_vintage 7} | derth/<v>/<from_vintage> (live, before credit) | v_out = amount | derth/<v>/<credit>, cr_v_in = amount × (scale_to / scale_from), cr_move_time = 0 | spend + create, both lanes | Bytes(validator), U64(from_vintage), U64(amount), Bytes(SplitsBytes(groundworks_split)) [, U64(credit_vintage)] |

`<vintage>`, `<now>` and `<credit>` are YYYYMM months (8.9; `<credit>` is
`credit_vintage`, 0 meaning `<now>`: the current month, or the previous one
in a month's first `VintageGraceSeconds`, 8.9), and the base vintage's
denom is the unsuffixed `derth/<v>`. A `vintage` field of 0
names the base vintage; a non-zero `vintage` is appended to its sighash as
`U64(vintage)` (the bracketed field), so the base vintage's two encodings
never share a sighash. MsgCheckIn always names its month (never 0).

"spend" = nf_0 **and** nf_1 non-zero: each slot spends a note or pads with
its own would-be nullifier `H(TAG_SNF, nk, rho, 0)` for a fresh random rho
(amount 0), so a merge of two notes and a spend of one look the same; a zero
nf_1 beside a non-zero nf_0 is refused (a format change from "nf_1
optional"; wallets always pad slot 1); likewise both lane-A Groundworks
tags (padding: the input's own). "create" = cm non-zero. A non-empty
`groundworks_split` is required exactly when an output votes (vote_tag or
credit_vote_tag non-zero), 8.6. `MsgRestake` merges an owner's second note
at a validator (two devices, a labelled note beside an unlabelled credit);
it never splits. Respending a single note onto itself with a split is how a
note votes, changes its split or renews its lease without moving stake.

Encodings: `SplitsBytes` is 16 bytes per entry (option_id, percent, big-endian
u64). `OptionsBytes` is per option the option as big-endian u64, then the
weight's canonical decimal string (`LegacyDec.String`, 18 places) prefixed by
its length as big-endian u32. At most `MaxOptionsPerVote` (4) options.

Responses: `MsgCheckInResponse {vintage 1, position 2}`, `MsgDelegateResponse {derth 1, position 2}`,
`MsgRedelegateResponse {value 1, derth 2, position 3, completion_time 4}`
(`position` the merged note's tree position),
`MsgUndelegateResponse {value 2, payout_id 4}` (1, 3 reserved; a
withdrawal's value is its share of the held value, 8.9, and payout_id
means nothing when it is 0).

**Gas** (`PrivateActionGas`, on top of the bundle's): base + 300,000
(`gasGroundworks`, every stake msg, voting or not, so gas does not tell a
voting note from another) + proof_verification_gas + writes × note_gas, writes = 2 per nullifier slot (an indexed-tree insert
rewrites two paths) + 1 per output slot: lane A 2 nullifiers and 1 output,
lane B (Redelegate, CheckIn) 1 and 1, Undelegate +1 for its queued payout. Bases:
Delegate 600,000 (it bonds in its handler); Restake and CheckIn 100,000; Undelegate 400,000; StakeVote 250,000
(no Groundworks part; its writes:
1 + 2 vote nullifiers, padding included: the same for every vote); Redelegate 700,000 + 2,500 per entry of the pair's
x/staking record, + 2,500 per entry + 128 × 20,000 while the pair is at the
entry cap (wallets simulate).

Errors: 1101 invalid msg, 1102 validator cannot take delegations (unknown,
jailed, tombstoned, slashed to nothing, or a book settling: no derth but
backing), 1103 amount (below min_delegation, above a note, a credit the value
does not buy, more derth than exists, a vote above the snapshot supply), 1104
unbonding record is not open, 1106 no voting, 1108 Groundworks vote (below
`min_position`, a tag already voting that the proof does not cancel), 1109
retired, 1113 stake
tree (anchor, clear_before, debt_root), 1114 stake nullifier spent, 1115 stake
proof, 1119 vote nullifier used, 1120 redelegation (same validator, move_time
out of range, genesis redelegation records), 1121 retired vintage (any msg
but a withdrawal on a retired asset; a withdrawal with a split or before its
retirement is booked), 1122 vintage (not a YYYYMM month, not begun, a
delegation not of the current month, a check-in from the current month, a
stake vote after its snapshot's month).

### 8.4 Delegation and undelegation

**Delegate**: the bundle releases `amount` uerth into the module, which
delegates it to the validator in the same block (`bondNow`, x/staking's
Delegate from the module account, as a redelegation's arrival is); `derth`
credited at the live rate as 8.1. The delegation earns from that block and
is exposed to slashes from it. The rewards the delegation change withdraws
(x/distribution pays them out on every change) join the book's queue, so
the backing grows by exactly `amount` and the rate does not move (up to the
delegation's share truncation). A validator that cannot take a delegation
now (gone, or slashed to nothing) gets it queued for the epoch end instead.
Event `shieldedstaking_delegate` carries `delegated` (true when bonded at
once). Priced at the live rate and earning from its own block, a delegation
shares in no reward it did not earn.

**Undelegate** names its payout destination; the chain pays it:

- The proof spends a live vintage's derth/<v> asset, `v_out = amount`
  (at most the vintage's supply), change or a zero note back.
  `pc` is a pool pc (normally the wallet's own) and `ciphertext` its 636-byte
  v2 blind ciphertext, both bound by the sighash and checked like any mint.
  An undelegation worth more than 2^63−1 is refused.
- The chain books the derth's live value `u = floor(amount × factor × B / S)`
  into the epoch's UnbondRecord (requested, target, outstanding += u;
  pending_undelegation; `S_v −= amount × factor` and the vintage's supply
  `−= amount`, where `factor = book_scale / scale_m`, 8.9)
  and queues an `UnbondPayout {id, validator, epoch, value = u, pc,
  ciphertext, payout_attempts, retry_at}`.
- The epoch end undelegates each record's target from x/staking; maturity
  reads the SDK entry's balance into record.payout.
- **Payout**, in the EndBlocker after the record matures (never in the
  maturity block: x/staking pays the entry after this module's EndBlocker):
  `u × payout / requested` uerth minted to pc with the ciphertext
  (`MintNoteSplit`); the record settles (outstanding −= u, paid += pay); on its
  last payout the floor's dust goes to the community pool and the record is
  removed. Event `shieldedstaking_unbond_payout {payout_id, validator, epoch,
  value, amount, notes, positions}` after the mint events.
- Bounded, never dropped: at most `UnbondPayoutSweepLimit` (50) payouts tried
  and `UnbondPayoutNoteBudget` (256) notes a block (a payout passing the
  budget waits, unless it is the block's first). Due retries first, then
  untried payouts of matured records, oldest first. A failed payout:
  `payout_attempts` + 1, `retry_at = now + 3600 << min(attempts − 1, 8)`
  (capped at 256 h), moved to the retry queue; event
  `shieldedstaking_unbond_payout_failed {payout_id, validator, epoch,
  attempts, retry_at, error}`.
- Slashing: a slash while the record is PENDING cuts its target
  (BeforeValidatorSlashed); a slash of the SDK entry cuts its balance; every
  payout falls pro rata.
- State: `UnbondPayouts`, `PayoutsByRecord` (untried), `PayoutRetries`,
  `MaturedRecords`, `UnbondPayoutSeq`. `Query/UnbondPayout {id}`
  (`/earth/shieldedstaking/v1/unbond_payouts/{id}`): the payout and its
  record; not found once paid.

The payout's pc and ciphertext link the undelegate tx to its payout notes
(as its public amount would anyway); the notes' later spends are unlinkable.

### 8.5 Stake votes

    MsgStakeVote {bundle 1 (fee), proposal_id 2, validator 3, options 4, weight 5,
                  proof 8, vote_nullifiers 10 (exactly 2), debt_root 11, vintage 12,
                  rk 13, spend_auth_sig 14}
                  reserved 6 ("fee"), 7 ("stake"), 9 ("vote_nullifier"); response field 1 reserved
    public inputs: snapshot.root, snapshot.nf_root, debt_root, AssetID(the vintage's stake denom),
                   weight, proposal_id, vote_nullifiers[0..1], rk_x, rk_y, sighash
    sighash fields: proposal_id, Bytes(validator), Bytes(OptionsBytes(options)), weight,
                    vote_nullifiers[0..1], debt_root, rk_x, rk_y [, U64(vintage) when non-zero]

- ValidateBasic: exactly 2 vote nullifiers, canonical, non-zero, distinct
  (`CheckVoteNullifiers`; an unused slot carries its padding nullifier);
  weight > 0 with at most three significant decimal
  digits (`RoundVoteWeight`: 399,999,999 -> 399,000,000; `VoteWeightSigFigs`
  = 3), so weights fall in shared buckets; options valid.
- The chain refuses: no open snapshot, a snapshot without nf_root (1106), a
  debt_root that is not current, scaled weight `weight × (snap_scale /
  vintage_scale)` above the validator's snapshot supply (1103), any vote
  nullifier already used on the proposal
  (`UsedVoteNullifiers`; `ErrVoteNullifierUsed` 1119, final, no re-vote), a
  vintage retired by now (1121) or after the snapshot's month
  (`ProposalSnapshot.vintage` field 10, 1122). The snapshot's per-validator supply is derth_supply,
  which counts the live vintages only. A vote cast before its vintage
  retired keeps counting until the proposal ends (as a vote outlives the
  stake that cast it, audit F6).
- It records ONE StakeVote under `0x00 || vote_nullifiers[0]` with both
  `vote_nullifiers` (field 7) and `derth = weight × (snap_scale /
  vintage_scale)`, and marks both used on the proposal (padding included). Nothing is spent or minted.
  Event `shieldedstaking_stake_vote` carries `vote_nullifiers`
  (comma-separated hex, slot order).
- Tally: weight at the snapshot rate; private votes are fractions of the
  validator's snapshot supply applied to the module's CURRENT shares at the
  validator and deducted from the validator's inherited vote. Total power
  never exceeds bonded stake.

What it allows: one note votes on every open proposal, each with its own
vnf, unlinkable to each other and to its spend without nk (except by the
public weight and validator). A note spent before the snapshot cannot vote;
a note minted after is not under the root; a note spent after the snapshot
still votes, and its outputs cannot. A labelled note votes `amount − exposed
+ retained` under the current debt tree. A top-up after the snapshot keeps
the old value's vote with the old note (wallets keep spent notes' openings
while a proposal snapshotted before their spend is open). One weight per
owner and validator; a wallet staked with several validators sends one vote
each. The number of notes voted (1 or 2) is hidden (padding, 4.2).

### 8.6 Groundworks votes (stake notes)

A stake note votes in Groundworks in place, keyed by its Groundworks tag
`gw = H(TAG_GW, nk, rho)` (4.1); the chain never learns its owner.

- **Cancel.** Every stake proof publishes its inputs' tags (lane A's two,
  padding its own; lane B's one), and the vote stored under each is deleted
  (`applyGroundworks`, after the proof's spends). A voting note that is
  spent stops counting in the same block. A tag no vote is stored under (a
  note that did not vote, a padding input) cancels nothing.
- **Cast.** A stake msg (Delegate, Restake, Undelegate, Redelegate) may carry
  `groundworks_split`; then its output(s) vote: `vote_tag`/`vote_weight` for
  lane A at its validator, `credit_vote_tag`/`credit_vote_weight` for lane B
  at the destination (Redelegate's one split covers both). The weight is the
  output's unexposed derth, proven by the circuit. Stored as
  `GroundworksVote {id 1, validator 2, derth 3, splits 4, created_height 7,
  weight 8 (not stored: derth × epoch rate, filled by queries), split_epoch
  10, 11 reserved, tag 12, pending 13, pending_key
  14, pending_move_time 15, matures_at 16, vintage 17}` (5, 6, 9 reserved:
  the positions' pubkey, nonce, owner_tag). A vote is in its output's
  vintage: lane A's the msg's, the credit lane's the current month (a
  redelegation's or a check-in's credit). Without a split both outputs must
  not vote.
- **Pending (moved stake votes at once).** A voting output's exposure (derth
  a move brought in, still labelled) votes too, without a re-vote: lane A's
  from the proof (`pending_key/time/exposed`), the credit lane's the credit
  itself (key = the credit nullifier, the msg's `move_time`, `dst_derth`;
  a credit into a validator where the owner has no note votes with weight 0,
  all of it pending). It is stored as `pending` with its move key and time
  and `matures_at` = move_time + label window + 1 (the first second the
  label could clear, `move_time < ClearBefore`), queued under prefix 60
  (`GwMatures`), and not counted. If the window has already closed when the
  vote is cast, it counts at once. In BeginBlock, after the slash watch
  settles (so a debt row written this block is seen), `matureVotes` takes
  the due ones (at most 200 a block, each in its own guarded cache): a
  window grown since (unbonding_time raised) is waited out (re-queued);
  otherwise `min(pending, the move's debt row retained)` (all of it when the
  move was never slashed) is added to the vote's derth, the validator's
  totals and voter re-filed, and event action `matured` emitted. A failure
  is retried a day later (`shieldedstaking_epoch_failure` stage
  `mature_groundworks`), never halting.
- **Checked in the ante** (`checkGroundworks`): the split is valid for the
  Groundworks stream; each vote fits a note, weighs something at its
  validator, and weighs at least `min_position` ((weight + pending) × epoch
  rate); its
  tag is not already voting unless this proof cancels that vote (a reused
  rho gives two notes one tag: the second vote is refused, and a spend only
  ever cancels the spender's own vote).
- **Carry forward.** Every unit of derth is in one unspent note, so the live
  weight never exceeds the unspent voted derth (invariant 2: a validator's
  votes' derth plus pending, the pending at its post-slash worth, is at most
  its supply). Wallets pass
  the owner's split on every stake msg, so each delegate, undelegate, move
  or merge ends the old note's vote and starts the new note's in one tx.
  Voting, changing the split or renewing alone: a `MsgRestake` of the note
  onto itself with the split. "Stop voting": a restake with no split.
- **No lease.** A stake note's vote ends with its vintage (8.9):
  at the vintage's retirement its totals are dropped and the voter
  re-filed (EndBlock of the block after the boundary), and its record is
  deleted by the note's withdrawal (its tag cancels it) or by the dead-vote
  sweep (BeginBlock, `DeadVoteSweepLimit` 200 a block, event action
  `retired`; an orphaned index entry is dropped and a vote that cannot be
  removed is parked with an event, so the sweep never stalls). A
  check-in re-casts it in the current vintage. Operators' splits keep a lease.
- A vote keeps its Groundworks weight whatever its validator's status
  (jailed, unbonding, unbonded) until its vintage retires: it is the holder's
  private stake, not the validator's power. Only an operator's self-bond is
  gated to Bonded validators (section 9). Decided, not an oversight. Votes
  are uncapped.
- Votes do not vote on x/gov proposals: stake votes on proposals are
  `MsgStakeVote` only (8.5).

Weighed per validator: x/shieldedstaking keeps `T[v][m][o]` = Σ over the
live votes of v's vintage m of derth × percent (`GwTotals`, prefix 61, exact
integers); each cast and cancel adds or removes exactly the vote's own
terms. All of v's votes are ONE weighted voter in x/allocation, key
`"gwpos/" || val_bytes` (26 or 38 bytes, never an account's 20/32 or a
nullifier's 32), with weight per option `trunc(epoch_rate_v × Σ over v's
live vintages m of T[v][m][o] × (book_scale / scale_m) / 100)` (`Voter.option_weights`,
`allocation.SetWeightedVoter`; `min_position` and `voteWeight` likewise scale raw
derth by `book_scale / scale_m`), beside the operator's self-bond. The epoch
end, a later book in the sweep, a slash and both books of a redelegation
(and the source and every destination of a slashed redelegation) re-file one
voter per validator at the end of the block. A Groundworks stream reset is
honoured lazily: stale `split_epoch`/`GwEpoch` count as zero; the owner
votes again. A split naming an option pruned since is left out when
re-filed and dropped from the export (a vote left with no option is not
exported).

Queries: `Query/GroundworksVotes` (`/earth/shieldedstaking/v1/groundworks_votes`,
paginated; a wallet finds its own by its notes' tags) and
`Query/GroundworksVote {id}` (`/earth/shieldedstaking/v1/groundworks_votes/{id}`).
Event `shieldedstaking_groundworks_vote {action (cast, cancelled, matured,
retired), vote_id, tag, validator, derth, weight,
options, vintage, pending, matures_at}` (`GroundworksVote` field 11 is reserved).

**Privacy (accepted).** Per vote, the validator, the weight (about the
voting note's derth) and the split are public; the owner is not. A vote
with a pending part also names its move (the move key, already public in
the move tx). A voter's
stake txs at a validator are linked into one pseudonymous history with
amounts: each tx publishes the tag of the note the previous one voted with
and starts the next vote. A non-voter's tags are random-looking values that
link nothing (a note's tag appears once, when it is spent). Genesis uses the
field names `positions` (5) and `next_position_id` (6) to store the active
Groundworks votes and the next vote id.

### 8.7 Redelegation and the slash debt

**Moving the value** (`redelegate.go`, run in the ante, atomic with the spend):

1. The module's rewards at src and dst are withdrawn into their queues (W ->
   P: neither backing changes).
2. `u = floor(amount × factor_src × B_src / S_src)` (where `factor_src = book_scale_src / scale_{src,vintage}`, 8.9).
3. Pro rata to src's book: `queued = floor(u × P_A / (D_A − U_A + P_A))` out
   of the queue as a book entry, `bonded = u − queued` (never above D_A −
   U_A). Queue first only where no slash can reach src's stake: src is
   Unbonded, or `D_A − U_A ≤ 0`. A bonded part of at most `bondedDust` (1,000
   uerth) stays with src's book (the mover's loss).
4. The bonded part moves with x/staking's primitives (`moveBonded`: Unbond at
   src, Delegate at dst, token source = src's status) and the module records
   the redelegation entry itself: one entry per (src, dst, block height),
   moves in one block share it. No transitive rule and no max_entries apply.
   At `MaxEntryHeightsPerPair` (1,024) entries of positive height, a move
   first merges the two oldest adjacent entries whose moves (at most
   `MaxMergeMoves` = 128) can be re-filed, trying at most `MergeTries` = 8
   pairs: the merged entry takes the later height and the later
   completion (audit C-2), the merged-away entry's unbonding id is deleted,
   its moves' entry height and completion follow; then the move adds its own
   entry. The older entry's moves so stay slashable past their own label
   window: a debt row written then reaches a label not cleared yet (a cleared
   one carries none of it: the cut falls on dst's holders), and a
   Groundworks vote's pending exposure waits for the move's completion
   before it counts. A
   move is never in an entry older than itself; joining the latest entry is a
   last resort when no pair qualifies. Src unbonded: no entry; src unbonding:
   the validator's unbonding time and height. Entries at height ≤ 0 are not
   counted and never merge.
5. dst credits `dst_derth` (`creditDst`: ≤ what arrived buys at dst's rate,
   B and S before the move); supply checkpoints for open
   snapshots are written first.
6. The proof's lanes spend the src notes and the dst note (or padding), and
   create the change and the merged, **labelled** dst note.

`move_time` must be within `[block time − MoveTimeSlackSeconds (600), block
time]`. Refusals: same validator (1120), dst not delegatable (1102), more
derth than exists, value `u` below `min_delegation` or above a note, a
credit the value does not buy (1103), move_time out of range (1120).

A move with an entry is recorded (`Move {key, src, dst, height, move_time,
credited, shares, entry_height, completion, retained, vintage 11}`, key = the
credit nullifier, vintage = dst's current vintage, where the credit landed;
0 = the base) until the entry matures; indexed by entry and by
completion.

Event `shieldedstaking_redelegate {src_validator, dst_validator, derth,
value, credited, queued, bonded, completion_time (unix ns; "" when no
entry), move_key, move_time}`, then the stake nullifier and stake note
events.

**Labels.** A note holds at most one label; the exposure never leaves its
note while the label is open: lane A spends at most one labelled note and
keeps the exposure in the output; lane B merges only into an unlabelled note
(a redelegation into a validator where the owner's note is labelled makes a
second note). Undelegating or redelegating exposed derth waits for
the label to clear; the unexposed part moves freely. Chained moves (X -> A
-> B within the window) therefore label each move separately.

**Window.** A label may clear once `move_time + window < clear_before ≤ block
time`, window = the longest x/staking unbonding_time ever seen
(`MaxUnbonding`; a governance cut does not shorten old windows) + 600 s. By
then the entry has matured and x/staking no longer slashes it.

**Attribution.** As a slash begins (x/staking's BeforeValidatorModified on
src, outside txs) the module opens a watch (its shares at each destination of
its src redelegations), then counts x/staking's Unbond of its delegation at
each dst (BeforeDelegationSharesModified: one per slashed entry). It settles
at the next slash or at its BeginBlocker (ordered right after x/slashing and
x/evidence, before any tx). Per dst, the slashed entries are found by
replaying x/staking's SlashRedelegation on the pair's entries for each
fraction x/staking is ever called with (x/slashing's slash_fraction_downtime
and slash_fraction_double_sign, read in the same block) and each infraction
height an entry boundary allows: an entry is slashed iff at or above the
height, unmatured, `trunc(f × initial_balance)` and `f × shares_dst` both
non-zero, and the delegation still there; it takes min(f × shares_dst, the
delegation's shares). The replay that makes exactly the counted unbonds and
burns exactly the fall of the module's shares at dst is the slash. Then

    value = TokensFromShares(burnt) at dst
    debt  = floor(value × S / (B + value))          (B, S after the burn)

comes off dst's derth_supply (`ValidatorState.slash_debt` += debt), each
move's part off its vintage's supply: dst's rate is unchanged for every
honest holder. Each move of a slashed entry owes
debt pro rata to its share of what the slash took from its entry: retained −=
its part, and its debt row is written. A **late** move, one whose
move_time is below the highest clear_before a proof has named
(`MaxClearBefore`, prefix 68, genesis `max_clear_before`) or the current
ClearBefore, may have cleared its label already (only a merged entry,
`mergeOldEntries`, keeps a move slashable past its window): it owes
nothing, no row is written and no supply comes off for it, so its share of
the burn stays with dst's rate, borne once by dst's live holders (audit 1,
L2; see 8.9). With no matching replay, an event is
emitted and dst's book absorbs it. Events `shieldedstaking_slash_debt
{src_validator, dst_validator, value, debt, entries, late_moves}`,
`shieldedstaking_move_slashed {move_key, src_validator, dst_validator, debt,
retained}`, `shieldedstaking_debt_row {move_key, retained, index, root}`.

While a slash of src runs, the module's unbonding delegation at each
destination is set aside (`ShelteredUnbondings`) and restored at its
BeginBlocker and EndBlocker, so dst's undelegations already under way are
untouched; rewards at the destination are withdrawn into the queue first.

**Solvency.** derth_supply counts unlabelled derth at face value and
labelled exposures at what they are still worth. Exposed notes stay at dst
until they clear, so every unit of debt is owed by a note in dst's book; a
note pays when it clears (`amount − exposed + retained`) and can clear only
after its entry matured. Invariant 4 holds throughout.

**Zero-height export.** x/staking's prep moves every entry to height 0;
`ResetHeightsForZeroHeight` drops the open moves and keeps the debt rows: a
label clears against the debt tree alone (its row's retained, or whole when
never slashed).

Queries: `Query/DebtTree {start, limit}` -> rows (insertion order), size,
root, window_seconds, clear_before (`/earth/shieldedstaking/v1/debt_tree`);
`Query/Move {key}` -> the move while open, slashed, retained
(`/earth/shieldedstaking/v1/moves/{key}`).

### 8.8 Validator income (reward escrow)

Each validator has a reward escrow, `RewardEscrowAddress(val) =
address.Module("shieldedstaking", "reward_escrow", val)` (32 bytes, no key,
not blocked), and the chain sets the operator's x/distribution withdraw
address to it (AfterValidatorCreated, before MsgCreateValidator's
self-delegation; InitGenesis for every validator; distribution's store
setter). Everything distribution pays the operator (withdrawals, self-bond
rewards paid on self-bond changes, commission, the force-withdraw at
removal) lands in the escrow. The bank send restriction seals it: coins in
only from x/distribution, out only to its operator (`RewardEscrows` maps
escrow -> validator).

At each epoch end every active (bonded, unjailed) validator's self-bond
rewards and commission are withdrawn to the escrow, and its uerth balance
moves to the operator and is self-delegated in the same guarded cache
context: never liquid. Jailed or unbonded validators skip. When x/staking
removes a validator, the escrow is released (every denom) to the operator
(`RetiringEscrows`, at most `EscrowRetireLimit` 50 a block; a failed release
retried after `EscrowRetryDelay` 24 h via `PendingReleases`), forgotten, and
the withdraw address reset. Refused everywhere (ante, authz MsgExec,
`app/operator_router.go` for gov, group, ICA host and contracts): operator
MsgWithdrawDelegatorReward, every MsgWithdrawValidatorCommission, and
MsgSetWithdrawAddress (1116/1117). Compounding resets an operator withdraw
address found pointing elsewhere. A vesting account cannot operate a
validator (1118). The only way to take income out is to unbond the self-bond.

### 8.9 Stake vintages

Abandoned private stake stops earning and voting after about a year without
a check-in, while amounts stay private except at the check-in.

**Vintage.** A stake note's asset names its validator and its vintage: the
UTC month (YYYYMM) its stake was last checked in. Denom
`derth/<valoper>/<YYYYMM>` (`types.VintageDenom`), except the **base
vintage** (`Query/Vintages.base_vintage`: the genesis month), whose denom
is the unsuffixed `derth/<valoper>`:
exactly one denom per (validator, vintage). `ParseDerthDenom` reads both
forms (the unsuffixed one as month 0 = the base). A msg names its lane A
vintage in its `vintage` field (0: the base vintage); the chain supplies
the asset ids from it (no circuit or verifying key changed: the asset was
always a public input).

**Live.** A vintage is live in its own month and the 12 after it, and
retires at 00:00 UTC on the 1st of its month + 13
(`VintageRetiresAt`): stake earns 12 to 13 months after its last check-in.
Which msg may use which vintage:

| msg | lane A vintage | credit lane |
| --- | --- | --- |
| Delegate | the credit month (1122 otherwise) | – |
| Restake, Redelegate (src) | live (1121 retired, 1122 not begun) | Redelegate: dst's credit month (`credit_vintage`) |
| Undelegate | live; or retired: a withdrawal (below) | – |
| CheckIn | live and before the credit month | the credit month (`credit_vintage`) |
| StakeVote | live and not after the snapshot's month | – |

The **credit month** is the current month, or (`VintageGraceSeconds` =
`ClearBeforeSlackSeconds`, 3600 s) the previous one during the first hour
of a month: a delegation, redelegation credit or check-in proven against a
block before 00:00 UTC on the 1st and included after it still lands, in
the previous month's vintage (live for 12 more months). The hour is how
long any stake proof stays valid anyway (its clear_before must be within
3600 s of the current), so the grace accepts every proof that is otherwise
still valid and nothing older. A Delegate names it in `vintage`;
Redelegate and CheckIn in `credit_vintage` (0: the current month; a
non-zero one is appended to the sighash, and a Redelegate's requires a
non-zero `vintage`, so no two encodings share a sighash). The ante and the
handler apply one rule (`VintageCtx.CheckCredit`) at their own block time.
CheckTx checks against the last committed block's time, so a tx naming the
previous month admitted in the grace's last seconds can still be refused in
the first block past 3600 s (as any time-bound check can be; such a proof's
clear_before is at the end of its slack too). Liveness only.

Lanes must match their assets as the circuit already enforces (one asset
per lane), so a restake, a merge or a Groundworks re-vote happens within
one vintage.

**Supply and per-vintage scaling (`scale`, v1.6.0).** `VintageSupplies[(v, m)]`
= S_{v,m} (prefix 62) stores raw derth of vintage `m`, and `VintageScales[(v, m)]`
(prefix 69) stores `m`'s immutable power-of-10 scale `scale_m ≤ book_scale`
(locked on first use via `lockVintageScale`; 0 means 1, capped at `maxBookScale`
= 10^18). Each validator book keeps a monotonically non-decreasing power-of-10
`scale` (`ValidatorState.scale`, field 10; `scale_at_block_start`, field 11),
with `DerthSupply`, `EpochRate`, and `SlashDebt` denominated at `book_scale`.
One raw derth unit of vintage `m` represents `factor = book_scale / scale_m`
canonical book units, so `derth_supply_v = Σ over v's stored vintages of
S_{v,m} × (book_scale / scale_m)` (live, or retiring until the epoch end books
them; never also retired: invariant 11). Whenever a new UTC month opens (or at
epoch end while the current month has no stake and no locked scale) and
`B_v / S_v ≥ 10`, `maybeBumpScale` multiplies `book_scale`, `DerthSupply`, and
`SlashDebt` by the largest power of 10 keeping the new month's rate in
`[1.0, 10.0)` (dividing `EpochRate` by that same multiplier, checkpointing the
pre-bump supply/scale first, and emitting `shieldedstaking_scale_bump
{validator, vintage, scale, multiplier}`). Existing vintages keep their
original scale untouched. Every creation and destruction of derth has a public
amount and is booked to its vintage (and multiplied by `factor` in
`derth_supply_v`): a delegation (+derth, the credit month), an undelegation
(−amount, its vintage), a redelegation (−amount at src's vintage, +dst_derth at
dst's credit month), a check-in (−amount from_vintage, +creditAmt = amount ×
(scale_to / scale_from) in the credit month), a slash debt (−each in-window
move's part at the vintage its credit landed in, `Move.vintage`; a late move's
part is not booked, 8.7), a retirement (−S_{v,m} × factor). One pot per
validator: the canonical rate stays `B_v / S_v` over every live vintage (and
vintage `m`'s per-raw-derth rate is `factor × B_v / S_v`).

**Retirement.** From 00:00 UTC on the 1st of m + 13, vintage m takes no
msg but a withdrawal (by block time). Two steps follow.

*At the boundary* (`retireVintages`, BeginBlock, after the slash watch and
`matureVotes`): in the first block of a new UTC month (or the first after a
halt) a pass walks every book, `VintageRetireLimit` (200) a block from a
persistent cursor (`VintageSweep {month, cursor, active, retry_at,
failed}`, prefix 65), dropping the Groundworks totals `T[v][m]` of every
retired vintage and re-filing the voter once per validator at the end of
the block (`GwResync`, prefix 67, after x/allocation's BeginBlock settled
the stream): a retired vintage stops voting at its boundary. A pass during
which any of its blocks failed a book (`shieldedstaking_epoch_failure`
stage `vintage_totals`) runs again a day later: `failed` carries a failure
across the pass's blocks (audit 1, L1).

*At the epoch end* (`retireDue`, in the epoch sweep right before
`processValidator`, which undelegates the book's records of the epoch that
ended): each book's retired vintages, oldest first (all a halt skipped),
leave its supply. Per (v, m) with S_{v,m} > 0:

    V = floor(S_{v,m} × factor × B_v / S_v)  (factor = book_scale / scale_m; B, S live, at the epoch end; floored toward the pool)
    S_v −= S_{v,m} × factor; S_{v,m} removed (the supply is checkpointed first: snapshots keep theirs)
    record (v, epoch that ended): requested, target, outstanding += V; pending_undelegation += V
    UnbondPayout {id, v, epoch, value V, no pc, no ciphertext}   (held: in no queue, never paid by itself)
    RetiredVintage {validator, vintage, supply, value V, payout_id, epoch,
                    remaining_supply = supply, remaining_value = V, retired_at}   (prefix 63)

and `processValidator` undelegates the record in the same step, so the
record is UNBONDING at once. The booking and the undelegation are one
guarded unit: if the undelegation fails, the booking rolls back with it
(the book's other records then go out in `processValidator` alone), so
booked value is never left bonded, earning for the live holders (audit 2,
L1). Until that epoch end the retiring supply stays
in S_v and earns at the rate for its own holders: V includes the rewards
from the boundary to the epoch end, and no one can time a delegation to
take them (audit 1, L3: valued at the boundary and undelegated up to an
epoch later, its tail went to whoever held live derth at the epoch end, a
fresh delegator to a wholly retired book included). A slash before the
epoch end lowers the rate and so V; a slash of the SDK entry cuts its
balance; maturity reads the entry. Once booked, retired value earns
nothing. Event `shieldedstaking_vintage_retired {validator, vintage,
supply, value, epoch, payout_id}`. A booking that fails, or whose undelegation fails
(`shieldedstaking_epoch_failure` stage `retire_vintage`; stage `validator`
when `processValidator` then fails alone too, the whole book deferred), or
one x/staking
would defer (`max_entries`), or one whose record of that epoch is no
longer pending, is left in the book, earning, for the next epoch end (a
day). Between the boundary and the booking the vintage is **retiring**:
`Query/Vintages.retiring`, `Query/VintageBooks` state `retiring`, with an
`expected_completion` estimate (the epoch end plus unbonding_time).

**Withdrawal of a retired note** (`MsgUndelegate` on the retired asset):
`v_out = d` public, the note spent in lane A, the output a zero note that
does not vote (no `groundworks_split`, `vote_tag` zero; 1121 otherwise; the
chain cannot see that the output is zero: a change note would stay in the
retired vintage and withdraw later at the same pro rata price, nothing
lost). It pays

    w = floor(d × remaining_value / remaining_supply)    (the whole remaining_value when d == remaining_supply)

split off the held payout as a new `UnbondPayout {w, pc, ciphertext}` of
the same record: paid at the record's maturity like every payout
(`w × payout / requested`, so slashes reach it), or by the next block's
sweep when the record has matured already. remaining_supply −= d,
remaining_value −= w; the held payout's value is always remaining_value and
is deleted with the last withdrawal (as is the RetiredVintage). Refused
(1121) before the retirement is booked (until the next epoch end) and once
nothing remains; d above remaining_supply: 1103; a share w above one
note's worth: 1103 (withdraw in parts). Event
`shieldedstaking_retired_withdrawal {validator, vintage, derth, value,
epoch, payout_id, remaining_supply, remaining_value}`. The input's tag
cancels its (dead) Groundworks vote. A labelled retired note withdraws by
clearing its label (`amount − exposed + retained`): its window has closed
(below).

**Label window bound.** x/staking's `unbonding_time` is at most
`MaxUnbondingSeconds` = 364 days: refused on x/staking's `MsgUpdateParams`
by the router every gov proposal executes through (`app/operator_router.go`),
at genesis (and `max_unbonding_seconds`), and reported by the epoch end.
A credit lands in its vintage at the block time and retires at least 12
calendar months (≥ 365 days) later, so its label window (unbonding_time +
600 s) has closed by then: every retired note can clear, and no slash debt
reaches a retired vintage through an open label.

**Late slash debt** (audit 1, L2). x/staking's merged entries
(`mergeOldEntries`, 8.7: the merged entry takes the later completion) keep
a move slashable past its own label window, and merges chain: each merge
of the oldest pair pulls its moves' completion forward by up to an
unbonding_time, for as long as the merged entry holds at most
`MaxMergeMoves` (128) moves and someone keeps the pair at the 1024-entry
cap. So no fixed label window covers it: the bound is about 128 ×
unbonding_time, beyond any vintage's life. Widening clear_before to it
would leave labelled notes unable to clear before retirement, and capping
merges so no move outlives its window would push moves into the
join-the-latest-entry fallback (whose missed slashes fall on the source's
holders, which audit C-2 removed). The chain instead never charges a debt
it cannot place: at a slash, a move whose move_time is below the highest
clear_before any proof has named (`MaxClearBefore`, prefix 68, recorded by
every stake msg and exported as genesis `max_clear_before`; or the current
ClearBefore if higher) may already have cleared at its full exposure, so
it is **late**: no debt row, no supply off its vintage. Its share of the
burn stays with dst's rate (B fell, S did not), borne once by dst's live
holders; the note that cleared, or clears later, holds exactly what dst's
supply counts for it. Before this, the debt came off the credit's vintage
while the note kept its derth: that vintage's last holders could not leave
(at 21 days' unbonding, a live vintage), or, past ~182.5 days' unbonding
(2 × unbonding_time + 600 s > 365 days), the retired vintage's
remaining_supply exceeded its notes and that share of its held payout was
stranded while the rate bore the burn too. An in-window move's labelled
note is in its credit vintage (a check-in's credit lane is unlabelled), and
the vintage is live, so it always holds the debt (less is an invariant
failure: the whole slash then stays with the rate). The cost is the
griefing bound it always was: at most slash_fraction × the move's credit,
on dst's live holders, and only with 1024 entries in one pair and a slash
of the source; no one profits.

**Check-in** (`MsgCheckIn`, 8.3): lane A spends notes of `from_vintage`
(live, before the credit month), `v_in` 0, `v_out = amount` (a kept
label's exposure and any change stay in from_vintage); lane B credits
`creditAmt = amount × (scale_to / scale_from)` to the credit month's note,
unlabelled (`cr_move_time` 0; its input an unlabelled note of that vintage or
padding). The chain checks the validator, the credit month (`credit_vintage`),
that from_vintage is live and older than it, and amount ≤ S_{v,from}; it
deducts `amount` from S_{v,from} and adds `creditAmt` to S_{v,credit} (canonical
`DerthSupply` is unchanged): no x/staking action, no value moves, the rate does
not change. Inputs' tags cancel their votes; the outputs may vote with the split
(lane A's in from_vintage, lane B's in the current one). Gas: a restake's base
over two lanes. Event `shieldedstaking_check_in {validator, from_vintage,
to_vintage, derth}` (where `derth` is `creditAmt`).

**Groundworks** (8.6): votes are per note as before, with their vintage;
totals are kept per vintage (`T[v][m][o]`) and the voter is Σ over the live
vintages; at retirement `T[v][m]` is dropped. Votes have no lease. Dead
votes (of retired vintages) are deleted by the note's withdrawal or the
dead-vote sweep (`GwVotesByVintage` (vintage, validator, id), prefix 66; orphaned entries
dropped, a vote that cannot be removed parked with an event: audit 1, L4).
Pending exposure maturity, the minimum vote and ResetAllocations' epoch
behave as before.

**Gov** (8.5): a stake vote names its vintage, refused when retired or
after the snapshot's month; the snapshot supply is derth_supply at the
snapshot's checkpointed scale (`SupplyCheckpoint.scale`, field 4), and a
`MsgStakeVote`'s raw `weight` is multiplied by `snap_scale / vintage_scale` so
weights across differently scaled vintages compare in one unit (live vintages,
and a retiring one until the epoch end books it: its value is still bonded in
the module's delegation then); a vote already cast keeps counting when its
vintage retires mid-vote.

**Queries.** Wallets never name a validator:

- `Query/VintageInfo {}` (`/earth/shieldedstaking/v1/vintage_info`):
  `current_vintage`, `base_vintage`, `next_retirement` (unix s).
- `Query/VintageBooks {pagination}` (`/earth/shieldedstaking/v1/vintage_books`):
  the clock as above, and one page (by (validator, vintage) key, at most
  100, `next_key` only) of every validator's vintages: `VintageBookEntry
  {validator, vintage, denom, state (live | retiring | retired), supply
  (live, retiring), retires_at, retired (RetiredVintage), record (while
  value is held), expected_completion, scale}`. A wallet reads it whole and picks
  its own.
- `Query/Vintages {validator, pagination}`
  (`/earth/shieldedstaking/v1/vintages/{validator}`, for explorers):
  the clock, `live` (vintage, denom, supply, retires_at, scale), `retiring` (the
  same, with `expected_completion`), `retired` (paged by month, at most 100:
  each RetiredVintage with its denom, `expected_completion` and, while value
  is held, its unbond record: status, completion_time, payout).

`expected_completion` (unix s) is when a held value's unbonding completes:
the record's completion while UNBONDING (exact; the normal case, since the
epoch end undelegates what it books), an estimate while the record is
PENDING or the vintage retiring (the current epoch's end plus
unbonding_time: unknown until an epoch end undelegates it, later if
x/staking's max_entries defers it), 0 once MATURED (withdrawals are paid in
the next block) or nothing is held. `Query/UnbondPayout {id}` serves a
withdrawal's payout. No lookup by tag or owner.

**Privacy.** Every stake action now publishes its notes' vintage (the
month of their last check-in): a note's age bucket, and which vintage
supply each public amount moves. A check-in publishes its amount, the
amount of one position (lane A's v_out, at most the note) once per
position per year; a withdrawal publishes the retired note's amount (as an
undelegation always did). Holders of one vintage at a validator form an
anonymity set of that vintage's notes only, smaller than the validator's:
wallets should check in early in a month, when the current vintage is
young, and need not check in more than once a year. Within a vintage
nothing new is revealed. A retired vintage's total supply and value are
public (they were part of public books already). The chain's launch month is
the base vintage (`base_vintage` in genesis).

---

## 9. Allocation (Groundworks)

- The validators' Groundworks voters are x/shieldedstaking's weighted voters
  (8.6).
- A self-bond counts toward Groundworks weight only at a Bonded validator
  (`bondedWeight`, `GroundworksWeightSource.Weight`); the operator is resynced
  when its validator bonds or starts unbonding, and while its bond remains
  its vote is kept at weight zero (the weight returns with no new vote). A
  self-bond withdrawn takes its weight with it.
- A voter's split drops options pruned since it was cast (at its next resync
  and in the export).
- **Leases.** Every Groundworks split is leased for
  `groundworks_lease_seconds` (x/allocation param 2; 0 = default 365 days;
  else 1 day to 2 years), as a caretaker split is for caretaker_vote_seconds:
  an operator's split (`MsgSetAllocations`, `Voter.expires_at` field 5).
  Casting again renews the lease (from that block); a resync at a new
  weight keeps it. Genesis refuses an account's Groundworks split with no
  `expires_at`. Stake notes' votes carry no lease: they end
  with their stake vintage (8.6, 8.9); operators' splits are the only
  leased weight in `x/allocation`.
  - **Where a lease retires: only x/allocation's BeginBlock sweep**
    (`SweepLapses`, from the BeginBlocker's settle of each stream). It walks
    every lease due by the block time in time order (`VoterLapses`), settles
    the index to each lapse time and retires that weight there
    (`SetWeightedVoterSettled` / `writeVoter`, no further settle), then
    settles to the block time: the emission after a lapse is never shared
    with the lapsed weight. It drains the whole due queue, uncapped, so
    after it nothing is due for the rest of the block. After a halt of H
    seconds that is the retirements of the splits cast in an H-long window a
    lease earlier, in one (slower) block.
    **Bound** (audit R3-C1): a lease ends at cast block time + L, so one
    block's casts share one lapse second and only a halt packs several
    blocks' worth into one sweep. Account leases are operators' only, one
    per operator, so the first block after a halt retires at most one lease
    per operator. Stake note votes end with their vintage, whose retirement is
    bounded per block (8.9).
  - **Every other settle** (a tx, a staking hook, an EndBlock resync:
    `AdvanceIndex` / `advanceIndexTo`) moves the index only and never
    touches a voter, vote or total, so a caller that reads a vote
    or voter, settles, then writes cannot undo or double a lapse. Callers
    also settle before they read. Should a lease ever be due at such a
    settle (only a module settling Groundworks in BeginBlock before
    x/allocation could cause it; none does), it stops the index at that
    lapse time instead of passing it. (Audit round 2, CD-1: before, any
    settle retired leases, capped at 1000 lapse seconds; a backlog past the
    cap left leases due at tx time, where read-settle-write callers
    resurrected lapsed weight, subtracted a position (the votes'
    predecessor) twice so its option's last position could never unlock, or re-filed a lapsed operator vote
    with no lease.)
  - A lease whose retirement fails is re-queued a day after the block it
    failed in (`LapseRetryAt`, `LapseRetrySeconds`), counting meanwhile,
    never halting. A deterministic failure therefore keeps its weight, and
    its options keep earning on it, for good: alert on it.
  - Events: `split_lapsed` (operators).
  - **Alerting** (x/allocation/types/events.go; none halts anything):

    | event | attributes | meaning | alert |
    | --- | --- | --- | --- |
    | `lease_retire_failed` | `stream`, `lapser` (`account`), `key` (voter), `expires_at`, `retry_at`, `error` | a due lease could not be retired; it counts until `retry_at` and retries daily for ever | any occurrence (page) |
    | `lease_settle_held` | `stream`, `expires_at` | a settle other than the sweep met a due lease and held the index there; should never happen | any occurrence (page) |
    | `lease_backlog_drained` | `stream`, `lapse_seconds` | one sweep walked more than 1000 lapse seconds (a halt's backlog), exact but slow | informational |
- The gov module account is on the blocked list.

---

## 10. Dex

Private msgs (fee from the bundle's uerth balance; actions run in the ante,
atomically with the spend):

| Msg | releases | sighash fields | gas |
| --- | --- | --- | --- |
| MsgNoteSwap {…, denom_in 8, amount_in 9} | denom_in | Bytes(denom_in), amount_in, Bytes(denom_out), min_amount_out, pc, Bytes(ciphertext) | 300,000 + 1 note |
| MsgAddLiquidityShielded {…, erth_amount 11} | both legs | pool_id, Bytes(min_shares), share_pc, Bytes(share_ciphertext), refund_pc, Bytes(refund_ciphertext), erth_amount | 300,000 + 3 notes |
| MsgRemoveLiquidityShielded | dexlp/<pool> | pool_id, erth_pc, Bytes(erth_ciphertext), token_pc, Bytes(token_ciphertext) | 200,000 + 2 notes |

- Swap: the asset in goes to the module (`ReleaseToModule`) and into the
  reserves; the output is minted as a note to `pc`. The fee is the whole uerth
  balance unless denom_in is uerth (then balance − amount_in). A holder of
  only ANML needs an ERTH note to pay a swap's fee. The swap fee rounds up.
- LP shares are private: `dexlp/<pool>` is a pool-locked pool asset;
  `MsgAddLiquidityShielded` mints the shares as a note to `share_pc` and what
  the ratio does not take back as refund notes (one ciphertext for both refund
  notes). Only pool reserves and module-held liquidity are public.
- **LP share notes are transferable, not owner-locked.** A `dexlp/<pool>`
  note is an ordinary pool note: any bundle may spend it and output it to any
  pc, so a shielded transfer (MsgSend with only the fee as balance, no
  receiver) hands shares to another person privately, and the new owner may
  withdraw them. "Pool-locked" refuses only an unshield (`checkUnshield`:
  `IsPoolLocked`, before anything is spent; x/shielded 1109 `ErrSendRestricted`): shares
  leave the pool only through `MsgRemoveLiquidityShielded`
  (`ReleaseToModule`). Owner-locked notes are stake notes alone (3.3).
  Test: `TestDexAnmlPoolLiquidity` (the transfer passes every rule, the
  unshield is refused).
- `MsgRemoveLiquidityShielded` releases exactly `dexlp/<pool>` into an
  `LpUnbonding` with no address (`withdrawal_id = 0x00 || first nf`); at
  maturity both legs are minted as notes (`MintNoteSplit`). A withdrawal whose
  note leg is above `32 × (2^63 − 1)` (a quarter of the split capacity) is
  refused when it starts (1101). A payout that fails keeps its escrowed
  shares: `payout_attempts` (LpUnbonding field 10) + 1, completion moves to
  `now + 3600 << min(attempts − 1, 8)`; event `lp_unbond_payout_failed`
  carries `attempts` and `retry_at`. At most `LpUnbondSweepLimit` (50)
  payouts and `LpUnbondNoteBudget` (256) notes a block (a payout passing it
  waits unless it is the sweep's first).
- Signed paths minting notes: `MsgBuyAnml` (ANML minted as a note),
  `MsgRemoveLiquidity` of a shielded-only pool (its ANML leg minted to a
  stored pc). ANML exists only as notes: every transparent ANML leg is
  refused.
- Every other private mint is atomic with its msg (an oversized value fails
  the tx) or bounded far below 2^63.
- `volume_depth_cap_per_day` is at most 1,000.

---

## 11. Genesis, invariants, exports

### 11.1 x/shielded

Genesis fields: params 1, assets 2, commitments 3 (the note tree, in
position order), nullifiers 4, roots 5, turnstiles 6, vault_balances 7,
pending_ibc_refunds 8. InitGenesis rebuilds the tree and checks the recorded
roots against it; the turnstile (5.3) and vault (`AssertVaultInvariants`)
invariants check every balance against the bank, and `AssertShieldedIBCInvariants`
asserts that `shielded_ibc` holds zero resting bank balance (in-flight
`PendingIBCRefunds` coins sit in ICS-20 channel escrow or burned vouchers).

### 11.2 x/shieldedstaking

Genesis fields: params 1, epoch 2, validators 3, unbond_records 4, positions
5 (the Groundworks votes; named for the retired positions), next_position_id
6 (the next vote id), snapshots 7, votes 8, stake_commitments 9,
stake_nullifiers 10 (insertion order), stake_roots 11, snapshot_seq 12,
supply_checkpoints 13, epoch_sweep 14, pending_releases 15, retiring_escrows
16, unbond_payouts 17, next_unbond_payout_id 18, moves 19, debt_rows 20
(insertion order, latest retained), max_unbonding_seconds 21, base_vintage
22 (0: InitGenesis takes the genesis month), vintage_supplies 23 (each carrying
its `scale` field 4), retired_vintages 24, max_clear_before 25 (8.9).
`ValidatorState.slash_debt` is field 9, `scale` is field 10, and
`scale_at_block_start` is field 11; `SupplyCheckpoint.scale` is field 4. The
vintage sweep is not exported (the first block after import sweeps every
book again; retiring is idempotent).

InitGenesis: re-inserts stake nullifiers in order and checks every
snapshot's nf_root against the tree at its nf_size; rebuilds
`UsedVoteNullifiers`, Groundworks totals, the debt tree and reward escrows
(not exported; refuses an operator whose withdraw address is neither itself
nor its escrow); loads the moves before checking x/staking's redelegations:
every redelegation must be the module's (a genesis redelegation by anyone
else is refused), every unmatured module entry's shares must equal its moves'
shares exactly, at most 1,024 entries of positive height per pair; entries at
height ≤ 0 carry no shares and no duplicates (a move there must still match
such an entry's completion).

Validate refuses: a zero or repeated stake nullifier; a malformed nf_root or
an nf_size beyond the tree; a repeated or malformed vote key; a note vote
without exactly 2 non-zero vote nullifiers (the first its key's) or sharing one with
another vote on the proposal; a vote key other than `0x00 || nullifier` (the
retired position votes' `0x01 || id` included); payouts per record
not summing to its outstanding, a value not positive, a payout without a
pc or blind ciphertext (a held one: with one), retry_at not set exactly when attempts > 0; a
Groundworks vote's derth + pending outside 1..2^63−1 (either negative), a
pending exposure without its move key, move time and matures_at (or those
without a pending exposure), a malformed, zero or repeated
tag, a vote without a split or a vintage, or with a lease; a
vintage supply that is negative (or zero without a locked `scale > 0`), has an
invalid scale (not 0 or a power of 10 ≤ 10^18, or exceeding the book's scale),
is repeated, not a vintage or at a validator with no book, or a book whose
`derth_supply` is not `Σ S_{v,m} × (book_scale / scale_m)`; a retired vintage with remaining_supply outside
1..supply or remaining_value above value, or whose held payout (no pc) is
missing, shared or not its remaining_value; a payout with no pc that no
retired vintage holds; move and debt row keys not
canonical, distinct and nonzero; retained outside 0..credited; a cut move
without its row; a move or debt row key that is not a spent stake nullifier;
a move's completion different from its entry's. x/personhood genesis refuses
records dated after genesis and handle leases past genesis +
handle_lease_max.

Invariants (`AssertInvariants`; the epoch end reports, never halts; skipped
with an event above `InvariantBookLimit` 1,000 books/records/Groundworks votes; each
redelegation record decoded once a pass):

1. ERTH: module uerth balance == queued delegations + matured payouts not yet
   made.
2. derth is never a coin; derth of the live Groundworks votes of v's
   vintage m plus their pending exposures (at their post-slash worth) ≤
   S_{v,m}.
3. Unbonding: per validator, UNBONDING records' sum == the module's SDK
   entries' initial balances; each record's height has an entry.
4. Rate: pending_undelegation == PENDING targets, `D + W + P ≥ U`, and
   `derth_supply × rate == D + W + P − U` (short by at most
   ceil(supply × 1e-18) + 1 uerth, never over).
5. Reward escrows: every validator's escrow recorded and its withdraw
   address; no other; the module account's withdraw address is itself.
6. Groundworks totals of a live vintage == Σ derth × percent of its live
   Groundworks votes (a retired vintage's are stale until swept).
7. Stake nullifier tree (O(1)): size 0 or 1 + its last value's leaf index;
   recorded latest size ≤ size.
8. Payouts: each record's payouts sum to its outstanding; every payout in
   exactly one queue (a held one, no pc, in none); every MATURED record
   with untried payouts marked.
9. Redelegations: every x/staking redelegation is the module's, between two
   different validators, 1..1,024 entries of positive height in
   creation-height order, every unmatured positive-height entry holding
   exactly its moves' shares; no unbonding delegation left set aside.
10. Slash debt: every unmatured move is in an unmatured entry of its pair at
    its height with its completion; retained is its row's (or its credit);
    the debt tree's size is 0 or 1 + its last leaf index, one key and one
    retained per leaf; no slash left watched outside BeginBlock.
11. Stake vintages: `derth_supply_v == Σ S_{v,m} × (book_scale / scale_m)` over
    v's stored vintage supplies (each positive, valid power-of-10 `scale_m ≤
    book_scale`, none without a book); once the month's sweep is done every
    stored vintage is live; every retired vintage has 0 < remaining_supply
    ≤ supply, remaining_value ≤ value and, while value remains, a held
    payout (no pc) of exactly remaining_value.

### 11.3 Exports

Allocation splits and Groundworks votes drop options pruned since. A zero-height
export drops open moves (8.7).

### 11.4 Launch ceremony

The committed genesis is the placeholder until the operator runs
`scripts/ceremony.sh --launch <launch.json> --genesis-time <RFC3339> --memo-peer ID@HOST:PORT --moniker NAME`
(networks/genesis/README.md): the operator, its consensus key, the
placeholder accounts to remove and the keys never to reuse come from the
operator's launch file (its mnemonic is read at run time only), and the
genesis is rebuilt. The genesis sha256
at the top of this document is the placeholder's; the ceremony prints the
launch one. `TestLaunchCeremony` reports PENDING CEREMONY until then
(`EARTH_REQUIRE_CEREMONY=1` fails instead).

The `--memo-peer` host is the launch genesis's only advertised peer, so it
must be dialable from anywhere: a global IP (private, CGNAT 100.64.0.0/10,
loopback, link-local, reserved, documentation and multicast ranges are
refused, IPv4-mapped ones too), or a fully qualified DNS name that **must
resolve to public addresses only**. The script resolves a name and refuses
it if it does not resolve or any address is not global, and refuses
internal suffixes (`.local`, `.internal`, `.lan`, `.home.arpa`, ...). It
cannot see split-horizon DNS: use a name only if it resolves the same,
publicly, everywhere; prefer the public IP. (Audit round 2, CD-4.)

---

## 12. Wallet formats

### 12.1 Ciphertexts

    v2 regular note (every bundle output, 676 bytes, single-curve Grumpkin DH + ZIP-212 rseed + ZIP-302 512B memo):
      ct  = compress(epk) (32) || ChaCha20-Poly1305(key, nonce = 12 zero bytes, pt)
      key = HKDF-SHA256(compress([esk] * pk_d), salt "earth.note.v2", info epk || cm)
      pt  = 0x02 || diversifier (11) || asset_id (32) || value (u64 BE) || rho (32) || rseed (32) || memo (512)

    v2 amount-blind note (every chain mint / contract payout / IBC inbound note, 636 bytes):
      salt "earth.blind.v2", info epk
      pt  = 0x03 || diversifier (11) || rho (32) || rseed (32) || memo (512)

    v2 outgoing viewing ciphertext (every bundle action `out_ciphertext`, 112 bytes):
      ock = HKDF-SHA256(ovk, salt "earth.out.v2", info cm (32) || cv (64) || epk (32))
      out = ChaCha20-Poly1305(ock, nonce = 12 zero bytes, compress(pk_d) (32) || compress(auth_d) (32) || esk (32))

    wallet stake note (every stake proof output, 201 bytes, Grumpkin DH under pk_stake = [ivk] * G_STAKE):
      key = HKDF-SHA256(compress([esk] * pk_stake), salt "earth.stake.v3", info epk || cm)
      ct  = compress(epk) (32) || ChaCha20-Poly1305(key, nonce = 12 zero bytes,
                             0x04 || asset_id (32) || amount (u64) || rho (32) || rcm (32) ||
                             move_key (32) || move_time (u64) || exposed (u64)) || tag (16)

A v2 blind ciphertext is bound to its note by the cm check: the owner opens it,
recomputes dpk, rcm, pc, and cm from the published denom and amount, and accepts only a
matching cm. The chain checks only the stake ciphertext's length (the wallet
defines its AEAD). Wallets keep no self-mint counters: every owned note is
found by trial decryption and the cm check, or (referral notes) by handle dpk.
Every ciphertext in msgs has a fixed exact size (`NoteCiphertextBytes = 676`,
`BlindCiphertextBytes = 636`, `OutCiphertextBytes = 112`, `WalletStakeCiphertextBytes = 201`).

### 12.2 Building txs

- **Gas and memo** are chosen before proving (simulate: proofs are not
  verified there); gas_limit = simulated + 10%.
- **Bundles**: at least 2 actions, one anchor; pad to a fixed bucket where
  possible (action count leaks shape).
- **Stake proofs**: clear_before = `Query/DebtTree.clear_before` and
  debt_root = `Query/DebtTree.root`, read at proving time (accepted while
  clear_before ≥ the chain's − 3,600 s and the root is current; a slash
  reaching a redelegation changes the root: re-prove). Every input
  publishes its Groundworks tag (padding: its own, for the padding rho).
- **Vintages** (8.9): read `Query/Vintages` (or every validator's) for
  `base_vintage` and `current_vintage`; a note's asset is
  `VintageDenom(valoper, vintage, base)`. A delegation and every credit
  (redelegation, check-in) land in the current month: prove for it, and
  re-prove if the month turns before the tx lands (the ante refuses at no
  cost). Set every msg's `vintage` to the notes' month (0 is accepted for
  the base vintage; a non-zero value is appended
  to the sighash). Keep one note per (validator, vintage). Check in each
  note before its vintage's `retires_at` (once a year is enough; early in a
  month: the current vintage's anonymity set grows through the month): one
  `MsgCheckIn` per note, all of it (`amount` = its unexposed amount; a kept
  label's exposure stays, and checks in after it clears), merging into the
  current vintage's unlabelled note or a padding input, passing the split
  so the vote moves with it. After retirement, withdraw each retired note
  whole (`MsgUndelegate`, `vintage` = its month, `amount` = its value
  (labelled: clear it), a zero note out, no split) to a fresh pool pc; the
  payout comes at the record's maturity (`Query/Vintages.retired[].record`).
- **Groundworks**: the owner picks one split; every stake msg then carries
  it (`groundworks_split`) with `vote_tag = H(TAG_GW, nk, out_rho)` and
  `vote_weight` = the output's unexposed amount and, for a kept label,
  `pending_key/time/exposed` = the label's (for a redelegation, both
  outputs, the credit's pending part implied; a zero-amount output does not
  vote). Moved stake needs no re-vote. To vote all stake, send one
  `MsgRestake` per validator with the split; to stop, one with none. A
  restored wallet adopts its split from `Query/GroundworksVotes` (the vote
  whose tag is one of its notes'). Votes have no lease: a
  check-in carries them into the current vintage.
- **Validator list** (`Query/Validators`, `/earth/shieldedstaking/v1/validators`):
  wallets read **every page** of it, at one height (the response's `height`;
  pin later pages with the `x-cosmos-block-height` header), and quote from
  it; never ask about one validator (`Query/Validator`, x/staking's
  per-validator queries) before a staking msg: that ties the asking IP to
  the intent. Pages walk x/staking's validators in its key order (standard
  `PageRequest`; limit at most 200, default 100; `count_total` on an offset
  page); the last page also carries the books of validators x/staking has
  removed (`staking.operator_address` ""). Each `ValidatorQuote`: x/staking's
  `Validator` (status, jailed, tokens, shares, commission, description,
  unbonding time), `tombstoned`, `delegatable` and `refusal` (why a
  delegation or a redelegation into it would be refused: unknown, jailed,
  tombstoned, slashed to nothing, or settling), `book` (P =
  pending_delegation, U = pending_undelegation, S = derth_supply,
  epoch_rate, slash_debt), `backing` B, `supply` S, `rate`, `delegation` D,
  `rewards` W, and `redelegations` (the module's x/staking entries out of it
  per destination: `entries`, `counted_entries`, for MsgRedelegate's gas,
  8.3). Snapshots (votes) and the debt tree are global queries already.
- **Delegate quote**: B, S, and book `scale` from the list (plus the target
  vintage's `scale_m`, `factor = book_scale / scale_m`); `derth = floor(amount ×
  S / (B × factor))` less a margin for the rate's drift until the tx lands
  (~10 ppm), or `floor(amount / factor)` while S = 0. Lane A spends your
  derth/<v> note or pads (a fresh rho, position 0, nf = H(TAG_SNF, nk, rho, 0));
  output = old + derth (a labelled input keeps its label and exposure).
- **Undelegate**: the change, or a zero note (amount 0, fresh rho/rcm)
  when nothing is left; a labelled note releases only its unexposed part (or
  clears first). Undelegate: a fresh pool opening to a diversified address
  `(d, pk_d)`, `pc = PC(dpk, rho, rcm)`, `ciphertext = EncryptBlindNote(d,
  rho, rseed, memo)` to your own address; remember `payout_id`; find the payout
  by trial decryption of `shielded_mint`
  (several notes may share one ciphertext) or by
  `shieldedstaking_unbond_payout.payout_id`.
- **Redelegate quote**: `value = floor(amount × factor_src × B_src / S_src)`;
  `dst_derth = floor(arrives × S_dst / (B_dst × factor_dst))` less both rates'
  margins, arrives = value − 1,001 uerth (a bonded part up to 0.001 ERTH stays
  with src and x/staking truncates a uerth), or value exactly when src is
  Unbonded and its queue covers it. The split (8.7 step 3) uses src's `delegation` D, `book` U and
  queue P + `rewards` W (the rewards join the queue first); dst must be
  `delegatable`. Lane A as an undelegation; lane B spends your unlabelled
  derth/<dst> note (or pads), cr_v_in = dst_derth, cr_move_time = move_time =
  the latest block's time. Gas varies with the pair's entry count: simulate.
  A refused quote costs nothing.
- **Clearing**: after move_time + window, any lane-A proof may clear, with
  the witness from the debt rows (rebuild with zk/debt from Query/DebtTree or
  `shieldedstaking_debt_row` events; a move without a row: its low leaf).
- **Votes**: `Query/Snapshot(proposal_id)` for root, tree_size, nf_root,
  nf_size. Up to two of the owner's derth/<validator> notes under the
  snapshot (position < tree_size, nullifier absent under nf_root, vnf not
  used). Rebuild the nullifier tree at the snapshot from the first
  nf_size − 1 stake nullifiers in insertion order (`Query/StakeNullifierTree
  {start, limit}`: values from leaf start+1, up to 1,000 a page, with size
  and roots; or `shieldedstaking_stake_nullifier` events, which carry
  `index`; read failed txs too); its root must equal nf_root. Low leaf of nf:
  the predecessor (else the sentinel: value 0, index 0) with next = nf's
  successor (else 0, 0). vnf = H(TAG_VNF, nk, rho, pos, proposal_id); weight
  = RoundVoteWeight(Σ values); an unused slot carries padding (below); debt_root the current root. Prover
  arrays per slot (amount, rho, rcm, pos, path, low_*, label and debt
  witness, vnf). See the padding rule below.
- **Vote padding (wallet rule).** A vote always carries exactly two
  non-zero, distinct vote nullifiers. A vote of one note fills the other
  slot with padding: draw r, a fresh uniformly random field element (a CSPRNG,
  e.g. 64 random bytes reduced mod p) for every vote and never reuse it;
  vnf_pad = H(TAG_VPAD, nk, r, proposal_id) (`privacy.VotePadNF`,
  privacy_core `vote_pad_nf`); put the note and the padding in a random slot
  order. The prover's padding slot: amount 0, rho = r, every other field 0,
  vnf = vnf_pad. vote_nullifiers = the two slots' vnfs in that order (the
  record's key is the first, whichever it is). Remember the notes' vnfs as
  voted; the padding needs no record. Gas: 1 + 2 note writes for every vote.
- **Discovery**: every stake note is a proof output with a wallet
  ciphertext. Find derth credited by a delegation or redelegation in your own
  output (the response's `position` names the merged note).
- **Indexer**: serve stake nullifiers in insertion order with their leaf
  index (page by index) or proxy `Query/StakeNullifierTree`; include failed
  txs' ante events.

---

## 13. Known limitations and audit notes

Audit scope beyond the circuits: bb's MSM black box (`cycle_group` batch_mul)
must be sound for witness points, including `G_s == G_o` and `v = 0`;
gnark-crypto grumpkin is "partially audited" and non-constant-time (the chain
only verifies; wallets sign with their own code); the binding Schnorr is
textbook. The −G canonicality check (2.6.4) is the only defence against that
inflation.

Accepted:

- Action count shows a bundle's shape; wallets pad.
- Fee amounts are wallet-chosen (wallets should round to a fixed schedule).
- Timing between a move and a switch, or a registration and a claim, can link
  a passport to a handle. Wallets suggest a random delay before a move and
  let the user choose when (6.6); they never move automatically.
- Selling the passport: a holder who gives a buyer her passport data (DG1,
  SOD) and an old identity secret lets him register her passport to his own
  identity and move her split or handle to it for one lease (6.2); a
  register proof run as a multi-party computation (her passport, his
  id_secret) does the same without showing him the data. Registration
  proves knowledge of the identity's secret, not who holds the passport;
  nothing on chain can tell. Without the passport data no sale is
  enforceable (audit R2-B1).
- Private stake votes keep their expedited-round vote after a demotion while
  human votes rescope.
- derth is owner-locked, but nk can be sold off-chain. If whole-account sales
  appear, stake notes could additionally be bound to a personhood identity.
- Transparent tx replay across relaunches under the same chain id (account numbers are not
  offset; relaunches always bump the chain id).
- A single YES carries an uncontested removal ballot (by design).
- Contract, ICA and group operators; dust undelegations; TWAP precision; the
  export-to-relaunch gap credited at the pre-export price.
- An expired registration proves until the expiry sweep reaches it (6.1).
- A slash with no matching replay falls on dst's book (event emitted).

Tx result bytes (`app/result_cap.go`, audit R6-E-1). A tx's ABCI result
(events, msg responses, log) is stored twice and kept for ever, and every
block_results / tx answer rebuilds it in memory at ~6x. wasmd charges ~1 gas
per byte of contract events and nothing per byte of response data, so before
this one 100M-gas tx could store ~100 MB. Consensus now meters the msg phase
of every tx, at the one point every msg passes (each route of baseapp's msg
router, wrapped in place; nested msgs count once, in the outer msg):

| | |
|---|---|
| free per tx | 8 KiB (1.5x MsgRegister, the largest chain flow at 5.4 KB) |
| past that | 20 gas per byte (twice the tx-bytes price) |
| cap per tx | 1 MiB of msg results in total, and 1 MiB per top-level msg: over it the tx fails with `ErrTxTooLarge` (sdk code 21), msgs reverted, fee charged, stored result < 4 KiB (audit R8-D-1) |
| relay txs | a tx of relay msgs only (packet receive, ack, timeout, v1 and v2; client update and misbehaviour) has no byte cap: gas bounds it (5 MB at max_gas 100M), and no packet is undeliverable for its size (audit R7-C-1, R8-C-1) |
| IBC application | every application route (ICS-20 with callbacks, ICA host, contract ports; v1 and v2) may emit 512 KiB per received packet (events plus twice the ack); past that its state and events are dropped and the packet gets an error acknowledgement. A contract port's ack/timeout past it fails (audit R8-C-1) |
| IBC callback | a callback contract's events capped at 256 KiB: over it the callback fails (on receive: error acknowledgement, the packet is still received) |
| gov proposals (EndBlock) | no gas there; every proposal msg of one EndBlock shares a 1 MiB total, past it the msg errors and its proposal is FAILED (audit R7-C-2) |
| error text | cut to 1 KiB, code and codespace kept: a failed tx's log, nested msgs' errors, IBC callbacks' `callback_error`, the ICA host's and contract ports' error attributes (audit R8-C-1) |
| how bytes count | at their worst-case JSON size, as RPC and LCD answers write them: each event string byte 1, or 2 for `"` `\` and `\n`-style escapes, or 6 for `<` `>` `&`, other control characters and invalid UTF-8 (U+2028/2029: 6 for 3); msg responses 2 per byte (hex in the LCD). Escape-free ASCII counts its length, so the chain's flows cost the same (R8-D-1 follow-up) |

A block then holds at most ~10 MB of results (5 MB paid at max_gas 100M, or
~1,100 contract txs at the free tier). Standard ante events for a signed tx are
under 1 KB, while a private tx's bundle ante events (~1.4 KB per action for v2
676B ciphertexts, 112B `out_ciphertext`, and 64B `cv` — ~22.6 KB at 16 actions,
~45 KB at 32) are fixed by its shape and capped per block by
`max_private_actions_per_block`. Ante-executed variable-output actions
(`MsgExecuteContractPrivate` and `MsgSendIBC`) enforce explicit 1 MiB result
caps and excess result-byte gas pricing (`app/resultcap`, `app/wasm_vault.go`,
`app/ibc_shielded.go`). An ICS-20 MsgRecvPacket is 3.7 KB, 168 KB
with ibc-go's 32 KiB memo maximum, 823 KB when that memo is all '<' (the
packet's JSON escapes it, and core logs the packet hex-encoded twice). A
packet to a contract port or the ICA host has no memo cap and can carry
~1 MiB of data, ~4 MB counted for one MsgRecvPacket at ~90M gas: still
within the relay tx bound (audit R9-C-1). A
relay batch past 8 KiB pays per byte (gas is simulated). Relay txs have no
byte cap so that no packet, and no batch holding one, can be failed by its
size: 38 packets with eight max-memo ones store 1.44 MB for 34M gas and are
delivered (`TestResultCapRelayBatch`), and a packet whose callback fails
with a ~0.9 MB error is delivered with a 1 KiB error in an error ack
(`TestResultCapUndeliverablePacket`). What a packet's contents can add is
bounded at the application instead (512 KiB, errors 1 KiB). The free tier
stays per tx, so a tx of many cheap msgs gets one, and the block bound
holds. Since bytes count at their JSON size, the limits bound the answers
too, up to the uncounted JSON structure (at most 3.3x, for attributes with
a one-byte key and an empty value). Worst cases (`app/resultcap`,
`TestResultCapWorstCase`): any non-relay tx ≤ 1 MiB counted, 3.43 MB of RPC
JSON at most; a relay tx 5 MB counted at 100M gas, ≤ ~16.4 MB of JSON;
block_results of a max block ~18 MB of JSON, plus gov's EndBlock. Relayers: keep batches to ~10 msgs and
the gas multiplier at 1.3 or more (simulate prices the bytes). wasmd's own gas register
is unchanged: the meter prices what is stored, for every module, including
response data and IBC acks that wasmd's event costs never see.
