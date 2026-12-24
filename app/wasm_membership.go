package app

import (
	"encoding/hex"
	"encoding/json"
	"fmt"

	storetypes "cosmossdk.io/store/types"
	wasmkeeper "github.com/CosmWasm/wasmd/x/wasm/keeper"
	wasmvmtypes "github.com/CosmWasm/wasmvm/v3/types"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	sdk "github.com/cosmos/cosmos-sdk/types"

	personhoodkeeper "github.com/earth-network/earth/x/personhood/keeper"
	personhoodtypes "github.com/earth-network/earth/x/personhood/types"
	shieldedkeeper "github.com/earth-network/earth/x/shielded/keeper"
	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
	"github.com/earth-network/earth/zk/privacy"
)

const (
	maxAppScopeBytes  = 256
	maxAppSignalBytes = 1024
	maxAppProofBytes  = 32 * 1024

	// MinMembershipVerifyGas is the consensus minimum gas floor charged for
	// VerifyMembership even if governance lowers params.ProofVerificationGas.
	MinMembershipVerifyGas uint64 = shieldedtypes.DefaultProofVerificationGas
)

// earthCustomQuery is the JSON envelope CosmWasm contracts pass inside
// QueryRequest::Custom. Every variant is additive so existing contracts never
// break.
type earthCustomQuery struct {
	VerifyMembership *verifyAppMembershipRequest `json:"verify_membership,omitempty"`
	VaultDeposit     *struct{}                   `json:"vault_deposit,omitempty"`
	VaultBalance     *vaultBalanceQueryRequest   `json:"vault_balance,omitempty"`
	VaultBalances    *vaultBalancesQueryRequest  `json:"vault_balances,omitempty"`
	PrivateCaller    *struct{}                   `json:"private_caller,omitempty"`
}

type vaultBalanceQueryRequest struct {
	Contract string `json:"contract,omitempty"`
	Denom    string `json:"denom"`
}

type vaultBalancesQueryRequest struct {
	Contract string `json:"contract,omitempty"`
}

type wasmCoinJSON struct {
	Denom  string `json:"denom"`
	Amount string `json:"amount"`
}

// verifyAppMembershipRequest verifies a registered human's UltraHonk membership
// proof against the chain's live identity tree, isolated to the calling
// CosmWasm contract via privacy.AppScope(caller, app_scope).
//
// Byte slices use standard base64 in JSON (matching CosmWasm's Binary type).
type verifyAppMembershipRequest struct {
	AppScope       []byte `json:"app_scope"`
	Signal         []byte `json:"signal"`
	Root           []byte `json:"root"`
	Nullifier      []byte `json:"nullifier"`
	Proof          []byte `json:"proof"`
	MaxActivation  *int64 `json:"max_activation,omitempty"`
	MaxPredecessor *int64 `json:"max_predecessor,omitempty"`
}

type verifyAppMembershipResponse struct {
	Valid        bool   `json:"valid"`
	ScopeHex     string `json:"scope_hex"`
	NullifierHex string `json:"nullifier_hex"`
}

// appMembershipQuerier intercepts QueryRequest::Custom for Earth-native
// proof-of-personhood verification while delegating every other query unchanged.
//
// Security invariants:
//   - Caller binding: `caller` comes from wasmd's execution frame, never from
//     contract JSON, so Contract B cannot request nullifiers for Contract A or
//     for any protocol scope ("claim", "caretaker", "handle", "proposal", ...).
//   - Replay protection: `signal` is domain-bound to (chainID, caller, payload).
//   - CPU DoS protection: charges the chain's PrivateGasPrices.proof gas BEFORE
//     running the CGo UltraHonk verifier.
type appMembershipQuerier struct {
	inner      wasmkeeper.WasmVMQueryHandler
	personhood personhoodkeeper.Keeper
	shielded   shieldedkeeper.Keeper
}

var _ wasmkeeper.WasmVMQueryHandler = appMembershipQuerier{}

func (q appMembershipQuerier) HandleQuery(
	ctx sdk.Context,
	caller sdk.AccAddress,
	request wasmvmtypes.QueryRequest,
) ([]byte, error) {
	if request.Custom == nil {
		return q.inner.HandleQuery(ctx, caller, request)
	}

	var envelope earthCustomQuery
	if err := json.Unmarshal(request.Custom, &envelope); err != nil {
		return nil, fmt.Errorf("invalid earth custom query: %w", err)
	}
	switch {
	case envelope.VerifyMembership != nil:
		return q.handleVerifyMembership(ctx, caller, envelope.VerifyMembership)
	case envelope.VaultDeposit != nil:
		coins := vaultDepositFor(ctx, caller)
		out := make([]wasmCoinJSON, 0, len(coins))
		for _, c := range coins {
			out = append(out, wasmCoinJSON{Denom: c.Denom, Amount: c.Amount.String()})
		}
		return json.Marshal(struct {
			Coins []wasmCoinJSON `json:"coins"`
		}{Coins: out})
	case envelope.VaultBalance != nil:
		target := caller.String()
		if envelope.VaultBalance.Contract != "" {
			bz, err := q.shielded.AddressCodec().StringToBytes(envelope.VaultBalance.Contract)
			if err != nil {
				return nil, fmt.Errorf("invalid contract address: %w", err)
			}
			canon, err := q.shielded.AddressCodec().BytesToString(bz)
			if err != nil {
				return nil, fmt.Errorf("invalid contract address: %w", err)
			}
			target = canon
		}
		if err := sdk.ValidateDenom(envelope.VaultBalance.Denom); err != nil {
			return nil, fmt.Errorf("invalid denom: %w", err)
		}
		amt, err := q.shielded.GetVaultBalance(ctx, target, envelope.VaultBalance.Denom)
		if err != nil {
			return nil, err
		}
		return json.Marshal(struct {
			Amount wasmCoinJSON `json:"amount"`
		}{Amount: wasmCoinJSON{Denom: envelope.VaultBalance.Denom, Amount: amt.String()}})
	case envelope.VaultBalances != nil:
		target := caller.String()
		if envelope.VaultBalances.Contract != "" {
			bz, err := q.shielded.AddressCodec().StringToBytes(envelope.VaultBalances.Contract)
			if err != nil {
				return nil, fmt.Errorf("invalid contract address: %w", err)
			}
			canon, err := q.shielded.AddressCodec().BytesToString(bz)
			if err != nil {
				return nil, fmt.Errorf("invalid contract address: %w", err)
			}
			target = canon
		}
		coins, err := q.shielded.GetAllVaultBalances(ctx, target)
		if err != nil {
			return nil, err
		}
		out := make([]wasmCoinJSON, 0, len(coins))
		for _, c := range coins {
			out = append(out, wasmCoinJSON{Denom: c.Denom, Amount: c.Amount.String()})
		}
		return json.Marshal(struct {
			Balances []wasmCoinJSON `json:"balances"`
		}{Balances: out})
	case envelope.PrivateCaller != nil:
		return json.Marshal(struct {
			Address string `json:"address"`
		}{Address: WasmPrivateCallerAddress().String()})
	default:
		return nil, fmt.Errorf("unsupported earth custom query")
	}
}

func (q appMembershipQuerier) handleVerifyMembership(
	ctx sdk.Context,
	caller sdk.AccAddress,
	req *verifyAppMembershipRequest,
) ([]byte, error) {
	// CH-H1: Reject VerifyMembership in read-only /smart/ queries and CheckTx /
	// ReCheckTx contexts so unauthenticated HTTP GETs cannot trigger CGo
	// UltraHonk proof verifications. Contracts invoking VerifyMembership during
	// transaction execution run in ExecModeFinalize or ExecModeSimulate.
	mode := ctx.ExecMode()
	if mode != sdk.ExecModeFinalize && mode != sdk.ExecModeSimulate {
		return nil, fmt.Errorf("verify_membership is only available during transaction execution")
	}

	if len(req.AppScope) == 0 || len(req.AppScope) > maxAppScopeBytes {
		return nil, fmt.Errorf("app_scope must be 1..%d bytes", maxAppScopeBytes)
	}
	if len(req.Signal) > maxAppSignalBytes {
		return nil, fmt.Errorf("signal exceeds %d bytes", maxAppSignalBytes)
	}
	if len(req.Root) != 32 {
		return nil, fmt.Errorf("root must be 32 bytes, got %d", len(req.Root))
	}
	if len(req.Nullifier) != 32 {
		return nil, fmt.Errorf("nullifier must be 32 bytes, got %d", len(req.Nullifier))
	}
	if len(req.Proof) == 0 || len(req.Proof) > maxAppProofBytes {
		return nil, fmt.Errorf("proof must be 1..%d bytes", maxAppProofBytes)
	}

	// CH-H2: Default omitted (nil) bounds to NoBound while preserving explicit 0
	// (e.g., max_predecessor: 0 for fresh-registrant-only passports).
	maxActivation := personhoodtypes.NoBound
	if req.MaxActivation != nil {
		if *req.MaxActivation < 0 {
			return nil, fmt.Errorf("max_activation must be non-negative")
		}
		maxActivation = *req.MaxActivation
	}
	maxPredecessor := personhoodtypes.NoBound
	if req.MaxPredecessor != nil {
		if *req.MaxPredecessor < 0 {
			return nil, fmt.Errorf("max_predecessor must be non-negative")
		}
		maxPredecessor = *req.MaxPredecessor
	}

	// Meter UltraHonk verification CPU cost upfront before touching CGo, with a
	// consensus minimum gas floor so governance cannot underprice CGo proofs.
	proofGas, _, err := q.shielded.PrivateGasPrices(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading private gas prices: %w", err)
	}
	if proofGas < MinMembershipVerifyGas {
		proofGas = MinMembershipVerifyGas
	}
	ctx.GasMeter().ConsumeGas(proofGas, "earth_verify_app_membership")

	m := personhoodtypes.Membership{
		Root:      req.Root,
		Nullifier: req.Nullifier,
		Proof:     req.Proof,
	}
	if err := q.personhood.CheckMembership(ctx, m); err != nil {
		return nil, err
	}

	callerStr := caller.String()
	scope := privacy.AppScope(callerStr, req.AppScope)
	signal := privacy.AppSignal(ctx.ChainID(), callerStr, req.Signal)

	st := personhoodkeeper.MembershipStatement{
		Scope:           scope,
		Signal:          signal,
		ExcludedDsc:     fr.Element{},
		ExcludedCountry: fr.Element{},
		MaxActivation:   maxActivation,
		MaxPredecessor:  maxPredecessor,
	}

	if mode == sdk.ExecModeFinalize {
		// Count contract VerifyMembership proofs against the per-block proof cap
		// using CountWasmProof (survives wasmd's discarded query CacheContext) so
		// signed MsgExecuteContract cannot bypass max_private_actions_per_block.
		if err := q.shielded.CountWasmProof(ctx.WithGasMeter(storetypes.NewInfiniteGasMeter())); err != nil {
			return nil, err
		}
		if err := q.personhood.VerifyMembership(ctx, m, st); err != nil {
			return nil, err
		}
	} else {
		// In Simulate, skip CGo UltraHonk verification (just as PrivateMsgDecorator
		// does) to prevent unauthenticated /simulate CPU DoS while preserving
		// exact gas estimation and proof-shape validation.
		if err := shieldedtypes.CheckProofLength(req.Proof); err != nil {
			return nil, err
		}
	}

	scopeBytes := privacy.FieldBytes(scope)
	resp := verifyAppMembershipResponse{
		Valid:        true,
		ScopeHex:     hex.EncodeToString(scopeBytes),
		NullifierHex: hex.EncodeToString(req.Nullifier),
	}
	return json.Marshal(resp)
}
