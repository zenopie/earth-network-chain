package types

import (
	"cosmossdk.io/x/tx/signing"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/msgservice"

	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
)

func RegisterInterfaces(registrar codectypes.InterfaceRegistry) {
	registrar.RegisterImplementations((*sdk.Msg)(nil),
		&MsgSwap{},
		&MsgRemoveLiquidity{},
		&MsgAddLiquidity{},
		&MsgCreatePool{},
		&MsgUpdateParams{},
		&MsgNoteSwap{},
		&MsgBuyAnml{},
		&MsgAddLiquidityShielded{},
		&MsgRemoveLiquidityShielded{},
	)
	msgservice.RegisterMsgServiceDesc(registrar, &_Msg_serviceDesc)
}

// The private msgs have no signers: their authorization is their bundle.
// depinject collects signing.CustomGetSigner one provider at a time, hence one
// function per msg.
func ProvideNoteSwapGetSigners() signing.CustomGetSigner {
	return shieldedtypes.NoSigners("earth.dex.v1.MsgNoteSwap")
}
func ProvideAddLiquidityShieldedGetSigners() signing.CustomGetSigner {
	return shieldedtypes.NoSigners("earth.dex.v1.MsgAddLiquidityShielded")
}
func ProvideRemoveLiquidityShieldedGetSigners() signing.CustomGetSigner {
	return shieldedtypes.NoSigners("earth.dex.v1.MsgRemoveLiquidityShielded")
}
