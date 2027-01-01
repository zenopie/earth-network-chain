package privacy

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	gfr "github.com/consensys/gnark-crypto/ecc/grumpkin/fr"
)

// Golden inputs: every byte fixed, so every wallet, backend, and web app can
// pin against the same deterministic Orchard-style diversified address,
// viewing key, ciphertext, and earth.sign.v2 signature.
func goldenWallet() (msgSK gfr.Element, fvk FullViewingKey, ivk IncomingViewingKey, ovk [32]byte, addr ShieldedAddress, n NotePlaintext) {
	ak := Mul(GSpend, ScalarU64(42))
	nk := U64(7)
	_, rivk := DeriveNonZeroIVK(OwnerPK(func() fr.Element { x, _ := XY(ak); return x }(), func() fr.Element { _, y := XY(ak); return y }(), nk), U64(99))
	msgSK = ScalarU64(1337)
	msgPK, err := MsgAuthKey(msgSK)
	if err != nil {
		panic(err)
	}
	fvk = FullViewingKey{AK: ak, NK: nk, RIVK: rivk, MsgPK: msgPK}
	ivk, err = fvk.Incoming()
	if err != nil {
		panic(err)
	}
	ovk, err = fvk.OVK()
	if err != nil {
		panic(err)
	}
	addr, err = fvk.ReceiveAddress(0)
	if err != nil {
		panic(err)
	}
	var rseed [32]byte
	for i := range rseed {
		rseed[i] = byte(0x40 + i)
	}
	n = NotePlaintext{
		Diversifier: addr.Diversifier,
		AssetID:     AssetID("uerth"),
		Value:       1_234_567,
		Rho:         U64(11),
		Rseed:       rseed,
	}
	copy(n.Memo[:], "golden memo")
	return
}

func TestPointCompressionRoundTripAndRefusals(t *testing.T) {
	// Test both canonical (y <= (r-1)/2) and negated (y > (r-1)/2) points.
	for _, p := range []Point{GSpend, Neg(GSpend), GStake, Neg(GStake), GMsg, Neg(GMsg), Mul(GSpend, ScalarU64(1234567)), Neg(Mul(GSpend, ScalarU64(1234567)))} {
		c, err := CompressPoint(p)
		if err != nil {
			t.Fatalf("CompressPoint failed: %v", err)
		}
		got, err := DecompressPoint(c[:])
		if err != nil || !got.Equal(&p) {
			t.Fatalf("DecompressPoint mismatch: err=%v", err)
		}
		// Bit 255 reflects non-canonical y; bit 254 is always 0.
		if (c[0] & 0x40) != 0 {
			t.Fatalf("bit 254 set on compressed point: %x", c)
		}
		if ((c[0] & 0x80) != 0) != !Canonical(p) {
			t.Fatalf("sign bit mismatch: c[0]=%02x canonical=%v", c[0], Canonical(p))
		}
	}
	// Infinity refused.
	if _, err := CompressPoint(Point{}); err == nil {
		t.Fatal("infinity compressed")
	}
	// Bit 254 set refused.
	valid, _ := CompressPoint(GSpend)
	bad254 := valid
	bad254[0] |= 0x40
	if _, err := DecompressPoint(bad254[:]); err == nil {
		t.Fatal("bit 254 set accepted")
	}
	// Non-canonical x >= r refused.
	mod := fr.Modulus().FillBytes(make([]byte, 32))
	if _, err := DecompressPoint(mod); err == nil {
		t.Fatal("x == r accepted")
	}
	modNeg := append([]byte{}, mod...)
	modNeg[0] |= 0x80
	if _, err := DecompressPoint(modNeg); err == nil {
		t.Fatal("x == r with sign bit accepted")
	}
	// Wrong length refused.
	if _, err := DecompressPoint(valid[:31]); err == nil {
		t.Fatal("short compressed point accepted")
	}
	// Off-curve x refused (x = 0 => rhs = -17; find an x with Legendre != 1).
	for x := uint64(0); x < 100; x++ {
		var xb [32]byte
		xb[31] = byte(x)
		if _, err := DecompressPoint(xb[:]); err == nil {
			continue
		}
		// Found at least one rejected x; good.
		return
	}
	t.Fatal("no off-curve x rejected in 0..99")
}

func TestDiversifiedAddressUnlinkabilityAndFormat(t *testing.T) {
	_, fvk, ivk, _, addr0, _ := goldenWallet()
	s := addr0.Encode()
	if !strings.HasPrefix(s, "erthz1") || len(s) != 134 {
		t.Fatalf("unexpected erthz1 shape: len=%d %s", len(s), s)
	}
	for _, in := range []string{s, strings.ToUpper(s)} {
		got, err := DecodeShieldedAddress(in)
		if err != nil || got != addr0 {
			t.Fatalf("round trip %q: %v", in, err)
		}
	}
	// Distinct diversifiers for the same wallet share zero bytes in d, pk_d, or auth_d
	// and all pass O(1) OwnsAddress under ivk.
	hAddr, err := fvk.HandleAddress(0)
	if err != nil {
		t.Fatal(err)
	}
	r1Addr, err := fvk.ReceiveAddress(1)
	if err != nil {
		t.Fatal(err)
	}
	oAddr0, err := fvk.OriginAddress("https://zoocasino.example", 0)
	if err != nil {
		t.Fatal(err)
	}
	oAddr1, err := fvk.OriginAddress("https://zoocasino.example", 1)
	if err != nil {
		t.Fatal(err)
	}
	all := []ShieldedAddress{addr0, hAddr, r1Addr, oAddr0, oAddr1}
	for i := range all {
		if !ivk.OwnsAddress(all[i]) {
			t.Fatalf("ivk does not recognize own address %d", i)
		}
		for j := i + 1; j < len(all); j++ {
			if all[i].Diversifier == all[j].Diversifier || all[i].PkD == all[j].PkD || all[i].AuthD == all[j].AuthD {
				t.Fatalf("addresses %d and %d collided", i, j)
			}
		}
	}
	// Splicing auth_d from one address onto another is rejected by OwnsAddress.
	spliced := addr0
	spliced.AuthD = hAddr.AuthD
	if ivk.OwnsAddress(spliced) {
		t.Fatal("ivk accepted address with spliced auth_d")
	}
	// Another wallet's IVK rejects all of them.
	otherMsgPK, _ := MsgAuthKey(ScalarU64(9999))
	otherIVK := IncomingViewingKey{IVK: U64(12345), MsgPK: otherMsgPK}
	for i, a := range all {
		if otherIVK.OwnsAddress(a) {
			t.Fatalf("foreign ivk accepted address %d", i)
		}
	}
}

func TestShieldedAddressRefusals(t *testing.T) {
	_, _, _, _, owner, _ := goldenWallet()
	s := owner.Encode()
	flip := []byte(s)
	flip[20] = map[bool]byte{true: 'q', false: 'p'}[flip[20] != 'q']
	mixed := s[:10] + strings.ToUpper(s[10:])
	payload := owner.Payload()
	// BIP-173 bech32 checksum instead of bech32m: refused.
	data, _ := convertBits(payload, 8, 5, true)
	values := append(bech32HRPExpand(AddressHRP), data...)
	mod := bech32Polymod(append(values, 0, 0, 0, 0, 0, 0)) ^ 1
	var b strings.Builder
	b.WriteString(AddressHRP + "1")
	for _, d := range data {
		b.WriteByte(bech32Charset[d])
	}
	for i := 0; i < 6; i++ {
		b.WriteByte(bech32Charset[(mod>>(5*(5-i)))&31])
	}
	enc := func(hrp string, p []byte) string {
		d, _ := convertBits(p, 8, 5, true)
		return bech32mEncode(hrp, d)
	}
	legacyV1 := append([]byte{0x01}, make([]byte, 64)...)
	badVer := append([]byte{0x03}, payload[1:]...)
	badPkD := append([]byte{}, payload...)
	badPkD[12] |= 0x40 // invalid bit 254
	badAuthD := append([]byte{}, payload...)
	badAuthD[44] |= 0x40 // invalid bit 254
	for name, bad := range map[string]string{
		"checksum":    string(flip),
		"mixed case":  mixed,
		"bech32 (v0)": b.String(),
		"transparent": enc("earth", payload),
		"legacy v1":   enc(AddressHRP, legacyV1),
		"version 3":   enc(AddressHRP, badVer),
		"short 44B":   enc(AddressHRP, payload[:44]),
		"short 75B":   enc(AddressHRP, payload[:75]),
		"bad pk_d":    enc(AddressHRP, badPkD),
		"bad auth_d":  enc(AddressHRP, badAuthD),
	} {
		if _, err := DecodeShieldedAddress(bad); err == nil {
			t.Errorf("%s: accepted %q", name, bad)
		}
	}
}

// BIP-350's own vectors, for the checksum.
func TestBech32mBIP350Vectors(t *testing.T) {
	for _, s := range []string{
		"A1LQFN3A", "a1lqfn3a",
		"an83characterlonghumanreadablepartthatcontainsthetheexcludedcharactersbioandnumber11sg7hg6",
		"abcdef1l7aum6echk45nj3s0wdvt2fg8x9yrzpqzd3ryx",
		"split1checkupstagehandshakeupstreamerranterredcaperredlc445v",
		"?1v759aa",
	} {
		if _, _, err := bech32mDecode(s); err != nil {
			t.Errorf("valid %q: %v", s, err)
		}
	}
	for _, s := range []string{
		"qyrz8wqd2c9m", "1qyrz8wqd2c9m", "y1b0jsk6g", "lt1igcx5c0", "in1muywd", "mm1crxm3i",
		"au1s5cgom", "M1VUXWEZ", "16plkw9", "1p2gdwpf",
		"a12uel5l", "abcdef1qpzry9x8gf2tvdw0s3jn54khce6mua7lmqqqxw",
	} {
		if _, _, err := bech32mDecode(s); err == nil {
			t.Errorf("invalid %q accepted", s)
		}
	}
}

func TestNoteCiphertextAndZIP212OracleDefense(t *testing.T) {
	_, fvk, ivk, _, addr, n := goldenWallet()
	dpk, err := addr.DiversifiedOwnerPK()
	if err != nil {
		t.Fatal(err)
	}
	cm := n.CM(dpk)
	ct, err := EncryptNote(n, cm, addr)
	if err != nil {
		t.Fatal(err)
	}
	if len(ct) != NoteCiphertextBytes || NoteCiphertextBytes != 676 {
		t.Fatalf("ciphertext is %d bytes, want 676", len(ct))
	}
	got, err := DecryptNote(ct, cm, ivk.IVK)
	if err != nil || got != n {
		t.Fatalf("decrypt: %v", err)
	}

	// Wrong ivk; wrong cm; tampered; truncated; invalid recipient pk_d; mismatched diversifier.
	if _, err := DecryptNote(ct, cm, U64(999)); err == nil {
		t.Error("opened with wrong ivk")
	}
	if _, err := DecryptNote(ct, U64(1), ivk.IVK); err == nil {
		t.Error("opened against another output's cm")
	}
	bad := append([]byte{}, ct...)
	bad[100] ^= 1
	if _, err := DecryptNote(bad, cm, ivk.IVK); err == nil {
		t.Error("tampered ciphertext opened")
	}
	if _, err := DecryptNote(ct[:NoteCiphertextBytes-1], cm, ivk.IVK); err == nil {
		t.Error("truncated ciphertext opened")
	}
	if _, err := EncryptNote(n, cm, ShieldedAddress{Diversifier: addr.Diversifier}); err == nil {
		t.Error("encrypted to invalid zero pk_d")
	}

	// ZIP-212 cross-address linkability oracle test (Zcash #4149):
	// Attacker has two addresses addr1, addr2 of the same wallet.
	// Attacker crafts a ciphertext using epk = [esk] * g_{d2} and shared = [esk] * pk_{d2},
	// but puts d1 inside the plaintext (matching cm for d1) to probe if addr1 and addr2 share ivk.
	// DecryptNote MUST reject because CompressPoint([esk] * g_{d1}) != epk!
	addr2, err := fvk.OriginAddress("https://casino.example", 0)
	if err != nil {
		t.Fatal(err)
	}
	pkD2, _ := DecompressPoint(addr2.PkD[:])
	gD2 := DiversifyBase(addr2.Diversifier)
	esk := n.Esk()
	epk2, _ := CompressPoint(Mul(gD2, esk))
	shared2, _ := CompressPoint(Mul(pkD2, esk))
	aead2, err := noteAEAD(noteSalt, shared2[:], epk2[:], &cm)
	if err != nil {
		t.Fatal(err)
	}
	oracleCt := aead2.Seal(epk2[:], make([]byte, 12), n.bytes(), nil)
	if _, err := DecryptNote(oracleCt, cm, ivk.IVK); err == nil {
		t.Fatal("ZIP-212 failure: cross-address epk malleation oracle succeeded!")
	}
}

func TestBlindNoteCiphertextAndZIP212(t *testing.T) {
	_, fvk, ivk, _, addr, n := goldenWallet()
	bn := BlindNote{Diversifier: addr.Diversifier, Rho: n.Rho, Rseed: n.Rseed, Memo: n.Memo}
	ct, err := EncryptBlindNote(bn, addr)
	if err != nil {
		t.Fatal(err)
	}
	if len(ct) != BlindNoteCiphertextBytes || BlindNoteCiphertextBytes != 636 {
		t.Fatalf("blind ciphertext is %d bytes, want 636", len(ct))
	}
	got, err := DecryptBlindNote(ct, ivk.IVK)
	if err != nil || got != bn {
		t.Fatalf("decrypt blind: %v", err)
	}
	dpk, _ := addr.DiversifiedOwnerPK()
	cm := n.CM(dpk)
	if CM(n.AssetID, n.Value, got.PC(dpk)) != cm {
		t.Fatal("blind opening does not recompute cm")
	}
	if CM(n.AssetID, n.Value+1, got.PC(dpk)) == cm {
		t.Fatal("cm check accepts another value")
	}
	if _, err := DecryptBlindNote(ct, U64(999)); err == nil {
		t.Error("opened blind note with wrong ivk")
	}
	bad := append([]byte{}, ct...)
	bad[100] ^= 1
	if _, err := DecryptBlindNote(bad, ivk.IVK); err == nil {
		t.Error("tampered blind ciphertext opened")
	}
	if _, err := DecryptBlindNote(ct[:BlindNoteCiphertextBytes-1], ivk.IVK); err == nil {
		t.Error("truncated blind ciphertext opened")
	}
	// Cross-address oracle test on blind notes too.
	addr2, _ := fvk.ReceiveAddress(9)
	pkD2, _ := DecompressPoint(addr2.PkD[:])
	gD2 := DiversifyBase(addr2.Diversifier)
	esk := bn.Esk()
	epk2, _ := CompressPoint(Mul(gD2, esk))
	shared2, _ := CompressPoint(Mul(pkD2, esk))
	aead2, _ := noteAEAD(blindNoteSalt, shared2[:], epk2[:], nil)
	oracleCt := aead2.Seal(epk2[:], make([]byte, 12), bn.bytes(), nil)
	if _, err := DecryptBlindNote(oracleCt, ivk.IVK); err == nil {
		t.Fatal("ZIP-212 failure: cross-address oracle succeeded on blind note!")
	}
}

func TestStakeNoteCiphertext(t *testing.T) {
	_, fvk, ivk, _, _, _ := goldenWallet()
	pkStake, err := StakePK(ivk.IVK)
	if err != nil {
		t.Fatal(err)
	}
	sn := StakeNotePlaintext{
		AssetID:  AssetID("derth/earthvaloper1test"),
		Amount:   5_000_000,
		Rho:      U64(31),
		Rcm:      U64(37),
		MoveKey:  U64(41),
		MoveTime: 1700000000,
		Exposed:  1_000_000,
	}
	cm := sn.CM(fvk.OwnerPK())
	ct, err := EncryptStakeNote(sn, cm, pkStake, ScalarU64(777))
	if err != nil {
		t.Fatal(err)
	}
	if len(ct) != WalletStakeCiphertextBytes || WalletStakeCiphertextBytes != 201 {
		t.Fatalf("stake ciphertext len = %d, want 201", len(ct))
	}
	got, err := DecryptStakeNote(ct, cm, ivk.IVK)
	if err != nil || got != sn {
		t.Fatalf("decrypt stake note: %v", err)
	}
	if got.CM(fvk.OwnerPK()) != cm {
		t.Fatal("stake note cm mismatch")
	}
	if _, err := DecryptStakeNote(ct, cm, U64(999)); err == nil {
		t.Error("wrong ivk opened stake note")
	}
	if _, err := DecryptStakeNote(ct, U64(1), ivk.IVK); err == nil {
		t.Error("wrong cm opened stake note")
	}
}

func TestViewingKeysAndPaymentDisclosure(t *testing.T) {
	_, fvk, ivk, ovk, addr, n := goldenWallet()
	fvkStr, err := fvk.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(fvkStr, "erthfvk1") || len(fvkStr) != 221 {
		t.Fatalf("fvk shape: len=%d %s", len(fvkStr), fvkStr)
	}
	gotFVK, err := DecodeFullViewingKey(fvkStr)
	if err != nil || !gotFVK.AK.Equal(&fvk.AK) || gotFVK.NK != fvk.NK || gotFVK.RIVK != fvk.RIVK || !gotFVK.MsgPK.Equal(&fvk.MsgPK) {
		t.Fatalf("fvk round trip: %v", err)
	}

	ivkStr, err := ivk.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ivkStr, "erthivk1") || len(ivkStr) != 170 {
		t.Fatalf("ivk shape: len=%d %s", len(ivkStr), ivkStr)
	}
	gotIVK, err := DecodeIncomingViewingKey(ivkStr)
	if err != nil || gotIVK.DK != ivk.DK || gotIVK.IVK != ivk.IVK || !gotIVK.MsgPK.Equal(&ivk.MsgPK) {
		t.Fatalf("ivk round trip: %v", err)
	}
	ivkAddr, err := gotIVK.ReceiveAddress(0)
	if err != nil || ivkAddr != addr {
		t.Fatalf("ivk address mismatch: %v", err)
	}

	ovkKey, err := fvk.Outgoing()
	if err != nil {
		t.Fatal(err)
	}
	ovkStr := ovkKey.Encode()
	if !strings.HasPrefix(ovkStr, "erthovk1") || len(ovkStr) != 67 {
		t.Fatalf("ovk shape: len=%d %s", len(ovkStr), ovkStr)
	}
	gotOVK, err := DecodeOutgoingViewingKey(ovkStr)
	if err != nil || gotOVK != ovkKey {
		t.Fatalf("ovk round trip: %v", err)
	}

	// Outgoing ciphertext + DecryptNoteWithEsk + erthpay1... disclosure.
	dpk, _ := addr.DiversifiedOwnerPK()
	cm := n.CM(dpk)
	ct, err := EncryptNote(n, cm, addr)
	if err != nil {
		t.Fatal(err)
	}
	cvBytes := make([]byte, 64)
	cvBytes[0] = 0x11
	esk := n.Esk()
	outCt, err := EncryptOutCiphertext(ovk, addr.PkD, addr.AuthD, esk, cm, cvBytes, ct[:32])
	if err != nil {
		t.Fatal(err)
	}
	if len(outCt) != OutCiphertextBytes || OutCiphertextBytes != 112 {
		t.Fatalf("out_ct len %d", len(outCt))
	}
	recPkD, recAuthD, recEsk, err := DecryptOutCiphertext(ovk, outCt, cm, cvBytes, ct[:32])
	if err != nil || recPkD != addr.PkD || recAuthD != addr.AuthD || recEsk != esk {
		t.Fatalf("decrypt out_ct: %v", err)
	}
	if _, _, _, err := DecryptOutCiphertext([32]byte{1}, outCt, cm, cvBytes, ct[:32]); err == nil {
		t.Fatal("wrong ovk opened out_ct")
	}
	gotNote, gotAddr, err := DecryptNoteWithEsk(ct, cm, recPkD, recAuthD, recEsk)
	if err != nil || gotNote != n || gotAddr != addr {
		t.Fatalf("decrypt with esk: %v", err)
	}
	var badEsk gfr.Element
	badEsk.SetUint64(99)
	if _, _, err := DecryptNoteWithEsk(ct, cm, recPkD, recAuthD, badEsk); err == nil {
		t.Fatal("wrong esk accepted")
	}

	var txHash [32]byte
	txHash[0], txHash[31] = 0xab, 0xcd
	pd := PaymentDisclosure{TxHash: txHash, ActionIdx: 3, Recipient: addr, Esk: esk}
	pdStr, err := pd.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(pdStr, "erthpay1") || len(pdStr) != 243 {
		t.Fatalf("pd shape: len=%d %s", len(pdStr), pdStr)
	}
	gotPD, err := DecodePaymentDisclosure(pdStr)
	if err != nil || gotPD != pd {
		t.Fatalf("pd round trip: %v", err)
	}
	disclosed, err := gotPD.VerifyNote(ct, cm)
	if err != nil || disclosed != n {
		t.Fatalf("payment disclosure verification failed: %v", err)
	}
	// Mismatched diversifier or invalid auth_d in PaymentDisclosure refused.
	badPD := gotPD
	badPD.Recipient.Diversifier[0] ^= 1
	if _, err := badPD.VerifyNote(ct, cm); err == nil {
		t.Fatal("payment disclosure accepted mismatched recipient diversifier")
	}
	badAuthPD := gotPD
	badAuthPD.Recipient.AuthD = [32]byte{}
	if _, err := badAuthPD.Encode(); err == nil {
		t.Fatal("payment disclosure encoded invalid zero auth_d")
	}
	if _, err := badAuthPD.VerifyNote(ct, cm); err == nil {
		t.Fatal("payment disclosure verified with invalid zero auth_d")
	}
}

func TestEarthSignV2GrumpkinSchnorr(t *testing.T) {
	msgSK, fvk, ivk, _, _, _ := goldenWallet()
	dk := ivk.DK
	handleAddr, err := fvk.HandleAddress(0)
	if err != nil {
		t.Fatal(err)
	}
	casinoAddr, err := fvk.OriginAddress("https://casino.earth.network", 0)
	if err != nil {
		t.Fatal(err)
	}

	// Deterministic signing under @handle address (requires msgSK, never derivable from viewing keys).
	sig1, err := SignMessage(msgSK, dk, ivk.IVK, handleAddr.Diversifier, "earth-4", "https://hoot.earth.network", "hello world")
	if err != nil {
		t.Fatal(err)
	}
	sig1Repeat, err := SignMessage(msgSK, dk, ivk.IVK, handleAddr.Diversifier, "earth-4", "https://hoot.earth.network", "hello world")
	if err != nil || sig1 != sig1Repeat {
		t.Fatal("earth.sign.v2 is not deterministic")
	}
	if err := VerifyMessage(handleAddr, "earth-4", "https://hoot.earth.network", "hello world", sig1[:]); err != nil {
		t.Fatalf("valid sig rejected: %v", err)
	}
	// Wrong chain_id, wrong origin, wrong message, wrong address, spliced auth_d/pk_d, flipped bit, and newline injection all rejected.
	if err := VerifyMessage(handleAddr, "earth-999", "https://hoot.earth.network", "hello world", sig1[:]); err == nil {
		t.Error("wrong chain_id accepted")
	}
	if err := VerifyMessage(handleAddr, "earth-4", "https://evil.example", "hello world", sig1[:]); err == nil {
		t.Error("wrong origin accepted")
	}
	if err := VerifyMessage(handleAddr, "earth-4", "https://hoot.earth.network", "hello world!", sig1[:]); err == nil {
		t.Error("wrong message accepted")
	}
	if err := VerifyMessage(casinoAddr, "earth-4", "https://hoot.earth.network", "hello world", sig1[:]); err == nil {
		t.Error("signature verified under a different diversified address of the same wallet!")
	}
	splicedAddr := casinoAddr
	splicedAddr.AuthD = handleAddr.AuthD
	if err := VerifyMessage(splicedAddr, "earth-4", "https://hoot.earth.network", "hello world", sig1[:]); err == nil {
		t.Error("signature accepted with spliced auth_d on another (d, pk_d)!")
	}
	swappedPkD := handleAddr
	swappedPkD.PkD = casinoAddr.PkD
	if err := VerifyMessage(swappedPkD, "earth-4", "https://hoot.earth.network", "hello world", sig1[:]); err == nil {
		t.Error("signature accepted with swapped pk_d!")
	}
	flipped := sig1
	flipped[40] ^= 1
	if err := VerifyMessage(handleAddr, "earth-4", "https://hoot.earth.network", "hello world", flipped[:]); err == nil {
		t.Error("flipped signature accepted")
	}
	if _, err := SignMessage(gfr.Element{}, dk, ivk.IVK, handleAddr.Diversifier, "earth-4", "https://hoot.earth.network", "hello"); err == nil {
		t.Error("zero msg_sk accepted")
	}
	if _, err := SignMessage(msgSK, dk, fr.Element{}, handleAddr.Diversifier, "earth-4", "https://hoot.earth.network", "hello"); err == nil {
		t.Error("zero ivk accepted")
	}
	if _, err := SignMessage(msgSK, dk, ivk.IVK, handleAddr.Diversifier, "earth-4\norigin:evil", "https://hoot.earth.network", "hello"); err == nil {
		t.Error("newline in chain_id accepted")
	}
	if _, err := SignMessage(msgSK, dk, ivk.IVK, handleAddr.Diversifier, "", "https://hoot.earth.network", "hello"); err == nil {
		t.Error("empty chain_id accepted")
	}
	if _, err := SignMessage(msgSK, dk, ivk.IVK, handleAddr.Diversifier, "earth-4\r", "https://hoot.earth.network", "hello"); err == nil {
		t.Error("CR in chain_id accepted")
	}
	if _, err := SignMessage(msgSK, dk, ivk.IVK, handleAddr.Diversifier, "earth-4", "", "hello"); err == nil {
		t.Error("empty origin accepted")
	}
	if _, err := SignMessage(msgSK, dk, ivk.IVK, handleAddr.Diversifier, "earth-4", "https://hoot.earth.network\r\n", "hello"); err == nil {
		t.Error("CR/LF in origin accepted")
	}
	// Non-canonical scalar s >= n and infinity/off-curve R rejected.
	badS := sig1
	for i := 32; i < 64; i++ {
		badS[i] = 0xff
	}
	if err := VerifyMessage(handleAddr, "earth-4", "https://hoot.earth.network", "hello world", badS[:]); err == nil {
		t.Error("non-canonical s >= n accepted")
	}
	badR := sig1
	for i := 0; i < 32; i++ {
		badR[i] = 0xff
	}
	if err := VerifyMessage(handleAddr, "earth-4", "https://hoot.earth.network", "hello world", badR[:]); err == nil {
		t.Error("invalid/off-curve R accepted")
	}
	zeroR := sig1
	for i := 0; i < 32; i++ {
		zeroR[i] = 0
	}
	if err := VerifyMessage(handleAddr, "earth-4", "https://hoot.earth.network", "hello world", zeroR[:]); err == nil {
		t.Error("zero R accepted")
	}

	// Counter-increment infinity-avoidance parity: when msg_sk == -t_d(ctr=0),
	// watch-only DiversifyAuthPK and full DiversifyAuthKey must both skip ctr=0
	// and converge on ctr=1 with a valid sign/verify round trip.
	t0 := deriveAuthTweak(dk, handleAddr.Diversifier, 0)
	var edgeMsgSK gfr.Element
	edgeMsgSK.Neg(&t0)
	edgeMsgPK, err := MsgAuthKey(edgeMsgSK)
	if err != nil {
		t.Fatal(err)
	}
	pubAuthD, err := DiversifyAuthPK(edgeMsgPK, dk, handleAddr.Diversifier)
	if err != nil {
		t.Fatal(err)
	}
	_, secAuthD, err := DiversifyAuthKey(edgeMsgSK, dk, handleAddr.Diversifier)
	if err != nil {
		t.Fatal(err)
	}
	if !pubAuthD.Equal(&secAuthD) || pubAuthD.IsInfinity() {
		t.Fatal("infinity-avoidance ctr=1 mismatch between DiversifyAuthPK and DiversifyAuthKey")
	}
	edgeIVK := IncomingViewingKey{DK: dk, IVK: ivk.IVK, MsgPK: edgeMsgPK}
	edgeAddr, err := edgeIVK.Address(handleAddr.Diversifier)
	if err != nil {
		t.Fatal(err)
	}
	edgeSig, err := SignMessage(edgeMsgSK, dk, ivk.IVK, handleAddr.Diversifier, "earth-4", "https://hoot.earth.network", "edge")
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyMessage(edgeAddr, "earth-4", "https://hoot.earth.network", "edge", edgeSig[:]); err != nil {
		t.Fatalf("edge ctr=1 signature failed verification: %v", err)
	}

	// OriginDiversifier domain separation: numeric port at epoch 0 must not
	// collide with portless origin at ASCII-encoded epoch ("8080" = 0x38303830).
	dPort0 := OriginDiversifier(dk, "https://example.com:8080", 0)
	dEpoch := OriginDiversifier(dk, "https://example.com", 0x38303830)
	if dPort0 == dEpoch {
		t.Fatal("OriginDiversifier collided between :8080 epoch 0 and epoch 0x38303830")
	}

	// DummyNoteCiphertext always produces exact NoteCiphertextBytes and cannot be decrypted with wallet ivk.
	dummyCT, err := DummyNoteCiphertext(ScalarU64(42), [32]byte{1, 2, 3})
	if err != nil {
		t.Fatalf("DummyNoteCiphertext: %v", err)
	}
	if _, err := DummyNoteCiphertext(ScalarU64(0), [32]byte{1, 2, 3}); err == nil {
		t.Error("zero esk accepted by DummyNoteCiphertext")
	}
	if len(dummyCT) != NoteCiphertextBytes {
		t.Fatalf("DummyNoteCiphertext len = %d, want %d", len(dummyCT), NoteCiphertextBytes)
	}
	if _, err := DecryptNote(dummyCT, U64(1), ivk.IVK); err == nil {
		t.Error("wallet ivk decrypted DummyNoteCiphertext")
	}

	// Signing under anonymous per-origin diversified address (Zoo Casino).
	sigCasino, err := SignMessage(msgSK, dk, ivk.IVK, casinoAddr.Diversifier, "earth-4", "https://casino.earth.network", "session-v1")
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyMessage(casinoAddr, "earth-4", "https://casino.earth.network", "session-v1", sigCasino[:]); err != nil {
		t.Fatalf("casino sig rejected: %v", err)
	}
	if bytes.Equal(sig1[:32], sigCasino[:32]) {
		t.Fatal("nonce R collided across diversifiers")
	}

	// Pin G_MSG coordinates (matching ORCHARD_DESIGN.md) and verify mismatched-ivk nonce separation.
	gMsgPt, gMsgCtr := HashToPoint(TagMsgG, fr.Element{})
	gx, gy := XY(gMsgPt)
	if gMsgCtr != 0 ||
		hex.EncodeToString(FieldBytes(gx)) != "15fe110c5e0df4da9208e343abc3ba6bef88196e1d28b3986dd59807406659d9" ||
		hex.EncodeToString(FieldBytes(gy)) != "02d76fb1fd37694afb351d702bd289e5dea2dc6907203f7f9f5b1b0b563d96a6" {
		t.Fatalf("GMsg drifted: ctr=%d x=%x y=%x", gMsgCtr, FieldBytes(gx), FieldBytes(gy))
	}
	sigOtherIVK, err := SignMessage(msgSK, dk, U64(99999), casinoAddr.Diversifier, "earth-4", "https://casino.earth.network", "session-v1")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(sigCasino[:32], sigOtherIVK[:32]) {
		t.Fatal("nonce R collided across distinct ivk / pk_d")
	}
	t.Logf("golden erthz1 (receive 0) = %s", func() string { a, _ := fvk.ReceiveAddress(0); return a.Encode() }())
	t.Logf("golden earth.sign.v2 sig  = %s", hex.EncodeToString(sig1[:]))
}
