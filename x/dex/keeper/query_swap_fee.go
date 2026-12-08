package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/earth-network/earth/x/dex/types"
)

// SwapFee reports the live flat reflexive swap fee in force for the current
// UTC day, together with the governance bounds and volume snapshot that
// produced it.
func (q queryServer) SwapFee(ctx context.Context, req *types.QuerySwapFeeRequest) (*types.QuerySwapFeeResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	params, err := q.k.Params.Get(ctx)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return nil, status.Error(codes.Internal, "internal error")
	}
	vol, err := q.k.effectiveFeeVolume(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &types.QuerySwapFeeResponse{
		SwapFee:        ComputeReflexiveSwapFee(params, vol),
		MinSwapFee:     params.MinSwapFeeOrDefault(),
		MaxSwapFee:     params.SwapFee,
		DailyFeeVolume: vol,
	}, nil
}
