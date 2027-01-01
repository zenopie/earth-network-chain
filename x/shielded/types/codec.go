package types

import (
	"cosmossdk.io/x/tx/signing"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/msgservice"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func RegisterInterfaces(registrar codectypes.InterfaceRegistry) {
	registrar.RegisterImplementations((*sdk.Msg)(nil),
		&MsgUpdateParams{},
		&MsgRegisterAsset{},
		&MsgShield{},
		&MsgSend{},
		&MsgExecuteContractPrivate{},
		&MsgSendIBC{},
	)
	msgservice.RegisterMsgServiceDesc(registrar, &_Msg_serviceDesc)
}

// NoSigners declares a private msg's signers to be empty. It is the only way
// such a msg can exist at all: runtime.ProvideInterfaceRegistry validates the
// signing context and fails app construction for any Msg without a
// cosmos.msg.v1.signer option and without a custom getter.
func NoSigners(name protoreflect.FullName) signing.CustomGetSigner {
	return signing.CustomGetSigner{
		MsgType: name,
		Fn:      func(proto.Message) ([][]byte, error) { return [][]byte{}, nil },
	}
}

// ProvideSendGetSigners declares MsgSend's signers to be empty.
//
// Provided on its own, with no inputs, because the interface registry is
// built before any keeper: taking it from ProvideModule would be a cycle.
func ProvideSendGetSigners() signing.CustomGetSigner {
	return NoSigners("earth.shielded.v1.MsgSend")
}

// ProvideExecuteContractPrivateGetSigners declares MsgExecuteContractPrivate's
// signers to be empty.
func ProvideExecuteContractPrivateGetSigners() signing.CustomGetSigner {
	return NoSigners("earth.shielded.v1.MsgExecuteContractPrivate")
}

// ProvideSendIBCGetSigners declares MsgSendIBC's signers to be empty.
func ProvideSendIBCGetSigners() signing.CustomGetSigner {
	return NoSigners("earth.shielded.v1.MsgSendIBC")
}
