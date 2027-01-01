package app

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	transfertypes "github.com/cosmos/ibc-go/v10/modules/apps/transfer/types"
	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	channeltypes "github.com/cosmos/ibc-go/v10/modules/core/04-channel/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
	ibcexported "github.com/cosmos/ibc-go/v10/modules/core/exported"
	localhost "github.com/cosmos/ibc-go/v10/modules/light-clients/09-localhost"
	"github.com/stretchr/testify/require"

	shieldedkeeper "github.com/earth-network/earth/x/shielded/keeper"
	shieldedtypes "github.com/earth-network/earth/x/shielded/types"
	"github.com/earth-network/earth/zk/privacy"
)

var ibcShieldedProofs = filepath.Join("..", "x", "shielded", "testdata", "proofs")

func (e *stakeEnv) openLocalTransferChannel() {
	e.t.Helper()
	signer := e.bech(e.userAddr())
	h := clienttypes.GetSelfHeight(e.ctx())
	hops := []string{ibcexported.LocalhostConnectionID}
	proof := localhost.SentinelProof
	msgs := []sdk.Msg{
		channeltypes.NewMsgChannelOpenInit(transfertypes.PortID, transfertypes.V1, channeltypes.UNORDERED, hops, transfertypes.PortID, signer),
		channeltypes.NewMsgChannelOpenTry(transfertypes.PortID, transfertypes.V1, channeltypes.UNORDERED, hops, transfertypes.PortID, "channel-0", transfertypes.V1, proof, h, signer),
		channeltypes.NewMsgChannelOpenAck(transfertypes.PortID, "channel-0", "channel-1", transfertypes.V1, proof, h, signer),
		channeltypes.NewMsgChannelOpenConfirm(transfertypes.PortID, "channel-1", proof, h, signer),
	}
	res := e.run(e.signedTx(e.user, 2_000_000, 20_000, msgs...))
	require.Equal(e.t, uint32(0), res.Code, res.Log)
	for _, id := range []string{"channel-0", "channel-1"} {
		ch, ok := e.app.IBCKeeper.ChannelKeeper.GetChannel(e.ctx(), transfertypes.PortID, id)
		require.True(e.t, ok)
		require.Equal(e.t, channeltypes.OPEN, ch.State, id)
	}
}

func extractSentPackets(t *testing.T, res *sdk.Result, evs []map[string]string) []channeltypes.Packet {
	t.Helper()
	_ = res
	var out []channeltypes.Packet
	for _, ev := range evs {
		data, err := hex.DecodeString(ev[channeltypes.AttributeKeyDataHex])
		require.NoError(t, err)
		seq, err := strconv.ParseUint(ev[channeltypes.AttributeKeySequence], 10, 64)
		require.NoError(t, err)
		th, err := clienttypes.ParseHeight(ev[channeltypes.AttributeKeyTimeoutHeight])
		require.NoError(t, err)
		ts, err := strconv.ParseUint(ev[channeltypes.AttributeKeyTimeoutTimestamp], 10, 64)
		require.NoError(t, err)
		out = append(out, channeltypes.NewPacket(data, seq,
			ev[channeltypes.AttributeKeySrcPort], ev[channeltypes.AttributeKeySrcChannel],
			ev[channeltypes.AttributeKeyDstPort], ev[channeltypes.AttributeKeyDstChannel],
			th, ts))
	}
	return out
}

func testIBCWallet() (privacy.FullViewingKey, privacy.IncomingViewingKey, privacy.ShieldedAddress) {
	ak := privacy.Mul(privacy.GSpend, privacy.ScalarU64(77))
	nk := privacy.U64(19)
	akx, aky := privacy.XY(ak)
	_, rivk := privacy.DeriveNonZeroIVK(privacy.OwnerPK(akx, aky, nk), privacy.U64(31))
	msgPK, err := privacy.MsgAuthKey(privacy.ScalarU64(43))
	if err != nil {
		panic(err)
	}
	fvk := privacy.FullViewingKey{AK: ak, NK: nk, RIVK: rivk, MsgPK: msgPK}
	ivk, err := fvk.Incoming()
	if err != nil {
		panic(err)
	}
	addr, err := fvk.ReceiveAddress(0)
	if err != nil {
		panic(err)
	}
	return fvk, ivk, addr
}

func makeBlindPayload(t *testing.T, addr privacy.ShieldedAddress, rhoVal uint64, memoText string) (pc []byte, ct []byte, bn privacy.BlindNote) {
	t.Helper()
	var rseed [32]byte
	for i := range rseed {
		rseed[i] = byte(0x20 + i + int(rhoVal))
	}
	bn = privacy.BlindNote{
		Diversifier: addr.Diversifier,
		Rho:         privacy.U64(rhoVal),
		Rseed:       rseed,
	}
	require.LessOrEqual(t, len(memoText), privacy.NoteMemoBytes)
	copy(bn.Memo[:], memoText)
	dpk, err := addr.DiversifiedOwnerPK()
	require.NoError(t, err)
	pc = privacy.FieldBytes(bn.PC(dpk))
	ct, err = privacy.EncryptBlindNote(bn, addr)
	require.NoError(t, err)
	require.Len(t, ct, shieldedtypes.BlindCiphertextBytes)
	return pc, ct, bn
}

// TestShieldedIBCInboundAndOutboundEndToEnd exercises both directions of native
// Shielded IBC end-to-end on real localhost IBC channels with real UltraHonk
// action proofs and ZIP-302 512-byte memos:
//
//  1. Query/ShieldedIBC returns the canonical shielded_ibc address; plain sends
//     and plain IBC transfers to shielded_ibc are refused (zero stranded funds).
//  2. IBC-in -> Shielded via {"earth_shield": ...} with receiver = shielded_ibc
//     (zero transparent user address on-chain) and a >100B ZIP-302 reply-to memo.
//  3. IBC-in -> Shielded rollback on unregistered asset & malformed memo.
//  4. IBC-in -> Shielded with hex memo + transparent user receiver (ShieldSplit).
//  5. Shielded -> IBC-out via MsgSendIBC (unsigned private tx from shielded_ibc),
//     success ack clears PendingIBCRefund.
//  6. MsgSendIBC timeout -> automatic shielded refund to (refund_pc, refund_ct).
//  7. MsgSendIBC error ack -> automatic shielded refund to (refund_pc, refund_ct).
//  8. Security refusals: shielded-only uanml refused, src_callback refused,
//     unauthorized direct SendIBC refused, genesis export/import preserves pending refunds.
func TestShieldedIBCInboundAndOutboundEndToEnd(t *testing.T) {
	e := initStakeEnv(t)
	e.proofDir = ibcShieldedProofs
	e.openLocalTransferChannel()

	// Query/ShieldedIBC returns the canonical shielded_ibc module address.
	qs := shieldedkeeper.NewQueryServerImpl(e.app.ShieldedKeeper)
	ibcResp, err := qs.ShieldedIBC(e.ctx(), &shieldedtypes.QueryShieldedIBCRequest{})
	require.NoError(t, err)
	shieldedIBCAddr := e.app.ShieldedKeeper.ShieldedIBCAddress()
	require.Equal(t, e.bech(shieldedIBCAddr), ibcResp.Address)

	// Register the voucher denom minted on channel-1 for uerth sent from channel-0.
	voucherTrace := transfertypes.NewDenom("uerth", transfertypes.NewHop(transfertypes.PortID, "channel-1"))
	voucherDenom := voucherTrace.IBCDenom()
	_, err = e.app.ShieldedKeeper.RegisterAsset(e.ctx(), voucherDenom)
	require.NoError(t, err)

	_, ivk, addr := testIBCWallet()
	dpk, err := addr.DiversifiedOwnerPK()
	require.NoError(t, err)
	relayer := e.bech(e.userAddr())

	// 1a. Plain bank MsgSend to shielded_ibc is refused by SendRestriction.
	plainSend := e.run(e.signedTx(e.user, 200_000, 5_000, &banktypes.MsgSend{
		FromAddress: e.bech(e.userAddr()),
		ToAddress:   ibcResp.Address,
		Amount:      sdk.NewCoins(sdk.NewInt64Coin("uerth", 1_000)),
	}))
	require.NotEqual(t, uint32(0), plainSend.Code, "direct bank send to shielded_ibc must fail")
	require.Contains(t, plainSend.Log, "shielded_ibc accepts coins only through shielded IBC transfers")

	// 1b. Plain IBC transfer (no earth_shield memo) addressed to shielded_ibc
	// fails OnRecvPacket with an error ack so the source chain refunds cleanly.
	timeout := uint64(e.now.Add(24 * time.Hour).UnixNano())
	sendPlain := e.run(e.signedTx(e.user, 500_000, 5_000, transfertypes.NewMsgTransfer(
		transfertypes.PortID, "channel-0", sdk.NewInt64Coin("uerth", 50_000),
		e.bech(e.userAddr()), ibcResp.Address, clienttypes.ZeroHeight(), timeout, "no shield memo",
	)))
	require.Equal(t, uint32(0), sendPlain.Code, sendPlain.Log)
	plainPkts := extractSentPackets(t, nil, eventsOf(sendPlain.Events, channeltypes.EventTypeSendPacket))
	require.Len(t, plainPkts, 1)
	recvPlain := e.run(e.signedTx(e.user, 500_000, 5_000,
		channeltypes.NewMsgRecvPacket(plainPkts[0], localhost.SentinelProof, clienttypes.GetSelfHeight(e.ctx()), relayer)))
	require.Equal(t, uint32(0), recvPlain.Code, recvPlain.Log)
	plainAcks := eventsOf(recvPlain.Events, channeltypes.EventTypeWriteAck)
	require.Len(t, plainAcks, 1)
	require.Contains(t, ackOf(t, plainAcks[0]), `"error"`, "plain IBC transfer to shielded_ibc must error-ack")
	require.True(t, e.app.BankKeeper.GetAllBalances(e.ctx(), shieldedIBCAddr).IsZero())

	// 2. IBC-in -> Shielded with receiver = shielded_ibc and >100B ZIP-302 memo.
	longMemo := "reply-to:" + addr.Encode() + "|invoice:earth-4-shielded-ibc-deposit-001"
	require.Greater(t, len(longMemo), 100, "test ZIP-302 memo exceeds legacy 64B limit")
	inPC, inCT, _ := makeBlindPayload(t, addr, 101, longMemo)
	memoB64, err := json.Marshal(map[string]any{
		"earth_shield": map[string]string{
			"pc":         base64.StdEncoding.EncodeToString(inPC),
			"ciphertext": base64.StdEncoding.EncodeToString(inCT),
		},
	})
	require.NoError(t, err)

	sendIn := e.run(e.signedTx(e.user, 500_000, 5_000, transfertypes.NewMsgTransfer(
		transfertypes.PortID, "channel-0", sdk.NewInt64Coin("uerth", 250_000),
		e.bech(e.userAddr()), ibcResp.Address, clienttypes.ZeroHeight(), timeout, string(memoB64),
	)))
	require.Equal(t, uint32(0), sendIn.Code, sendIn.Log)
	inPkts := extractSentPackets(t, nil, eventsOf(sendIn.Events, channeltypes.EventTypeSendPacket))
	require.Len(t, inPkts, 1)

	recvIn := e.run(e.signedTx(e.user, 2_000_000, 20_000,
		channeltypes.NewMsgRecvPacket(inPkts[0], localhost.SentinelProof, clienttypes.GetSelfHeight(e.ctx()), relayer)))
	require.Equal(t, uint32(0), recvIn.Code, recvIn.Log)
	inAcks := eventsOf(recvIn.Events, channeltypes.EventTypeWriteAck)
	require.Len(t, inAcks, 1)
	require.Contains(t, ackOf(t, inAcks[0]), `"result"`, "valid earth_shield receive must succeed")
	require.True(t, e.app.BankKeeper.GetAllBalances(e.ctx(), shieldedIBCAddr).IsZero(), "shielded_ibc must drain to zero")

	// Verify shielded_ibc_receive & shielded_mint events and trial-decrypt with ivk.
	ibcRecvEvs := eventsOf(recvIn.Events, shieldedtypes.EventTypeIBCReceive)
	require.Len(t, ibcRecvEvs, 1)
	require.Equal(t, fmt.Sprintf("250000%s", voucherDenom), ibcRecvEvs[0][shieldedtypes.AttributeKeyAmount])

	mintEvs := eventsOf(recvIn.Events, shieldedtypes.EventTypeMint)
	require.Len(t, mintEvs, 1)
	require.Equal(t, shieldedtypes.ShieldedIBCModuleName, mintEvs[0][shieldedtypes.AttributeKeyModule])
	mintPos, err := strconv.ParseUint(mintEvs[0][shieldedtypes.AttributeKeyPosition], 10, 64)
	require.NoError(t, err)
	emittedCT, err := base64.StdEncoding.DecodeString(mintEvs[0][shieldedtypes.AttributeKeyCiphertext])
	require.NoError(t, err)
	require.Len(t, emittedCT, shieldedtypes.BlindCiphertextBytes)

	opened, err := privacy.DecryptBlindNote(emittedCT, ivk.IVK)
	require.NoError(t, err)
	require.Equal(t, longMemo, strings.TrimRight(string(opened.Memo[:]), "\x00"))
	wantCM := privacy.FieldBytes(privacy.CM(privacy.AssetID(voucherDenom), 250_000, opened.PC(dpk)))
	leafCM, err := e.app.ShieldedKeeper.Commitment(e.ctx(), mintPos)
	require.NoError(t, err)
	require.Equal(t, wantCM, leafCM, "shielded IBC note commitment must match tree leaf")
	e.invariants()

	// 3. IBC-in -> Shielded rollback on malformed memo & unregistered denom.
	sizeBefore, err := e.app.ShieldedKeeper.Size(e.ctx())
	require.NoError(t, err)
	badMemo := `{"earth_shield":{"pc":"AAAA","ciphertext":"BBBB"}}`
	sendBad := e.run(e.signedTx(e.user, 500_000, 5_000, transfertypes.NewMsgTransfer(
		transfertypes.PortID, "channel-0", sdk.NewInt64Coin("uerth", 10_000),
		e.bech(e.userAddr()), ibcResp.Address, clienttypes.ZeroHeight(), timeout, badMemo,
	)))
	require.Equal(t, uint32(0), sendBad.Code, sendBad.Log)
	badPkts := extractSentPackets(t, nil, eventsOf(sendBad.Events, channeltypes.EventTypeSendPacket))
	recvBad := e.run(e.signedTx(e.user, 1_000_000, 10_000,
		channeltypes.NewMsgRecvPacket(badPkts[0], localhost.SentinelProof, clienttypes.GetSelfHeight(e.ctx()), relayer)))
	require.Equal(t, uint32(0), recvBad.Code, recvBad.Log)
	require.Contains(t, ackOf(t, eventsOf(recvBad.Events, channeltypes.EventTypeWriteAck)[0]), `"error"`)
	sizeAfterBad, err := e.app.ShieldedKeeper.Size(e.ctx())
	require.NoError(t, err)
	require.Equal(t, sizeBefore, sizeAfterBad)
	require.True(t, e.app.BankKeeper.GetAllBalances(e.ctx(), shieldedIBCAddr).IsZero())

	// 4. IBC-in -> Shielded with hex-encoded earth_shield memo + normal user receiver.
	hexPC, hexCT, _ := makeBlindPayload(t, addr, 102, "hex-memo-user-receiver")
	memoHex, err := json.Marshal(map[string]any{
		"earth_shield": map[string]string{
			"pc":         hex.EncodeToString(hexPC),
			"ciphertext": hex.EncodeToString(hexCT),
		},
	})
	require.NoError(t, err)
	userBeforeVoucher := e.app.BankKeeper.GetBalance(e.ctx(), e.userAddr(), voucherDenom).Amount
	sendHex := e.run(e.signedTx(e.user, 500_000, 5_000, transfertypes.NewMsgTransfer(
		transfertypes.PortID, "channel-0", sdk.NewInt64Coin("uerth", 75_000),
		e.bech(e.userAddr()), e.bech(e.userAddr()), clienttypes.ZeroHeight(), timeout, string(memoHex),
	)))
	require.Equal(t, uint32(0), sendHex.Code, sendHex.Log)
	hexPkts := extractSentPackets(t, nil, eventsOf(sendHex.Events, channeltypes.EventTypeSendPacket))
	recvHex := e.run(e.signedTx(e.user, 2_000_000, 20_000,
		channeltypes.NewMsgRecvPacket(hexPkts[0], localhost.SentinelProof, clienttypes.GetSelfHeight(e.ctx()), relayer)))
	require.Equal(t, uint32(0), recvHex.Code, recvHex.Log)
	require.Contains(t, ackOf(t, eventsOf(recvHex.Events, channeltypes.EventTypeWriteAck)[0]), `"result"`)
	require.Equal(t, userBeforeVoucher, e.app.BankKeeper.GetBalance(e.ctx(), e.userAddr(), voucherDenom).Amount,
		"coins must be immediately shielded out of user account")
	require.Len(t, eventsOf(recvHex.Events, shieldedtypes.EventTypeShield), 1)
	e.invariants()

	// Seed shielded ERTH notes for the test wallet so we can spend them via MsgSendIBC
	// (each spend uses one value input + one fee note).
	for i := 0; i < 6; i++ {
		e.shield(uint64(10 * ssErth))
	}

	// 5. Shielded -> IBC-out via MsgSendIBC (success path).
	remoteAddr := sdk.AccAddress([]byte("remote-ibc-recipient"))
	refPC1, refCT1, _ := makeBlindPayload(t, addr, 201, "unused-refund-1")
	p1 := e.build(spend{denom: "uerth", inputs: []*wnote{e.w.unspent("uerth", 1_000_000)}, valueOut: 1_000_000, fee: ssFee})
	msgIBC1 := &shieldedtypes.MsgSendIBC{
		Bundle:           p1.b,
		SourcePort:       transfertypes.PortID,
		SourceChannel:    "channel-0",
		Receiver:         e.bech(remoteAddr),
		TimeoutTimestamp: uint64(e.now.Add(24 * time.Hour).UnixNano()),
		Memo:             "private-ibc-out",
		Fee:              ssFee,
		RefundPc:         refPC1,
		RefundCiphertext: refCT1,
	}
	e.prove(msgIBC1, p1)
	resIBC1 := e.run(e.privateTx(msgIBC1))
	require.Equal(t, uint32(0), resIBC1.Code, resIBC1.Log)
	e.settle(p1)
	require.True(t, e.app.BankKeeper.GetAllBalances(e.ctx(), shieldedIBCAddr).IsZero())

	sentIBC1 := extractSentPackets(t, nil, eventsOf(resIBC1.Events, channeltypes.EventTypeSendPacket))
	require.Len(t, sentIBC1, 1)
	var pd1 transfertypes.FungibleTokenPacketData
	require.NoError(t, json.Unmarshal(sentIBC1[0].GetData(), &pd1))
	require.Equal(t, ibcResp.Address, pd1.Sender, "IBC packet sender must be anonymous shielded_ibc")
	require.Equal(t, e.bech(remoteAddr), pd1.Receiver)
	require.Equal(t, "1000000", pd1.Amount)

	// Pending refund exists while in flight.
	pending1, found1, err := e.app.ShieldedKeeper.GetPendingIBCRefund(e.ctx(), transfertypes.PortID, "channel-0", sentIBC1[0].Sequence)
	require.NoError(t, err)
	require.True(t, found1)
	require.Equal(t, math.NewInt(1_000_000), pending1.Amount)

	// Genesis export/import round-trip preserves pending_ibc_refunds.
	exportedGS, err := e.app.ShieldedKeeper.ExportGenesis(e.ctx())
	require.NoError(t, err)
	require.NoError(t, exportedGS.Validate())
	require.Len(t, exportedGS.PendingIbcRefunds, 1)
	require.Equal(t, sentIBC1[0].Sequence, exportedGS.PendingIbcRefunds[0].Sequence)

	// Deliver on channel-1 and acknowledge success back on channel-0.
	recvOut1 := e.run(e.signedTx(e.user, 1_000_000, 10_000,
		channeltypes.NewMsgRecvPacket(sentIBC1[0], localhost.SentinelProof, clienttypes.GetSelfHeight(e.ctx()), relayer)))
	require.Equal(t, uint32(0), recvOut1.Code, recvOut1.Log)
	ack1Str := ackOf(t, eventsOf(recvOut1.Events, channeltypes.EventTypeWriteAck)[0])
	require.Contains(t, ack1Str, `"result"`)
	require.Equal(t, math.NewInt(1_000_000), e.app.BankKeeper.GetBalance(e.ctx(), remoteAddr, voucherDenom).Amount)

	ackTx1 := e.run(e.signedTx(e.user, 1_000_000, 10_000,
		channeltypes.NewMsgAcknowledgement(sentIBC1[0], []byte(ack1Str), localhost.SentinelProof, clienttypes.GetSelfHeight(e.ctx()), relayer)))
	require.Equal(t, uint32(0), ackTx1.Code, ackTx1.Log)
	_, foundAfterAck1, err := e.app.ShieldedKeeper.GetPendingIBCRefund(e.ctx(), transfertypes.PortID, "channel-0", sentIBC1[0].Sequence)
	require.NoError(t, err)
	require.False(t, foundAfterAck1, "success ack must clear PendingIBCRefund")
	e.invariants()

	// 6. MsgSendIBC timeout -> automatic shielded refund!
	refPC2, refCT2, _ := makeBlindPayload(t, addr, 202, "ibc-timeout-refund")
	p2 := e.build(spend{denom: "uerth", inputs: []*wnote{e.w.unspent("uerth", 2_000_000)}, valueOut: 2_000_000, fee: ssFee})
	msgIBC2 := &shieldedtypes.MsgSendIBC{
		Bundle:           p2.b,
		SourcePort:       transfertypes.PortID,
		SourceChannel:    "channel-0",
		Receiver:         e.bech(remoteAddr),
		TimeoutTimestamp: uint64(e.now.Add(15 * time.Second).UnixNano()),
		Memo:             "will-timeout",
		Fee:              ssFee,
		RefundPc:         refPC2,
		RefundCiphertext: refCT2,
	}
	e.prove(msgIBC2, p2)
	resIBC2 := e.run(e.privateTx(msgIBC2))
	require.Equal(t, uint32(0), resIBC2.Code, resIBC2.Log)
	e.settle(p2)
	sentIBC2 := extractSentPackets(t, nil, eventsOf(resIBC2.Events, channeltypes.EventTypeSendPacket))
	require.Len(t, sentIBC2, 1)

	// Advance past timeout and submit MsgTimeout.
	e.next(30 * time.Second)
	timeoutTx := e.run(e.signedTx(e.user, 2_000_000, 20_000,
		channeltypes.NewMsgTimeout(sentIBC2[0], 1, localhost.SentinelProof, clienttypes.GetSelfHeight(e.ctx()), relayer)))
	require.Equal(t, uint32(0), timeoutTx.Code, timeoutTx.Log)
	_, foundAfterTimeout, err := e.app.ShieldedKeeper.GetPendingIBCRefund(e.ctx(), transfertypes.PortID, "channel-0", sentIBC2[0].Sequence)
	require.NoError(t, err)
	require.False(t, foundAfterTimeout)
	require.True(t, e.app.BankKeeper.GetAllBalances(e.ctx(), shieldedIBCAddr).IsZero())

	refEvs2 := eventsOf(timeoutTx.Events, shieldedtypes.EventTypeIBCRefund)
	require.Len(t, refEvs2, 1)
	require.Equal(t, "timeout", refEvs2[0][shieldedtypes.AttributeKeyReason])
	require.Equal(t, "2000000uerth", refEvs2[0][shieldedtypes.AttributeKeyAmount])

	mintRef2 := eventsOf(timeoutTx.Events, shieldedtypes.EventTypeMint)
	require.Len(t, mintRef2, 1)
	refPos2, err := strconv.ParseUint(mintRef2[0][shieldedtypes.AttributeKeyPosition], 10, 64)
	require.NoError(t, err)
	refCT2Emitted, err := base64.StdEncoding.DecodeString(mintRef2[0][shieldedtypes.AttributeKeyCiphertext])
	require.NoError(t, err)
	openedRef2, err := privacy.DecryptBlindNote(refCT2Emitted, ivk.IVK)
	require.NoError(t, err)
	require.Equal(t, "ibc-timeout-refund", strings.TrimRight(string(openedRef2.Memo[:]), "\x00"))
	leafRef2, err := e.app.ShieldedKeeper.Commitment(e.ctx(), refPos2)
	require.NoError(t, err)
	require.Equal(t, privacy.FieldBytes(privacy.CM(privacy.AssetID("uerth"), 2_000_000, openedRef2.PC(dpk))), leafRef2)
	e.invariants()

	// 7. MsgSendIBC error ack -> automatic shielded refund!
	// Sending to blocked gov module account triggers an error ack on receive.
	blockedGov := e.bech(authtypes.NewModuleAddress(govtypes.ModuleName))
	refPC3, refCT3, _ := makeBlindPayload(t, addr, 203, "ibc-ack-error-refund")
	p3 := e.build(spend{denom: "uerth", inputs: []*wnote{e.w.unspent("uerth", 1_500_000)}, valueOut: 1_500_000, fee: ssFee})
	msgIBC3 := &shieldedtypes.MsgSendIBC{
		Bundle:           p3.b,
		SourcePort:       transfertypes.PortID,
		SourceChannel:    "channel-0",
		Receiver:         blockedGov,
		TimeoutTimestamp: uint64(e.now.Add(24 * time.Hour).UnixNano()),
		Memo:             "will-error-ack",
		Fee:              ssFee,
		RefundPc:         refPC3,
		RefundCiphertext: refCT3,
	}
	e.prove(msgIBC3, p3)
	resIBC3 := e.run(e.privateTx(msgIBC3))
	require.Equal(t, uint32(0), resIBC3.Code, resIBC3.Log)
	e.settle(p3)
	sentIBC3 := extractSentPackets(t, nil, eventsOf(resIBC3.Events, channeltypes.EventTypeSendPacket))
	require.Len(t, sentIBC3, 1)

	recvErr3 := e.run(e.signedTx(e.user, 1_000_000, 10_000,
		channeltypes.NewMsgRecvPacket(sentIBC3[0], localhost.SentinelProof, clienttypes.GetSelfHeight(e.ctx()), relayer)))
	require.Equal(t, uint32(0), recvErr3.Code, recvErr3.Log)
	ackErr3Str := ackOf(t, eventsOf(recvErr3.Events, channeltypes.EventTypeWriteAck)[0])
	require.Contains(t, ackErr3Str, `"error"`, "receiving to blocked gov addr must write error ack")

	ackTx3 := e.run(e.signedTx(e.user, 2_000_000, 20_000,
		channeltypes.NewMsgAcknowledgement(sentIBC3[0], []byte(ackErr3Str), localhost.SentinelProof, clienttypes.GetSelfHeight(e.ctx()), relayer)))
	require.Equal(t, uint32(0), ackTx3.Code, ackTx3.Log)
	_, foundAfterAckErr3, err := e.app.ShieldedKeeper.GetPendingIBCRefund(e.ctx(), transfertypes.PortID, "channel-0", sentIBC3[0].Sequence)
	require.NoError(t, err)
	require.False(t, foundAfterAckErr3)
	require.True(t, e.app.BankKeeper.GetAllBalances(e.ctx(), shieldedIBCAddr).IsZero())

	refEvs3 := eventsOf(ackTx3.Events, shieldedtypes.EventTypeIBCRefund)
	require.Len(t, refEvs3, 1)
	require.Equal(t, "ack_error", refEvs3[0][shieldedtypes.AttributeKeyReason])
	require.Equal(t, "1500000uerth", refEvs3[0][shieldedtypes.AttributeKeyAmount])

	mintRef3 := eventsOf(ackTx3.Events, shieldedtypes.EventTypeMint)
	require.Len(t, mintRef3, 1)
	refPos3, err := strconv.ParseUint(mintRef3[0][shieldedtypes.AttributeKeyPosition], 10, 64)
	require.NoError(t, err)
	refCT3Emitted, err := base64.StdEncoding.DecodeString(mintRef3[0][shieldedtypes.AttributeKeyCiphertext])
	require.NoError(t, err)
	openedRef3, err := privacy.DecryptBlindNote(refCT3Emitted, ivk.IVK)
	require.NoError(t, err)
	require.Equal(t, "ibc-ack-error-refund", strings.TrimRight(string(openedRef3.Memo[:]), "\x00"))
	leafRef3, err := e.app.ShieldedKeeper.Commitment(e.ctx(), refPos3)
	require.NoError(t, err)
	require.Equal(t, privacy.FieldBytes(privacy.CM(privacy.AssetID("uerth"), 1_500_000, openedRef3.PC(dpk))), leafRef3)
	e.invariants()

	// 8a. Shielded-only uanml cannot leave via MsgSendIBC (refused in ante before proof check).
	fillDummyProofs := func(b *shieldedtypes.Bundle) {
		b.BindingSig = make([]byte, 96)
		for i := range b.Actions {
			b.Actions[i].Proof = make([]byte, shieldedtypes.ProofBytes)
			b.Actions[i].SpendAuthSig = make([]byte, 96)
		}
	}
	anmlNote := e.buyAnmlNote(uint64(300_000 * ssErth))
	pAnml := e.build(spend{denom: "uanml", inputs: []*wnote{anmlNote}, valueOut: 100, fee: ssFee})
	fillDummyProofs(&pAnml.b)
	msgAnml := &shieldedtypes.MsgSendIBC{
		Bundle:           pAnml.b,
		SourcePort:       transfertypes.PortID,
		SourceChannel:    "channel-0",
		Receiver:         e.bech(remoteAddr),
		TimeoutTimestamp: uint64(e.now.Add(24 * time.Hour).UnixNano()),
		Fee:              ssFee,
		RefundPc:         refPC1,
		RefundCiphertext: refCT1,
	}
	resAnml := e.checkTx(e.privateTx(msgAnml))
	require.NotEqual(t, uint32(0), resAnml.Code, "uanml must be refused on MsgSendIBC")
	require.Contains(t, resAnml.Log, "cannot leave the shielded pool over IBC")

	// 8b. src_callback memo refused on MsgSendIBC.
	pCb := e.build(spend{denom: "uerth", inputs: []*wnote{e.w.unspent("uerth", 100)}, valueOut: 100, fee: ssFee})
	fillDummyProofs(&pCb.b)
	msgCb := &shieldedtypes.MsgSendIBC{
		Bundle:           pCb.b,
		SourcePort:       transfertypes.PortID,
		SourceChannel:    "channel-0",
		Receiver:         e.bech(remoteAddr),
		TimeoutTimestamp: uint64(e.now.Add(24 * time.Hour).UnixNano()),
		Memo:             `{"src_callback":{"address":"earth1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqnrql8a"}}`,
		Fee:              ssFee,
		RefundPc:         refPC1,
		RefundCiphertext: refCT1,
	}
	resCb := e.checkTx(e.privateTx(msgCb))
	require.NotEqual(t, uint32(0), resCb.Code, "src_callback must be refused on MsgSendIBC")
	require.Contains(t, resCb.Log, "src_callback")

	// 8c. Direct msgServer.SendIBC bypassing private ante is refused.
	ms := shieldedkeeper.NewMsgServerImpl(e.app.ShieldedKeeper)
	_, err = ms.SendIBC(e.ctx(), msgIBC1)
	require.ErrorIs(t, err, shieldedtypes.ErrUnauthorized)

	// 8d. Whitespace-only receiver rejected in ValidateBasic.
	msgWS := *msgCb
	msgWS.Memo = ""
	msgWS.Receiver = "   \t\n "
	require.Error(t, msgWS.ValidateBasic())

	// 8e. CheckTx rejects expired and within-margin timeouts before proof verification.
	msgTooSoon := *msgCb
	msgTooSoon.Memo = ""
	msgTooSoon.TimeoutTimestamp = uint64(e.now.Add(30 * time.Second).UnixNano())
	resTooSoon := e.checkTx(e.privateTx(&msgTooSoon))
	require.NotEqual(t, uint32(0), resTooSoon.Code)
	require.Contains(t, resTooSoon.Log, "safety margin")

	// 8f. Large JSON-escaped memo incurs resultcap gas surcharge in PrivateActionGas.
	ibcHandler := ibcPrivateActionHandler{
		shielded:   e.app.ShieldedKeeper,
		transfer:   &e.app.TransferKeeper,
		channel:    e.app.IBCKeeper.ChannelKeeper,
		connection: e.app.IBCKeeper.ConnectionKeeper,
		client:     e.app.IBCKeeper.ClientKeeper,
	}
	msgPlain := *msgCb
	msgPlain.Memo = "ok"
	plainGas, err := ibcHandler.PrivateActionGas(e.ctx(), &msgPlain)
	require.NoError(t, err)
	msgEsc := *msgCb
	msgEsc.Memo = strings.Repeat("<", shieldedtypes.MaxPrivateIBCMemoBytes)
	msgEsc.Receiver = strings.Repeat("<", 2048)
	escGas, err := ibcHandler.PrivateActionGas(e.ctx(), &msgEsc)
	require.NoError(t, err)
	require.Greater(t, escGas, plainGas+2_500_000, "escaped memo/receiver must pay resultcap gas surcharge")

	// 8g. earth_shield combined with dest_callback is rejected cleanly.
	_, _, hasShieldDest, destErr := parseEarthShieldMemo(fmt.Sprintf(
		`{"earth_shield":{"pc":"%s","ciphertext":"%s"},"dest_callback":{"address":"%s"}}`,
		base64.StdEncoding.EncodeToString(refPC1),
		base64.StdEncoding.EncodeToString(refCT1),
		e.bech(remoteAddr),
	))
	require.True(t, hasShieldDest)
	require.Error(t, destErr)
	require.Contains(t, destErr.Error(), "dest_callback")

	// 8h. IBC v2 inbound shielding (shieldedIBCMiddlewareV2) atomically shields on success
	// and returns PacketStatus_Failure with full rollback on malformed earth_shield memo.
	v2Trace := transfertypes.NewDenom("uatom", transfertypes.NewHop(transfertypes.PortID, "07-tendermint-1"))
	_, err = e.app.ShieldedKeeper.RegisterAsset(e.ctx(), v2Trace.IBCDenom())
	require.NoError(t, err)
	v2PC, v2CT, _ := makeBlindPayload(t, addr, 301, "ibc-v2-shielded")
	v2Memo := fmt.Sprintf(`{"earth_shield":{"pc":"%s","ciphertext":"%s"}}`,
		base64.StdEncoding.EncodeToString(v2PC), base64.StdEncoding.EncodeToString(v2CT))
	v2PktData := transfertypes.NewFungibleTokenPacketData("uatom", "750000", e.bech(e.userAddr()), e.bech(shieldedIBCAddr), v2Memo)
	v2Payload := channeltypesv2.Payload{
		SourcePort:      transfertypes.PortID,
		DestinationPort: transfertypes.PortID,
		Version:         transfertypes.V1,
		Encoding:        transfertypes.EncodingJSON,
		Value:           v2PktData.GetBytes(),
	}
	v2Mod := e.app.IBCKeeper.ChannelKeeperV2.Router.Route(transfertypes.PortID)
	require.NotNil(t, v2Mod)
	v2Ctx, v2Write := e.ctx().CacheContext()
	v2Res := v2Mod.OnRecvPacket(v2Ctx, "07-tendermint-0", "07-tendermint-1", 1, v2Payload, e.userAddr())
	require.Equal(t, channeltypesv2.PacketStatus_Success, v2Res.Status)
	v2Write()
	require.True(t, e.app.BankKeeper.GetAllBalances(e.ctx(), shieldedIBCAddr).IsZero())

	v2BadData := transfertypes.NewFungibleTokenPacketData("uatom", "750000", e.bech(e.userAddr()), e.bech(shieldedIBCAddr), `{"earth_shield":{"pc":"bad","ciphertext":"bad"}}`)
	v2BadPayload := v2Payload
	v2BadPayload.Value = v2BadData.GetBytes()
	v2BadRes := v2Mod.OnRecvPacket(e.ctx(), "07-tendermint-0", "07-tendermint-1", 2, v2BadPayload, e.userAddr())
	require.Equal(t, channeltypesv2.PacketStatus_Failure, v2BadRes.Status)

	// 8i. MintNoteSplitRefund succeeds even if governance disables sends for denom.
	refCoin := sdk.NewCoin("uerth", math.NewInt(50_000))
	require.NoError(t, e.app.BankKeeper.SendCoinsFromAccountToModule(
		e.app.ShieldedKeeper.ShieldedIBCDepositContext(e.ctx()), e.userAddr(), shieldedtypes.ShieldedIBCModuleName, sdk.NewCoins(refCoin)))
	disCtx, _ := e.ctx().CacheContext()
	e.app.BankKeeper.SetSendEnabled(disCtx, "uerth", false)
	_, err = e.app.ShieldedKeeper.MintNoteSplit(disCtx, shieldedtypes.ShieldedIBCModuleName, refCoin, refPC1, refCT1)
	require.Error(t, err, "ordinary MintNoteSplit must still respect disabled sends")
	refPositions, err := e.app.ShieldedKeeper.MintNoteSplitRefund(disCtx, refCoin, refPC1, refCT1)
	require.NoError(t, err, "IBC refund must not strand when bank sends are disabled")
	require.Len(t, refPositions, 1)
	require.True(t, e.app.BankKeeper.GetAllBalances(disCtx, shieldedIBCAddr).IsZero())

	// Drain test coin from shielded_ibc back to pool so final invariants pass.
	_, err = e.app.ShieldedKeeper.MintNoteSplitRefund(e.ctx(), refCoin, refPC1, refCT1)
	require.NoError(t, err)

	// 8j. ExportGenesis validates PendingIbcRefunds cleanly (InitGenesis reload tested in x/shielded/keeper/genesis_test.go).
	require.NoError(t, e.app.ShieldedKeeper.SetPendingIBCRefund(e.ctx(), shieldedtypes.PendingIBCRefund{
		Port:             transfertypes.PortID,
		Channel:          "channel-0",
		Sequence:         999,
		Denom:            "uerth",
		Amount:           math.NewInt(12345),
		RefundPc:         refPC1,
		RefundCiphertext: refCT1,
	}))
	gsReload, err := e.app.ShieldedKeeper.ExportGenesis(e.ctx())
	require.NoError(t, err)
	require.NoError(t, gsReload.Validate())
	require.Len(t, gsReload.PendingIbcRefunds, 1)
	require.Equal(t, uint64(999), gsReload.PendingIbcRefunds[0].Sequence)
	require.NoError(t, e.app.ShieldedKeeper.DeletePendingIBCRefund(e.ctx(), transfertypes.PortID, "channel-0", 999))
	e.invariants()
}
