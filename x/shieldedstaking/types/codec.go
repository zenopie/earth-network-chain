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
		&MsgUpdateParams{},
		&MsgDelegate{},
		&MsgRestake{},
		&MsgUndelegate{},
		&MsgStakeVote{},
		&MsgRedelegate{},
		&MsgCheckIn{},
	)
	msgservice.RegisterMsgServiceDesc(registrar, &_Msg_serviceDesc)
}

// Every private msg has no signers (see x/shielded/types.ProvideSendGetSigners).
// depinject collects signing.CustomGetSigner one provider at a time, hence one
// function per msg.
func ProvideDelegateGetSigners() signing.CustomGetSigner {
	return shieldedtypes.NoSigners("earth.shieldedstaking.v1.MsgDelegate")
}
func ProvideRestakeGetSigners() signing.CustomGetSigner {
	return shieldedtypes.NoSigners("earth.shieldedstaking.v1.MsgRestake")
}
func ProvideUndelegateGetSigners() signing.CustomGetSigner {
	return shieldedtypes.NoSigners("earth.shieldedstaking.v1.MsgUndelegate")
}
func ProvideStakeVoteGetSigners() signing.CustomGetSigner {
	return shieldedtypes.NoSigners("earth.shieldedstaking.v1.MsgStakeVote")
}
func ProvideRedelegateGetSigners() signing.CustomGetSigner {
	return shieldedtypes.NoSigners("earth.shieldedstaking.v1.MsgRedelegate")
}
func ProvideCheckInGetSigners() signing.CustomGetSigner {
	return shieldedtypes.NoSigners("earth.shieldedstaking.v1.MsgCheckIn")
}
