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
		&MsgVoteProposal{},
		&MsgProposeRemoval{},
		&MsgVoteRemoval{},
	)
	msgservice.RegisterMsgServiceDesc(registrar, &_Msg_serviceDesc)
}

// Every msg of the chamber is private and has no signers; see x/shielded
// ProvideSendGetSigners. One provider per msg type.

func ProvideVoteProposalGetSigners() signing.CustomGetSigner {
	return shieldedtypes.NoSigners("earth.assembly.v1.MsgVoteProposal")
}

func ProvideProposeRemovalGetSigners() signing.CustomGetSigner {
	return shieldedtypes.NoSigners("earth.assembly.v1.MsgProposeRemoval")
}

func ProvideVoteRemovalGetSigners() signing.CustomGetSigner {
	return shieldedtypes.NoSigners("earth.assembly.v1.MsgVoteRemoval")
}
