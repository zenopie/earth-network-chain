package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"cosmossdk.io/core/address"
	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	ibctransferkeeper "github.com/cosmos/ibc-go/v10/modules/apps/transfer/keeper"
	ibctransfertypes "github.com/cosmos/ibc-go/v10/modules/apps/transfer/types"
	clientkeeper "github.com/cosmos/ibc-go/v10/modules/core/02-client/keeper"
	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	connectionkeeper "github.com/cosmos/ibc-go/v10/modules/core/03-connection/keeper"
	connectiontypes "github.com/cosmos/ibc-go/v10/modules/core/03-connection/types"
	channelkeeper "github.com/cosmos/ibc-go/v10/modules/core/04-channel/keeper"
	channeltypes "github.com/cosmos/ibc-go/v10/modules/core/04-channel/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
	porttypes "github.com/cosmos/ibc-go/v10/modules/core/05-port/types"
	ibcapi "github.com/cosmos/ibc-go/v10/modules/core/api"
	ibcexported "github.com/cosmos/ibc-go/v10/modules/core/exported"

	"github.com/earth-network/earth/app/resultcap"
	shieldedkeeper "github.com/earth-network/earth/x/shielded/keeper"
	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
	"github.com/earth-network/earth/zk/privacy"
)

// CheckTx/ReCheckTx timeout safety margins for MsgSendIBC so transactions
// admitted to the mempool do not immediately expire on counterparty client
// updates before FinalizeBlock.
const (
	ibcCheckTxMinTimeoutBlocks = uint64(5)
	ibcCheckTxMinTimeoutMargin = uint64(120 * time.Second)
)

// earthShieldMemoSpec is the JSON object placed under the "earth_shield" key in
// an ICS-20 packet memo to atomically shield incoming IBC tokens on arrival:
//
//	{"earth_shield": {"pc": "<base64|hex 32B Fr>", "ciphertext": "<base64|hex 636B blind v2>"}}
//
// Setting the packet's receiver to the canonical shielded_ibc module account
// avoids leaking any transparent user earth1... address on either chain.
type earthShieldMemoSpec struct {
	Pc         string `json:"pc"`
	Ciphertext string `json:"ciphertext"`
}

func decodeFixedBytes(s string, want int) ([]byte, error) {
	if s == "" {
		return nil, errorsmod.Wrapf(shieldedtypes.ErrInvalidIBCAction, "empty byte field, want %d bytes", want)
	}
	if len(s) == 2*want {
		b, err := hex.DecodeString(s)
		if err == nil && len(b) == want {
			return b, nil
		}
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != want {
		return nil, errorsmod.Wrapf(shieldedtypes.ErrInvalidIBCAction, "expected %d bytes encoded as base64 or hex", want)
	}
	return b, nil
}

// parseEarthShieldMemo inspects an ICS-20 memo for {"earth_shield": {...}}.
// Non-JSON memos or JSON memos without "earth_shield" return found=false, err=nil
// so ordinary ICS-20 transfers pass straight through.
func parseEarthShieldMemo(memo string) (pc, ct []byte, found bool, err error) {
	trimmed := strings.TrimSpace(memo)
	if len(trimmed) < 2 || trimmed[0] != '{' {
		return nil, nil, false, nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &top); err != nil {
		return nil, nil, false, nil
	}
	raw, ok := top["earth_shield"]
	if !ok {
		return nil, nil, false, nil
	}
	if _, hasDestCb := top["dest_callback"]; hasDestCb {
		return nil, nil, true, errorsmod.Wrap(shieldedtypes.ErrInvalidIBCAction, "earth_shield memo cannot be combined with dest_callback")
	}
	rawTrim := bytes.TrimSpace(raw)
	if len(rawTrim) == 0 || bytes.Equal(rawTrim, []byte("null")) {
		return nil, nil, true, errorsmod.Wrap(shieldedtypes.ErrInvalidIBCAction, "earth_shield memo object is empty")
	}
	dec := json.NewDecoder(bytes.NewReader(rawTrim))
	dec.DisallowUnknownFields()
	var spec earthShieldMemoSpec
	if err := dec.Decode(&spec); err != nil {
		return nil, nil, true, errorsmod.Wrapf(shieldedtypes.ErrInvalidIBCAction, "invalid earth_shield memo: %v", err)
	}
	pc, err = decodeFixedBytes(spec.Pc, 32)
	if err != nil {
		return nil, nil, true, errorsmod.Wrapf(err, "earth_shield.pc")
	}
	if _, err := privacy.FieldFromBytes(pc); err != nil {
		return nil, nil, true, errorsmod.Wrapf(shieldedtypes.ErrInvalidNote, "earth_shield.pc: %v", err)
	}
	ct, err = decodeFixedBytes(spec.Ciphertext, shieldedtypes.BlindCiphertextBytes)
	if err != nil {
		return nil, nil, true, errorsmod.Wrapf(err, "earth_shield.ciphertext")
	}
	if err := shieldedtypes.CheckBlindCiphertext("earth_shield.ciphertext", ct); err != nil {
		return nil, nil, true, errorsmod.Wrap(shieldedtypes.ErrInvalidNote, err.Error())
	}
	return pc, ct, true, nil
}

func hasSrcCallbackMemo(memo string) bool {
	trimmed := strings.TrimSpace(memo)
	if len(trimmed) < 2 || trimmed[0] != '{' {
		return false
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &top); err != nil {
		return false
	}
	_, ok := top["src_callback"]
	return ok
}

// receivedIBCCoin computes the exact local bank coin minted or unescrowed by
// ibctransfer.Keeper.OnRecvPacket for data over (sourcePort/sourceChannel ->
// destPort/destChannel).
func receivedIBCCoin(
	data ibctransfertypes.InternalTransferRepresentation,
	sourcePort, sourceChannel, destPort, destChannel string,
) (sdk.Coin, error) {
	amt, ok := math.NewIntFromString(data.Token.Amount)
	if !ok || !amt.IsPositive() {
		return sdk.Coin{}, errorsmod.Wrapf(ibctransfertypes.ErrInvalidAmount, "invalid transfer amount %q", data.Token.Amount)
	}
	denom := data.Token.Denom
	denom.Trace = append([]ibctransfertypes.Hop(nil), data.Token.Denom.Trace...)
	if denom.HasPrefix(sourcePort, sourceChannel) {
		denom.Trace = denom.Trace[1:]
	} else {
		denom.Trace = append([]ibctransfertypes.Hop{ibctransfertypes.NewHop(destPort, destChannel)}, denom.Trace...)
	}
	return sdk.NewCoin(denom.IBCDenom(), amt), nil
}

func formatPositions(pos []uint64) string {
	if len(pos) == 0 {
		return ""
	}
	parts := make([]string, len(pos))
	for i, p := range pos {
		parts[i] = strconv.FormatUint(p, 10)
	}
	return strings.Join(parts, ",")
}

func shieldReceivedCoin(
	ctx sdk.Context,
	shielded shieldedkeeper.Keeper,
	ac address.Codec,
	receiverStr string,
	coin sdk.Coin,
	pc, ct []byte,
) ([]uint64, error) {
	recvBz, err := ac.StringToBytes(receiverStr)
	if err != nil {
		return nil, err
	}
	recvAddr := sdk.AccAddress(recvBz)
	if recvAddr.Equals(shielded.ShieldedIBCAddress()) {
		return shielded.MintNoteSplit(ctx, shieldedtypes.ShieldedIBCModuleName, coin, pc, ct)
	}
	return shielded.ShieldSplit(ctx, recvAddr, coin, pc, ct)
}

// --- IBC v1 Shielded Transfer Middleware ------------------------------------

// shieldedIBCMiddleware sits directly above ibctransfer.IBCModule (and below
// ibccallbacks and PFM) on the transfer stack so that:
//   - Incoming ICS-20 packets with {"earth_shield": {"pc", "ciphertext"}} are
//     atomically shielded into x/shielded (rolling back with an IBC error ack on
//     any failure so the counterparty refunds cleanly).
//   - Timed-out or error-acknowledged outbound MsgSendIBC packets are
//     automatically refunded from shielded_ibc straight back into the shielded
//     pool as fresh note(s) to (refund_pc, refund_ciphertext).
//   - No untrusted callback contract ever executes while ShieldedIBCDepositContext
//     is set on ctx.
type shieldedIBCMiddleware struct {
	app      porttypes.IBCModule
	shielded shieldedkeeper.Keeper
	ac       address.Codec
}

var (
	_ porttypes.IBCModule             = shieldedIBCMiddleware{}
	_ porttypes.PacketDataUnmarshaler = shieldedIBCMiddleware{}
)

func newShieldedIBCMiddleware(app porttypes.IBCModule, shielded shieldedkeeper.Keeper, ac address.Codec) shieldedIBCMiddleware {
	return shieldedIBCMiddleware{app: app, shielded: shielded, ac: ac}
}

func (m shieldedIBCMiddleware) OnChanOpenInit(
	ctx sdk.Context, order channeltypes.Order, connectionHops []string,
	portID, channelID string, counterparty channeltypes.Counterparty, version string,
) (string, error) {
	return m.app.OnChanOpenInit(ctx, order, connectionHops, portID, channelID, counterparty, version)
}

func (m shieldedIBCMiddleware) OnChanOpenTry(
	ctx sdk.Context, order channeltypes.Order, connectionHops []string,
	portID, channelID string, counterparty channeltypes.Counterparty, counterpartyVersion string,
) (string, error) {
	return m.app.OnChanOpenTry(ctx, order, connectionHops, portID, channelID, counterparty, counterpartyVersion)
}

func (m shieldedIBCMiddleware) OnChanOpenAck(
	ctx sdk.Context, portID, channelID, counterpartyChannelID, counterpartyVersion string,
) error {
	return m.app.OnChanOpenAck(ctx, portID, channelID, counterpartyChannelID, counterpartyVersion)
}

func (m shieldedIBCMiddleware) OnChanOpenConfirm(ctx sdk.Context, portID, channelID string) error {
	return m.app.OnChanOpenConfirm(ctx, portID, channelID)
}

func (m shieldedIBCMiddleware) OnChanCloseInit(ctx sdk.Context, portID, channelID string) error {
	return m.app.OnChanCloseInit(ctx, portID, channelID)
}

func (m shieldedIBCMiddleware) OnChanCloseConfirm(ctx sdk.Context, portID, channelID string) error {
	return m.app.OnChanCloseConfirm(ctx, portID, channelID)
}

func (m shieldedIBCMiddleware) UnmarshalPacketData(ctx sdk.Context, portID, channelID string, bz []byte) (any, string, error) {
	u, ok := m.app.(porttypes.PacketDataUnmarshaler)
	if !ok {
		return nil, "", errorsmod.Wrap(shieldedtypes.ErrInvalidIBCAction, "underlying IBC module does not implement PacketDataUnmarshaler")
	}
	return u.UnmarshalPacketData(ctx, portID, channelID, bz)
}

func (m shieldedIBCMiddleware) OnRecvPacket(
	ctx sdk.Context,
	channelVersion string,
	packet channeltypes.Packet,
	relayer sdk.AccAddress,
) ibcexported.Acknowledgement {
	data, err := ibctransfertypes.UnmarshalPacketData(packet.GetData(), channelVersion, "")
	if err != nil {
		return m.app.OnRecvPacket(ctx, channelVersion, packet, relayer)
	}
	pc, ct, hasShield, err := parseEarthShieldMemo(data.Memo)
	if !hasShield {
		return m.app.OnRecvPacket(ctx, channelVersion, packet, relayer)
	}
	if err != nil {
		return channeltypes.NewErrorAcknowledgement(err)
	}

	execCtx, write := ctx.CacheContext()
	recvCtx := execCtx
	if recvBz, aerr := m.ac.StringToBytes(data.Receiver); aerr == nil && sdk.AccAddress(recvBz).Equals(m.shielded.ShieldedIBCAddress()) {
		recvCtx = sdk.UnwrapSDKContext(m.shielded.ShieldedIBCDepositContext(execCtx))
	}
	ack := m.app.OnRecvPacket(recvCtx, channelVersion, packet, relayer)
	if ack == nil || !ack.Success() {
		return ack
	}

	coin, err := receivedIBCCoin(data, packet.SourcePort, packet.SourceChannel, packet.DestinationPort, packet.DestinationChannel)
	if err != nil {
		return channeltypes.NewErrorAcknowledgement(err)
	}
	positions, err := shieldReceivedCoin(execCtx, m.shielded, m.ac, data.Receiver, coin, pc, ct)
	if err != nil {
		return channeltypes.NewErrorAcknowledgement(err)
	}
	write()
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		shieldedtypes.EventTypeIBCReceive,
		sdk.NewAttribute(shieldedtypes.AttributeKeyPort, packet.DestinationPort),
		sdk.NewAttribute(shieldedtypes.AttributeKeyChannel, packet.DestinationChannel),
		sdk.NewAttribute(shieldedtypes.AttributeKeySequence, strconv.FormatUint(packet.Sequence, 10)),
		sdk.NewAttribute(shieldedtypes.AttributeKeyReceiver, data.Receiver),
		sdk.NewAttribute(shieldedtypes.AttributeKeyAmount, coin.String()),
		sdk.NewAttribute(shieldedtypes.AttributeKeyPosition, formatPositions(positions)),
	))
	return ack
}

func (m shieldedIBCMiddleware) OnAcknowledgementPacket(
	ctx sdk.Context,
	channelVersion string,
	packet channeltypes.Packet,
	acknowledgement []byte,
	relayer sdk.AccAddress,
) error {
	refund, found, err := m.shielded.GetPendingIBCRefund(ctx, packet.SourcePort, packet.SourceChannel, packet.Sequence)
	if err != nil {
		return err
	}
	if !found {
		return m.app.OnAcknowledgementPacket(ctx, channelVersion, packet, acknowledgement, relayer)
	}

	var ack channeltypes.Acknowledgement
	if err := ibctransfertypes.ModuleCdc.UnmarshalJSON(acknowledgement, &ack); err != nil {
		return m.app.OnAcknowledgementPacket(ctx, channelVersion, packet, acknowledgement, relayer)
	}

	appCtx := ctx
	if !ack.Success() {
		appCtx = sdk.UnwrapSDKContext(m.shielded.ShieldedIBCDepositContext(ctx))
	}
	if err := m.app.OnAcknowledgementPacket(appCtx, channelVersion, packet, acknowledgement, relayer); err != nil {
		return err
	}
	if err := m.shielded.DeletePendingIBCRefund(ctx, packet.SourcePort, packet.SourceChannel, packet.Sequence); err != nil {
		return err
	}
	if !ack.Success() {
		coin := sdk.NewCoin(refund.Denom, refund.Amount)
		positions, err := m.shielded.MintNoteSplitRefund(ctx, coin, refund.RefundPc, refund.RefundCiphertext)
		if err != nil {
			return errorsmod.Wrapf(err, "refunding %s after IBC ack error", coin)
		}
		ctx.EventManager().EmitEvent(sdk.NewEvent(
			shieldedtypes.EventTypeIBCRefund,
			sdk.NewAttribute(shieldedtypes.AttributeKeyPort, packet.SourcePort),
			sdk.NewAttribute(shieldedtypes.AttributeKeyChannel, packet.SourceChannel),
			sdk.NewAttribute(shieldedtypes.AttributeKeySequence, strconv.FormatUint(packet.Sequence, 10)),
			sdk.NewAttribute(shieldedtypes.AttributeKeyAmount, coin.String()),
			sdk.NewAttribute(shieldedtypes.AttributeKeyPosition, formatPositions(positions)),
			sdk.NewAttribute(shieldedtypes.AttributeKeyReason, "ack_error"),
		))
	}
	return nil
}

func (m shieldedIBCMiddleware) OnTimeoutPacket(
	ctx sdk.Context,
	channelVersion string,
	packet channeltypes.Packet,
	relayer sdk.AccAddress,
) error {
	refund, found, err := m.shielded.GetPendingIBCRefund(ctx, packet.SourcePort, packet.SourceChannel, packet.Sequence)
	if err != nil {
		return err
	}
	if !found {
		return m.app.OnTimeoutPacket(ctx, channelVersion, packet, relayer)
	}

	appCtx := sdk.UnwrapSDKContext(m.shielded.ShieldedIBCDepositContext(ctx))
	if err := m.app.OnTimeoutPacket(appCtx, channelVersion, packet, relayer); err != nil {
		return err
	}
	if err := m.shielded.DeletePendingIBCRefund(ctx, packet.SourcePort, packet.SourceChannel, packet.Sequence); err != nil {
		return err
	}
	coin := sdk.NewCoin(refund.Denom, refund.Amount)
	positions, err := m.shielded.MintNoteSplitRefund(ctx, coin, refund.RefundPc, refund.RefundCiphertext)
	if err != nil {
		return errorsmod.Wrapf(err, "refunding %s after IBC timeout", coin)
	}
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		shieldedtypes.EventTypeIBCRefund,
		sdk.NewAttribute(shieldedtypes.AttributeKeyPort, packet.SourcePort),
		sdk.NewAttribute(shieldedtypes.AttributeKeyChannel, packet.SourceChannel),
		sdk.NewAttribute(shieldedtypes.AttributeKeySequence, strconv.FormatUint(packet.Sequence, 10)),
		sdk.NewAttribute(shieldedtypes.AttributeKeyAmount, coin.String()),
		sdk.NewAttribute(shieldedtypes.AttributeKeyPosition, formatPositions(positions)),
		sdk.NewAttribute(shieldedtypes.AttributeKeyReason, "timeout"),
	))
	return nil
}

// --- IBC v2 Shielded Transfer Middleware ------------------------------------

// shieldedIBCMiddlewareV2 enables {"earth_shield": ...} inbound shielding on
// IBC v2 transfer packets as well.
type shieldedIBCMiddlewareV2 struct {
	app      ibcapi.IBCModule
	shielded shieldedkeeper.Keeper
	ac       address.Codec
}

var _ ibcapi.IBCModule = shieldedIBCMiddlewareV2{}

func newShieldedIBCMiddlewareV2(app ibcapi.IBCModule, shielded shieldedkeeper.Keeper, ac address.Codec) shieldedIBCMiddlewareV2 {
	return shieldedIBCMiddlewareV2{app: app, shielded: shielded, ac: ac}
}

func (m shieldedIBCMiddlewareV2) OnSendPacket(
	ctx sdk.Context, sourceClient, destinationClient string, sequence uint64,
	payload channeltypesv2.Payload, signer sdk.AccAddress,
) error {
	return m.app.OnSendPacket(ctx, sourceClient, destinationClient, sequence, payload, signer)
}

func (m shieldedIBCMiddlewareV2) OnRecvPacket(
	ctx sdk.Context, sourceClient, destinationClient string, sequence uint64,
	payload channeltypesv2.Payload, relayer sdk.AccAddress,
) channeltypesv2.RecvPacketResult {
	data, err := ibctransfertypes.UnmarshalPacketData(payload.Value, payload.Version, payload.Encoding)
	if err != nil {
		return m.app.OnRecvPacket(ctx, sourceClient, destinationClient, sequence, payload, relayer)
	}
	pc, ct, hasShield, err := parseEarthShieldMemo(data.Memo)
	if !hasShield {
		return m.app.OnRecvPacket(ctx, sourceClient, destinationClient, sequence, payload, relayer)
	}
	if err != nil {
		ctx.Logger().Info("shielded IBC v2 receive rejected: invalid earth_shield memo",
			"dest_client", destinationClient, "sequence", sequence, "err", err)
		return channeltypesv2.RecvPacketResult{Status: channeltypesv2.PacketStatus_Failure}
	}

	execCtx, write := ctx.CacheContext()
	recvCtx := execCtx
	if recvBz, aerr := m.ac.StringToBytes(data.Receiver); aerr == nil && sdk.AccAddress(recvBz).Equals(m.shielded.ShieldedIBCAddress()) {
		recvCtx = sdk.UnwrapSDKContext(m.shielded.ShieldedIBCDepositContext(execCtx))
	}
	res := m.app.OnRecvPacket(recvCtx, sourceClient, destinationClient, sequence, payload, relayer)
	if res.Status != channeltypesv2.PacketStatus_Success {
		return res
	}
	coin, err := receivedIBCCoin(data, payload.SourcePort, sourceClient, payload.DestinationPort, destinationClient)
	if err != nil {
		ctx.Logger().Info("shielded IBC v2 receive rejected: denom resolution failed",
			"dest_client", destinationClient, "sequence", sequence, "err", err)
		return channeltypesv2.RecvPacketResult{Status: channeltypesv2.PacketStatus_Failure}
	}
	positions, err := shieldReceivedCoin(execCtx, m.shielded, m.ac, data.Receiver, coin, pc, ct)
	if err != nil {
		ctx.Logger().Info("shielded IBC v2 receive rejected: shield failed",
			"dest_client", destinationClient, "sequence", sequence, "denom", coin.Denom, "err", err)
		return channeltypesv2.RecvPacketResult{Status: channeltypesv2.PacketStatus_Failure}
	}
	write()
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		shieldedtypes.EventTypeIBCReceive,
		sdk.NewAttribute(shieldedtypes.AttributeKeyPort, payload.DestinationPort),
		sdk.NewAttribute(shieldedtypes.AttributeKeyChannel, destinationClient),
		sdk.NewAttribute(shieldedtypes.AttributeKeySequence, strconv.FormatUint(sequence, 10)),
		sdk.NewAttribute(shieldedtypes.AttributeKeyReceiver, data.Receiver),
		sdk.NewAttribute(shieldedtypes.AttributeKeyAmount, coin.String()),
		sdk.NewAttribute(shieldedtypes.AttributeKeyPosition, formatPositions(positions)),
	))
	return res
}

func (m shieldedIBCMiddlewareV2) OnTimeoutPacket(
	ctx sdk.Context, sourceClient, destinationClient string, sequence uint64,
	payload channeltypesv2.Payload, relayer sdk.AccAddress,
) error {
	return m.app.OnTimeoutPacket(ctx, sourceClient, destinationClient, sequence, payload, relayer)
}

func (m shieldedIBCMiddlewareV2) OnAcknowledgementPacket(
	ctx sdk.Context, sourceClient, destinationClient string, sequence uint64,
	acknowledgement []byte, payload channeltypesv2.Payload, relayer sdk.AccAddress,
) error {
	return m.app.OnAcknowledgementPacket(ctx, sourceClient, destinationClient, sequence, acknowledgement, payload, relayer)
}

// --- MsgSendIBC PrivateActionHandler / PrivateActionExecutor ----------------

type preparedPrivateIBC struct {
	remainder shieldedtypes.Remainder
}

// ibcPrivateActionHandler executes MsgSendIBC atomically in the private ante:
// spends the bundle, pays the uerth fee, releases the single remainder coin to
// shielded_ibc, invokes ibctransfer.Transfer, and stores PendingIBCRefund so a
// later IBC timeout or error acknowledgement refunds into the shielded pool.
type ibcPrivateActionHandler struct {
	shielded   shieldedkeeper.Keeper
	transfer   *ibctransferkeeper.Keeper
	channel    *channelkeeper.Keeper
	connection *connectionkeeper.Keeper
	client     *clientkeeper.Keeper
}

var (
	_ shieldedtypes.PrivateActionHandler  = ibcPrivateActionHandler{}
	_ shieldedtypes.PrivateActionExecutor = ibcPrivateActionHandler{}
)

// estimatePrivateIBCResultBytes computes an upper-bound JSON-counted ABCI
// result byte count for the events emitted by MsgSendIBC inside the ante
// (send_packet packet_data + packet_data_hex, fungible_token_packet,
// shielded_ibc_send, and response overhead). Used both to price excess result
// bytes in PrivateActionGas and to reject oversized escaped memos before proof
// verification in CheckPrivateAction.
func estimatePrivateIBCResultBytes(m *shieldedtypes.MsgSendIBC, denom string, amount uint64) uint64 {
	pktData := ibctransfertypes.NewFungibleTokenPacketData(
		denom,
		strconv.FormatUint(amount, 10),
		"earth103kyq7cl7sqkw9m2tylhhac55wcxk5cflymc4l",
		m.Receiver,
		m.Memo,
	)
	rawPkt := pktData.GetBytes()
	var n uint64
	// send_packet: packet_data (JSON-escaped) + packet_data_hex (2x raw) + fixed attrs
	n += jsonLen(string(rawPkt)) + 2*uint64(len(rawPkt))
	// fungible_token_packet / ibc_transfer: memo + receiver + sender + denom + amount
	n += jsonLen(m.Memo) + jsonLen(m.Receiver) + jsonLen(denom)
	// shielded_ibc_send: receiver + fixed attrs
	n += jsonLen(m.Receiver)
	// Fixed overhead for event/attribute framing, port/channel/sequence/denom/amount/response.
	n += 2048
	return n
}

func (h ibcPrivateActionHandler) PrivateActionGas(ctx context.Context, msg shieldedtypes.PrivateMsg) (uint64, error) {
	m, ok := msg.(*shieldedtypes.MsgSendIBC)
	if !ok {
		return 0, shieldedtypes.ErrInvalidIBCAction.Wrapf("unexpected msg type %T", msg)
	}
	rem, err := shieldedtypes.Remainders(m)
	if err != nil {
		return 0, err
	}
	refundNotes, err := refundNoteCount(rem)
	if err != nil {
		return 0, err
	}
	_, noteGas, err := h.shielded.PrivateGasPrices(ctx)
	if err != nil {
		return 0, err
	}
	gas := shieldedtypes.BasePrivateIBCGas + noteGas*refundNotes
	if len(rem) == 1 {
		denom := rem[0].Denom
		if tok, err := h.transfer.TokenFromCoin(sdk.UnwrapSDKContext(ctx), sdk.NewCoin(rem[0].Denom, math.NewIntFromUint64(rem[0].Amount))); err == nil {
			denom = tok.Denom.Path()
		}
		if est := estimatePrivateIBCResultBytes(m, denom, rem[0].Amount); est > resultFreeBytes {
			gas += (est - resultFreeBytes) * resultGasPerByte
		}
	}
	return gas, nil
}

func (h ibcPrivateActionHandler) ReleasedDenoms(msg shieldedtypes.PrivateMsg) []string {
	rem, err := shieldedtypes.Remainders(msg)
	if err != nil || len(rem) != 1 {
		return nil
	}
	return []string{rem[0].Denom}
}

func (h ibcPrivateActionHandler) CheckPrivateAction(ctx context.Context, msg shieldedtypes.PrivateMsg) (any, error) {
	m, ok := msg.(*shieldedtypes.MsgSendIBC)
	if !ok {
		return nil, shieldedtypes.ErrInvalidIBCAction.Wrapf("unexpected msg type %T", msg)
	}
	if m.SourcePort != ibctransfertypes.PortID {
		return nil, shieldedtypes.ErrInvalidIBCAction.Wrapf("source_port must be %q, got %q", ibctransfertypes.PortID, m.SourcePort)
	}
	if hasSrcCallbackMemo(m.Memo) {
		return nil, shieldedtypes.ErrInvalidIBCAction.Wrap("MsgSendIBC does not allow src_callback memos")
	}
	rem, err := shieldedtypes.Remainders(m)
	if err != nil {
		return nil, err
	}
	if len(rem) != 1 {
		return nil, shieldedtypes.ErrInvalidIBCAction.Wrapf("MsgSendIBC requires exactly one released denom, got %d", len(rem))
	}
	r := rem[0]
	if h.shielded.IsShieldedOnly(r.Denom) || h.shielded.IsPoolLocked(r.Denom) || h.shielded.IsExcludedAsset(r.Denom) {
		return nil, shieldedtypes.ErrSendRestricted.Wrapf("%s cannot leave the shielded pool over IBC", r.Denom)
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	if !h.transfer.GetParams(sdkCtx).SendEnabled {
		return nil, ibctransfertypes.ErrSendDisabled
	}
	ch, found := h.channel.GetChannel(sdkCtx, m.SourcePort, m.SourceChannel)
	if !found {
		return nil, errorsmod.Wrapf(channeltypes.ErrChannelNotFound, "port %s channel %s", m.SourcePort, m.SourceChannel)
	}
	if ch.State != channeltypes.OPEN {
		return nil, errorsmod.Wrapf(channeltypes.ErrInvalidChannelState, "channel %s/%s state %s != OPEN", m.SourcePort, m.SourceChannel, ch.State)
	}
	if len(ch.ConnectionHops) == 0 {
		return nil, errorsmod.Wrapf(connectiontypes.ErrConnectionNotFound, "channel %s/%s has no connection hops", m.SourcePort, m.SourceChannel)
	}
	conn, found := h.connection.GetConnection(sdkCtx, ch.ConnectionHops[0])
	if !found {
		return nil, errorsmod.Wrapf(connectiontypes.ErrConnectionNotFound, "connection %s", ch.ConnectionHops[0])
	}
	if status := h.client.GetClientStatus(sdkCtx, conn.ClientId); status != ibcexported.Active {
		return nil, errorsmod.Wrapf(clienttypes.ErrClientNotActive, "client %s status is %s", conn.ClientId, status)
	}
	latestHeight := h.client.GetClientLatestHeight(sdkCtx, conn.ClientId)
	latestTimestamp, err := h.client.GetClientTimestampAtHeight(sdkCtx, conn.ClientId, latestHeight)
	if err != nil {
		return nil, errorsmod.Wrapf(err, "client %s consensus timestamp at %s", conn.ClientId, latestHeight)
	}
	isCheckTx := sdkCtx.IsCheckTx() || sdkCtx.IsReCheckTx()
	if m.TimeoutRevisionHeight != 0 {
		timeoutHeight := clienttypes.NewHeight(m.TimeoutRevisionNumber, m.TimeoutRevisionHeight)
		if latestHeight.GTE(timeoutHeight) {
			return nil, errorsmod.Wrapf(channeltypes.ErrPacketTimeout, "timeout height %s <= latest client height %s", timeoutHeight, latestHeight)
		}
		if isCheckTx && timeoutHeight.RevisionNumber == latestHeight.RevisionNumber &&
			timeoutHeight.RevisionHeight-latestHeight.RevisionHeight <= ibcCheckTxMinTimeoutBlocks {
			return nil, errorsmod.Wrapf(channeltypes.ErrPacketTimeout, "timeout height %s is within CheckTx safety margin (%d blocks) of latest client height %s",
				timeoutHeight, ibcCheckTxMinTimeoutBlocks, latestHeight)
		}
	}
	if m.TimeoutTimestamp != 0 {
		if latestTimestamp >= m.TimeoutTimestamp {
			return nil, errorsmod.Wrapf(channeltypes.ErrPacketTimeout, "timeout timestamp %d <= latest client timestamp %d", m.TimeoutTimestamp, latestTimestamp)
		}
		if isCheckTx && m.TimeoutTimestamp-latestTimestamp <= ibcCheckTxMinTimeoutMargin {
			return nil, errorsmod.Wrapf(channeltypes.ErrPacketTimeout, "timeout timestamp %d is within CheckTx safety margin of latest client timestamp %d",
				m.TimeoutTimestamp, latestTimestamp)
		}
	}
	coin := sdk.NewCoin(r.Denom, math.NewIntFromUint64(r.Amount))
	token, err := h.transfer.TokenFromCoin(sdkCtx, coin)
	if err != nil {
		return nil, err
	}
	if est := estimatePrivateIBCResultBytes(m, token.Denom.Path(), r.Amount); est > maxMsgResultBytes {
		return nil, sdkerrors.ErrTxTooLarge.Wrapf("private IBC result estimate is %d bytes, over the %d-byte limit", est, maxMsgResultBytes)
	}
	refundNotes, err := refundNoteCount(rem)
	if err != nil {
		return nil, err
	}
	if err := h.shielded.CheckMint(ctx, m.RefundPc, m.RefundCiphertext); err != nil {
		return nil, err
	}
	if err := h.shielded.CheckCapacity(ctx, uint64(shieldedtypes.ActionCount(m))+refundNotes); err != nil {
		return nil, err
	}
	return preparedPrivateIBC{remainder: r}, nil
}

func (h ibcPrivateActionHandler) VerifyPrivateAction(context.Context, shieldedtypes.PrivateMsg, any) error {
	return nil
}

func (h ibcPrivateActionHandler) ExecutesInAnte(shieldedtypes.PrivateMsg) bool { return true }

func (h ibcPrivateActionHandler) ExecutePrivateAction(
	ctx sdk.Context,
	msg shieldedtypes.PrivateMsg,
	prepared any,
) (any, error) {
	m, ok := msg.(*shieldedtypes.MsgSendIBC)
	if !ok {
		return nil, shieldedtypes.ErrInvalidIBCAction.Wrapf("unexpected msg type %T", msg)
	}
	p, ok := prepared.(preparedPrivateIBC)
	if !ok {
		return nil, shieldedtypes.ErrInvalidIBCAction.Wrap("missing prepared private IBC transfer")
	}

	positions, err := shieldedkeeper.AuthorizedPositions(ctx, m)
	if err != nil {
		return nil, err
	}
	var bundlePos []uint64
	if len(positions) > 0 {
		bundlePos = positions[0]
	}

	coin, err := h.shielded.ReleaseToModule(ctx, m, p.remainder.Denom, shieldedtypes.ShieldedIBCModuleName)
	if err != nil {
		return nil, err
	}
	senderStr, err := h.shielded.AddressCodec().BytesToString(h.shielded.ShieldedIBCAddress())
	if err != nil {
		return nil, err
	}
	execCtx, write := ctx.CacheContext()
	transferCtx := shieldedkeeper.WithoutAuthorization(execCtx)
	resp, err := h.transfer.Transfer(transferCtx, &ibctransfertypes.MsgTransfer{
		SourcePort:    m.SourcePort,
		SourceChannel: m.SourceChannel,
		Token:         coin,
		Sender:        senderStr,
		Receiver:      m.Receiver,
		TimeoutHeight: clienttypes.Height{
			RevisionNumber: m.TimeoutRevisionNumber,
			RevisionHeight: m.TimeoutRevisionHeight,
		},
		TimeoutTimestamp: m.TimeoutTimestamp,
		Memo:             m.Memo,
	})
	if err != nil {
		return nil, err
	}
	if err := h.shielded.SetPendingIBCRefund(execCtx, shieldedtypes.PendingIBCRefund{
		Port:             m.SourcePort,
		Channel:          m.SourceChannel,
		Sequence:         resp.Sequence,
		Denom:            coin.Denom,
		Amount:           coin.Amount,
		RefundPc:         m.RefundPc,
		RefundCiphertext: m.RefundCiphertext,
	}); err != nil {
		return nil, err
	}
	execCtx.EventManager().EmitEvent(sdk.NewEvent(
		shieldedtypes.EventTypeIBCSend,
		sdk.NewAttribute(shieldedtypes.AttributeKeyPort, m.SourcePort),
		sdk.NewAttribute(shieldedtypes.AttributeKeyChannel, m.SourceChannel),
		sdk.NewAttribute(shieldedtypes.AttributeKeySequence, strconv.FormatUint(resp.Sequence, 10)),
		sdk.NewAttribute(shieldedtypes.AttributeKeyReceiver, m.Receiver),
		sdk.NewAttribute(shieldedtypes.AttributeKeyAmount, coin.String()),
	))
	outResp := &shieldedtypes.MsgSendIBCResponse{
		Positions: bundlePos,
		Sequence:  resp.Sequence,
	}
	if err := checkPrivateIBCResultCap(execCtx, outResp); err != nil {
		return nil, err
	}
	write()
	if rm, ok := ctx.Value(resultMeterKey{}).(*resultMeter); ok && rm != nil {
		rm.anteCapped = true
	}
	return outResp, nil
}

func checkPrivateIBCResultCap(execCtx sdk.Context, resp *shieldedtypes.MsgSendIBCResponse) error {
	n := eventBytes(execCtx.EventManager().Events().ToABCIEvents())
	if anyResp, aerr := codectypes.NewAnyWithValue(resp); aerr == nil {
		n += resultcap.ResponseByteWeight*uint64(anyResp.Size()) + resultEventOverhead
	} else {
		n += resultcap.ResponseByteWeight*uint64(resp.Size()) + resultEventOverhead
	}
	n += resultMsgOverhead
	if n > maxMsgResultBytes {
		return sdkerrors.ErrTxTooLarge.Wrapf("private IBC result is %d bytes, over the %d-byte limit", n, maxMsgResultBytes)
	}
	return nil
}
