package privacy

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
)

// Golden inputs: every byte fixed, so the vectors below pin both formats.
// The ciphertext vector was cross-checked against an independent
// implementation (Python cryptography: X25519, HKDF-SHA256,
// ChaCha20-Poly1305) when it was recorded.
func goldenKeys() (ek, esk [32]byte, owner ShieldedAddress, n NotePlaintext) {
	for i := range ek {
		ek[i] = byte(i + 1)
		esk[i] = byte(0x40 + i)
	}
	ekPub, err := EKPub(ek)
	if err != nil {
		panic(err)
	}
	// Deterministic Grumpkin point: G_SPEND from circuits/privacy_core/src/value.nr.
	var akX, akY fr.Element
	akX.SetString("0x2b484d8b090a9daa84cd3ef668487e4da10a2c9554796636bf5a80e59436d031")
	akY.SetString("0x0b11f4a0cb6acc0a44e19fc9bf178291011a67ac375bf1f6aae67a35d5fa90d0")
	owner = ShieldedAddress{OwnerPK: OwnerPK(akX, akY, U64(7)), EKPub: ekPub}
	n = NotePlaintext{AssetID: AssetID("uerth"), Value: 1_234_567, Rho: U64(11), Rcm: U64(13)}
	copy(n.Memo[:], "golden memo")
	return
}

const (
	goldenEKPub   = "07a37cbc142093c8b755dc1b10e86cb426374ad16aa853ed0bdfc0b2b86d1c7c"
	goldenAddress = "erthz1qy4f25c7m4lp69rf6vhgzs0hnk0tm86st09429fv4gffu6lfua2fkpar0j7pggynezm4thqmzr5xedpxxa9dz64g20kshh7qk2ux68ru4lmhra"
	goldenCM      = "174e4521b8484bcd5151bcb0473842f28e26b0e67c46cbf6a61df8ad0707ecf2"
	goldenCT      = "79a631eede1bf9c98f12032cdeadd0e7a079398fc786b88cc846ec89af85a51ab519db1522ee36fd0f18ee01d8bb01f75e7dc8ea307d0049b7b5066ea92b97a931f2b2a28bfda7750c84d11675506736df86d9e3ac02a16454a4eea7d391d176fffd6ec86e47b7c6f8ce4db89bce1a642599002185f1dd9ebcf25dbe89663e280e6508fc402419b44d86236cdebd951318a2f827c616e68605264855ba3b8e8c220f8ff173a656d41a0cd4e33e547c7bd7bb9c83eb4e648174152c09ba8bb4161a428a4dbbab051fb54554bf8ebe1d109affb834e8ad3c0822"
)

func TestShieldedAddressGolden(t *testing.T) {
	_, _, owner, _ := goldenKeys()
	if hex.EncodeToString(owner.EKPub[:]) != goldenEKPub {
		t.Fatalf("ek_pub %x", owner.EKPub)
	}
	s := owner.Encode()
	if s != goldenAddress {
		t.Fatalf("address %s", s)
	}
	if !strings.HasPrefix(s, "erthz1") || len(s) != 116 {
		t.Fatalf("shape: %d chars", len(s))
	}
	for _, in := range []string{s, strings.ToUpper(s)} {
		got, err := DecodeShieldedAddress(in)
		if err != nil || got != owner {
			t.Fatalf("round trip %q: %v", in, err)
		}
	}
}

func TestShieldedAddressRefusals(t *testing.T) {
	_, _, owner, _ := goldenKeys()
	s := owner.Encode()
	flip := []byte(s)
	flip[20] = map[bool]byte{true: 'q', false: 'p'}[flip[20] != 'q']
	mixed := s[:10] + strings.ToUpper(s[10:])
	// Same payload under bech32 (BIP-173) instead of bech32m: refused.
	payload := append([]byte{AddressVersion}, append(FieldBytes(owner.OwnerPK), owner.EKPub[:]...)...)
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
	v2 := append([]byte{0x02}, payload[1:]...)
	nonCanon := append([]byte{AddressVersion}, append(make([]byte, 32), owner.EKPub[:]...)...)
	for i := 1; i < 33; i++ {
		nonCanon[i] = 0xff // > the BN254 modulus
	}
	for name, bad := range map[string]string{
		"checksum":      string(flip),
		"mixed case":    mixed,
		"bech32 (v0)":   b.String(),
		"transparent":   enc("earth", payload),
		"version":       enc(AddressHRP, v2),
		"short":         enc(AddressHRP, payload[:64]),
		"non-canonical": enc(AddressHRP, nonCanon),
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
		// bech32 (BIP-173) strings: valid there, not here.
		"a12uel5l", "abcdef1qpzry9x8gf2tvdw0s3jn54khce6mua7lmqqqxw",
	} {
		if _, _, err := bech32mDecode(s); err == nil {
			t.Errorf("invalid %q accepted", s)
		}
	}
}

// RFC 7748 §6.1, for EKPub.
func TestX25519RFC7748(t *testing.T) {
	var sk [32]byte
	b, _ := hex.DecodeString("77076d0a7318a57d3c16c17251b26645df4c2f87ebc0992ab177fba51db92c2a")
	copy(sk[:], b)
	pub, err := EKPub(sk)
	if err != nil || hex.EncodeToString(pub[:]) != "8520f0098930a754748b7ddcb43ef75a0dbf3a0d26381af4eba4a98eaa9b4e6a" {
		t.Fatalf("X25519 public key %x: %v", pub, err)
	}
}

func TestNoteCiphertextGolden(t *testing.T) {
	ek, esk, owner, n := goldenKeys()
	cm := n.CM(owner.OwnerPK)
	if hex.EncodeToString(FieldBytes(cm)) != goldenCM {
		t.Fatalf("cm %x", FieldBytes(cm))
	}
	ct, err := EncryptNote(n, cm, owner.EKPub, esk)
	if err != nil {
		t.Fatal(err)
	}
	if len(ct) != NoteCiphertextBytes || NoteCiphertextBytes != 217 {
		t.Fatalf("ciphertext is %d bytes", len(ct))
	}
	if hex.EncodeToString(ct) != goldenCT {
		t.Fatalf("ciphertext %x", ct)
	}
	got, err := DecryptNote(ct, cm, ek)
	if err != nil || got != n {
		t.Fatalf("decrypt: %v", err)
	}
	if got.CM(owner.OwnerPK) != cm {
		t.Fatal("opening does not recompute cm")
	}

	// Not ours; bound to its cm; tampered; truncated.
	var other [32]byte
	other[0] = 9
	if _, err := DecryptNote(ct, cm, other); err == nil {
		t.Error("opened with the wrong key")
	}
	if _, err := DecryptNote(ct, U64(1), ek); err == nil {
		t.Error("opened against another output's cm")
	}
	bad := append([]byte{}, ct...)
	bad[100] ^= 1
	if _, err := DecryptNote(bad, cm, ek); err == nil {
		t.Error("tampered ciphertext opened")
	}
	if _, err := DecryptNote(ct[:216], cm, ek); err == nil {
		t.Error("truncated ciphertext opened")
	}
	// A low-order ek_pub is refused, not encrypted to.
	if _, err := EncryptNote(n, cm, [32]byte{}, esk); err == nil {
		t.Error("encrypted to the zero point")
	}
}

// v2 (value-blind) golden: the goldenKeys esk, rho and rcm, memo "golden memo".
// Cross-checked against Python cryptography (X25519, HKDF-SHA256,
// ChaCha20-Poly1305) when it was recorded.
const goldenBlindCT = "79a631eede1bf9c98f12032cdeadd0e7a079398fc786b88cc846ec89af85a51a8b8d4fe44e9fcb771cba93975cb4507ff1d20e446a6a4cd8336f9a50186a7de58a5b4570c62bfd9cd347f5921103700103da6af3ce492bbd1f936a4310b3b01a1d583847125f7632547dfb2ea23c438f21cd4a419f9ef66d92660af42686e93c890bc37f68cf282f46ca2550ab2df0ce7191a11e7721ce736e0d1bdd62af8be221017ee455ab79e7b2ea0e756a86c39910"

func TestBlindNoteCiphertextGolden(t *testing.T) {
	ek, esk, owner, n := goldenKeys()
	bn := BlindNote{Rho: n.Rho, Rcm: n.Rcm, Memo: n.Memo}
	ct, err := EncryptBlindNote(bn, owner.EKPub, esk)
	if err != nil {
		t.Fatal(err)
	}
	if len(ct) != BlindNoteCiphertextBytes || BlindNoteCiphertextBytes != 177 {
		t.Fatalf("ciphertext is %d bytes", len(ct))
	}
	if hex.EncodeToString(ct) != goldenBlindCT {
		t.Fatalf("ciphertext %x", ct)
	}
	got, err := DecryptBlindNote(ct, ek)
	if err != nil || got != bn {
		t.Fatalf("decrypt: %v", err)
	}
	// The recipient's acceptance check: with the published asset and value
	// the opening recomputes the note's cm; with any other value it does not.
	cm := n.CM(owner.OwnerPK)
	if CM(n.AssetID, n.Value, got.PC(owner.OwnerPK)) != cm {
		t.Fatal("opening does not recompute cm")
	}
	if CM(n.AssetID, n.Value+1, got.PC(owner.OwnerPK)) == cm {
		t.Fatal("cm check accepts another value")
	}

	// Not ours; tampered; truncated; a v1 ciphertext is not a v2 one; low-order key.
	var other [32]byte
	other[0] = 9
	if _, err := DecryptBlindNote(ct, other); err == nil {
		t.Error("opened with the wrong key")
	}
	bad := append([]byte{}, ct...)
	bad[100] ^= 1
	if _, err := DecryptBlindNote(bad, ek); err == nil {
		t.Error("tampered ciphertext opened")
	}
	if _, err := DecryptBlindNote(ct[:176], ek); err == nil {
		t.Error("truncated ciphertext opened")
	}
	v1, err := EncryptNote(n, cm, owner.EKPub, esk)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecryptBlindNote(v1, ek); err == nil {
		t.Error("v1 ciphertext opened as v2")
	}
	if _, err := DecryptNote(append(ct, make([]byte, 40)...), cm, ek); err == nil {
		t.Error("v2 ciphertext opened as v1")
	}
	if _, err := EncryptBlindNote(bn, [32]byte{}, esk); err == nil {
		t.Error("encrypted to the zero point")
	}
}

func TestViewingKeysAndPaymentDisclosure(t *testing.T) {
	ek, esk, owner, n := goldenKeys()
	var akX, akY fr.Element
	akX.SetString("0x2b484d8b090a9daa84cd3ef668487e4da10a2c9554796636bf5a80e59436d031")
	akY.SetString("0x0b11f4a0cb6acc0a44e19fc9bf178291011a67ac375bf1f6aae67a35d5fa90d0")
	var ovk [32]byte
	for i := range ovk {
		ovk[i] = byte(0x80 + i)
	}
	fvk := FullViewingKey{AkX: akX, AkY: akY, NK: U64(7), EK: ek, OVK: ovk}
	if fvk.OwnerPK() != owner.OwnerPK {
		t.Fatal("fvk owner_pk mismatch")
	}
	addr, err := fvk.Address()
	if err != nil || addr != owner {
		t.Fatalf("fvk address: %v", err)
	}
	fvkStr := fvk.Encode()
	if !strings.HasPrefix(fvkStr, "erthfvk1") {
		t.Fatalf("fvk prefix: %s", fvkStr)
	}
	gotFVK, err := DecodeFullViewingKey(fvkStr)
	if err != nil || gotFVK != fvk {
		t.Fatalf("fvk round trip: %v", err)
	}
	// Off-curve ak in FVK is refused.
	badFVK := fvk
	badFVK.AkY = U64(1)
	if _, err := DecodeFullViewingKey(badFVK.Encode()); err == nil {
		t.Fatal("off-curve fvk accepted")
	}

	ivk := fvk.Incoming()
	ivkStr := ivk.Encode()
	if !strings.HasPrefix(ivkStr, "erthivk1") {
		t.Fatalf("ivk prefix: %s", ivkStr)
	}
	gotIVK, err := DecodeIncomingViewingKey(ivkStr)
	if err != nil || gotIVK != ivk {
		t.Fatalf("ivk round trip: %v", err)
	}
	ivkAddr, err := gotIVK.Address()
	if err != nil || ivkAddr != owner {
		t.Fatalf("ivk address: %v", err)
	}

	ovkKey := fvk.Outgoing()
	ovkStr := ovkKey.Encode()
	if !strings.HasPrefix(ovkStr, "erthovk1") {
		t.Fatalf("ovk prefix: %s", ovkStr)
	}
	gotOVK, err := DecodeOutgoingViewingKey(ovkStr)
	if err != nil || gotOVK != ovkKey {
		t.Fatalf("ovk round trip: %v", err)
	}

	// Outgoing ciphertext + DecryptNoteWithEsk + erthpay1... disclosure.
	cm := n.CM(owner.OwnerPK)
	ct, err := EncryptNote(n, cm, owner.EKPub, esk)
	if err != nil {
		t.Fatal(err)
	}
	cvBytes := make([]byte, 64)
	cvBytes[0] = 0x11
	outCt, err := EncryptOutCiphertext(ovk, owner.EKPub, esk, cm, cvBytes, ct[:32])
	if err != nil {
		t.Fatal(err)
	}
	if len(outCt) != OutCiphertextBytes || OutCiphertextBytes != 80 {
		t.Fatalf("out_ct len %d", len(outCt))
	}
	recEKPub, recEsk, err := DecryptOutCiphertext(ovk, outCt, cm, cvBytes, ct[:32])
	if err != nil || recEKPub != owner.EKPub || recEsk != esk {
		t.Fatalf("decrypt out_ct: %v", err)
	}
	if _, _, err := DecryptOutCiphertext([32]byte{1}, outCt, cm, cvBytes, ct[:32]); err == nil {
		t.Fatal("wrong ovk opened out_ct")
	}
	gotNote, err := DecryptNoteWithEsk(ct, cm, recEKPub, recEsk)
	if err != nil || gotNote != n {
		t.Fatalf("decrypt with esk: %v", err)
	}
	var badEsk [32]byte
	badEsk[0] = 99
	if _, err := DecryptNoteWithEsk(ct, cm, recEKPub, badEsk); err == nil {
		t.Fatal("wrong esk accepted")
	}

	var txHash [32]byte
	txHash[0], txHash[31] = 0xab, 0xcd
	pd := PaymentDisclosure{TxHash: txHash, ActionIdx: 3, Recipient: owner, Esk: esk}
	pdStr := pd.Encode()
	if !strings.HasPrefix(pdStr, "erthpay1") {
		t.Fatalf("pd prefix: %s", pdStr)
	}
	gotPD, err := DecodePaymentDisclosure(pdStr)
	if err != nil || gotPD != pd {
		t.Fatalf("pd round trip: %v", err)
	}
	disclosed, err := DecryptNoteWithEsk(ct, cm, gotPD.Recipient.EKPub, gotPD.Esk)
	if err != nil || disclosed.CM(gotPD.Recipient.OwnerPK) != cm || disclosed != n {
		t.Fatalf("payment disclosure verification failed: %v", err)
	}
}
