# Changelog

Operator-facing release notes for **earth** (`earth-4`).

This project follows [semantic versioning](https://semver.org). For a chain that
means **any consensus-affecting change is breaking**, because nodes running
different versions cannot agree.

## [earth-4] — Diversified Shielded Addresses, ZIP-302 512B Memos, and Native Shielded IBC

Fresh-start genesis for **`earth-4`** (Cosmos SDK v0.53, CosmWasm, IBC v10 + PFM v10.6.0, Barretenberg UltraHonk v5.0.0):

- **Orchard-style diversified shielded addresses (`erthz1…` v2) & strictly read-only viewing keys**: single-curve Grumpkin `(d(11), pk_d(32), auth_d(32))` (76B / 134 chars), ZIP-212 `rseed` derivation, O(1) trial decryption via `ivk`, strictly read-only viewing keys (`erthfvk1` 129B, `erthivk1` 97B, `erthovk1` 33B — watch-only address derivation without spend or message-signing authority), 112B `out_ciphertext` outgoing address recovery, 143B payment disclosures (`erthpay1`), on-chain `Handle.auth_d` binding, and `earth.sign.v2` off-chain Grumpkin Schnorr signatures under `G_MSG` + `auth_d` bound to `chain_id` + `origin`.
- **Standard Zcash ZIP-302 512-byte encrypted memos**: bundle note ciphertexts (`earth.note.v2`, 676B) and value-blind note ciphertexts (`earth.blind.v2`, 636B).
- **Native Bidirectional Shielded IBC + PFM**: inbound `{"earth_shield": ...}` ICS-20 middleware (IBC v1 & v2) with anonymous `shielded_ibc` receiver, zero-signer `MsgSendIBC` with automatic shielded timeout/error-ack refunds, and Packet Forward Middleware (`v10.6.0`).
- **Clean genesis**: cleared legacy `earth-4` upgrade handlers and migration code.

## [v3.1.0] — Structured Allocation Option Titles (`earth-4` upgrade)

- **`x/allocation`**:
  - Added dedicated `title` field (`<= 64` bytes, proto tag `12`) on `AllocationOption`, `MsgAddIntegratedOption` (tag `5`), and `MsgAddAddressOption` (tag `6`).
  - Added `v3.1.0` upgrade migration (`MigrateOptionTitles`) backfilling clean `title` + `description` on all existing Caretaker & Groundworks options (including `Registration rewards`, `Zoo Casino`, `LP rewards`, and `Emergency fund`) while leaving all balances and weights untouched.
  - Legacy `MsgAddAddressOption` / `MsgAddIntegratedOption` callers omitting `title` still work seamlessly (splitting `"Title — Description"` when separated).

## [earth-3] — Initial Launch

Fresh-start genesis for **`earth-3`** (Cosmos SDK v0.53, CosmWasm, IBC v10,
Barretenberg UltraHonk v5.0.0).

### Protocol Highlights

- **Four-pillar tokenomics (`x/earth`, `x/allocation`, `x/dex`, `x/personhood`)**:
  Fixed 4 ERTH/sec emission (1 ERTH/sec each to base staking, Groundworks,
  ANML buyback-and-burn, and Caretaker), 50% gas-fee burn, 5-year POL
  retirement, and flat reflexive DEX swap fee (`0.30%` down to `0.02%` floor
  based on decayed 14-day chain-wide ERTH volume).
- **Orchard-grade shielded pool (`x/shielded`, `zk/orchard`, `zk/privacy`)**:
  - Per-action UltraHonk proofs (`circuits/action`, 8 public inputs) with
    Grumpkin value commitments, per-asset canonical value bases, binding
    signatures, and 63-bit note value bounds (`2^63 - 1`).
  - Re-randomized Grumpkin spend-authorization keys (`G_SPEND`, `ak = ask * G_SPEND`,
    `owner_pk = H(TAG_OWNER, ak.x, ak.y, nk)`, `rk = ak + alpha * G_SPEND`)
    with 96-byte Grumpkin Schnorr `spend_auth_sig` verified on every bundle
    action, stake proof, and stake vote.
  - Viewing keys and payment disclosures: full viewing key (`erthfvk1...`),
    incoming viewing key (`erthivk1...`), outgoing viewing key (`erthovk1...`),
    80-byte outgoing ciphertexts (`out_ciphertext`, `earth.out.v1`), and
    per-transaction payment disclosures (`erthpay1...`).
- **Private staking (`x/shieldedstaking`)**:
  - Owner-locked stake note tree (`circuits/stake`, 27 public inputs),
    monthly stake vintages with per-vintage scaling and `MsgCheckIn`,
    note-enforced redelegation slash debt (`zk/debt`), in-place Groundworks
    voting with pending exposure maturity, atomic private delegation
    (`MsgDelegate`, zero `min_delegation`) and redelegation (`MsgRedelegate`),
    automatic undelegation payouts, and non-spending snapshot governance
    voting (`circuits/vote`, 11 public inputs, indexed stake nullifier tree
    `zk/indexed`).
- **Proof-of-personhood & bicameral governance (`x/personhood`, `x/pki`, `x/assembly`)**:
  - 33 passport registration circuits (`lean_poa_*`, 5 public inputs binding
    `id_secret` -> `idc`), CSCA trust store (`x/pki`), multi-day ANML claims
    (`MsgClaimAnmlDays`, `circuits/claim`), private handles and caretaker
    splits with succession moves (`circuits/move`), and anonymous bicameral
    governance votes (`circuits/membership`).
- **Permissionless CosmWasm with shielded vaults & ZK personhood (`x/wasm`, `app/wasm_vault.go`, `app/wasm_membership.go`)**:
  - `MsgExecuteContractPrivate` for anonymous shielded contract calls with
    escrowed `wasm_vault` accounting (`MintShieldedNote`, `TransferVault`,
    `BurnVault`, `SwapVault`, `DepositToVault`) and atomic revert refunds to
    `refund_pc` / `refund_ciphertext`.
  - Caller-isolated `verify_membership` custom query (`AppScope`/`AppSignal`)
    exposing ZK proof-of-personhood verification to any contract.
