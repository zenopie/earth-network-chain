package privacy

import (
	"fmt"
	"testing"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
)

// Pinned in privacy_core as ASSET_ERTH.
func TestAssetERTHMatchesNoir(t *testing.T) {
	const want = "ad44a14c7205c61e39db2c64b79005ffb14a2a927977e8cda2208be2e3fe54c"
	if got := AssetID("uerth"); got.Text(16) != want {
		t.Fatalf("AssetID(uerth) = %s, want %s", got.Text(16), want)
	}
}

func TestTagsMatchNoir(t *testing.T) {
	for name, c := range map[string]struct {
		got  string
		want string
	}{
		"id":     {TagID.Text(16), "65617274682e6964"},
		"owner":  {TagOwner.Text(16), "65617274682e6f776e6572"},
		"leaf":   {TagLeaf.Text(16), "65617274682e6c656166"},
		"sn":     {TagSN.Text(16), "65617274682e736e"},
		"pc":     {TagPC.Text(16), "65617274682e7063"},
		"cm":     {TagCM.Text(16), "65617274682e636d"},
		"nf":     {TagNF.Text(16), "65617274682e6e66"},
		"vote":   {TagVote.Text(16), "65617274682e766f7465"},
		"reg":    {TagReg.Text(16), "65617274682e726567"},
		"asset":  {TagAsset.Text(16), "65617274682e6173736574"},
		"signal": {TagSignal.Text(16), "65617274682e7369676e616c"},
		"bytes":  {TagBytes.Text(16), "65617274682e6279746573"},
		"scope":   {TagScope.Text(16), "65617274682e73636f7065"},
		"succ":    {TagSucc.Text(16), "65617274682e73756363"},
		"ivk":     {TagIVK.Text(16), "65617274682e69766b"},
		"div":     {TagDiv.Text(16), "65617274682e646976"},
		"dpk":     {TagDPK.Text(16), "65617274682e64706b"},
		"stake.g": {TagStakeG.Text(16), "65617274682e7374616b652e67"},
		"msig":    {TagMsig.Text(16), "65617274682e6d736967"},
		"spend.g": {TagSpendG.Text(16), "65617274682e7370656e642e67"},
		"msg.g":   {TagMsgG.Text(16), "65617274682e6d73672e67"},
	} {
		if c.got != c.want {
			t.Errorf("tag %s = %s, want %s", name, c.got, c.want)
		}
	}
}

func TestAssetIDDistinct(t *testing.T) {
	seen := map[string]string{}
	for _, d := range []string{"uerth", "uanml", "derth/earthvaloper1abc", "unbond/earthvaloper1abc/1",
		"ibc/27394FB092D2ECCD56123C74F36E4C1F926001CEADA9CA97EA622B25F41E5EB2", "", "u", "uert"} {
		a := AssetID(d)
		k := a.String()
		if o, ok := seen[k]; ok {
			t.Fatalf("AssetID collision %q vs %q", d, o)
		}
		seen[k] = d
	}
}

func TestTagsDistinct(t *testing.T) {
	seen := map[string]bool{}
	for _, tg := range []fr.Element{
		TagID, TagOwner, TagLeaf, TagSN, TagPC, TagCM, TagNF, TagVote, TagReg, TagAsset,
		TagStake, TagSPC, TagSNF, TagOTag, TagGW, TagSNFL, TagVNF, TagVPad, TagSLabel, TagDebtL, TagSucc,
		TagSignal, TagBytes, TagScope, TagAffiliate, TagReferral,
		TagIVK, TagDiv, TagDPK, TagStakeG, TagMsig, TagSpendG, TagMsgG,
	} {
		k := tg.Text(16)
		if seen[k] {
			t.Fatalf("duplicate tag %s", k)
		}
		seen[k] = true
	}
}

func TestBytesDistinguishesLengthAndChunks(t *testing.T) {
	cases := [][]byte{nil, {0}, {0, 0}, {1}, make([]byte, 31), make([]byte, 32), append(make([]byte, 31), 1)}
	seen := map[string]int{}
	for i, c := range cases {
		b := Bytes(c)
		k := b.Text(16)
		if j, ok := seen[k]; ok {
			t.Fatalf("Bytes collision between case %d and %d", i, j)
		}
		seen[k] = i
	}
}

func TestFieldFromBytesCanonical(t *testing.T) {
	e := AssetID("uerth")
	got, err := FieldFromBytes(FieldBytes(e))
	if err != nil || got != e {
		t.Fatalf("round trip: %v", err)
	}
	mod := fr.Modulus().FillBytes(make([]byte, 32))
	if _, err := FieldFromBytes(mod); err == nil {
		t.Fatal("modulus accepted")
	}
	if _, err := FieldFromBytes(make([]byte, 31)); err == nil {
		t.Fatal("short input accepted")
	}
}

func TestScopesDistinct(t *testing.T) {
	seen := map[string]string{}
	for name, s := range map[string]fr.Element{
		"claim0": ClaimScope(0), "claim1": ClaimScope(1), "caretaker": CaretakerScope(),
		"proposal1/0": ProposalScope(1, 0), "proposal1/1": ProposalScope(1, 1), "proposal0/1": ProposalScope(0, 1),
		"removal1": RemovalScope(1), "propose1/0": ProposeRemovalScope(1, 0),
	} {
		k := s.String()
		if o, ok := seen[k]; ok {
			t.Fatalf("scope collision %s vs %s", name, o)
		}
		seen[k] = name
	}
}

// Pinned in privacy_core as country_code.
func TestCountryField(t *testing.T) {
	if got := CountryField("DE"); got.Text(16) != "4445" {
		t.Fatalf("CountryField(DE) = %s", got.Text(16))
	}
	for _, cc := range []string{"", "D", "DEU", "de", "D1", "??"} {
		if f := CountryField(cc); !f.IsZero() {
			t.Errorf("CountryField(%q) is not 0 (unknown)", cc)
		}
	}
	a, b := IdentityLeaf(U64(1), U64(2), CountryField("DE"), 3, 0), IdentityLeaf(U64(1), U64(2), CountryField("FR"), 3, 0)
	if a.Equal(&b) {
		t.Fatal("the leaf does not commit to the country")
	}
	c := IdentityLeaf(U64(1), U64(2), CountryField("DE"), 3, 4)
	if a.Equal(&c) {
		t.Fatal("the leaf does not commit to predecessor_at")
	}
}

// Pinned for the wallet: RegistrationBinding (the passport proof's `address`
// input) over these exact inputs. chain_id = "earth-1", idc = 1, pc_anml = 2,
// ciphertext_anml = "anml", pc_erth = 3, ciphertext_erth = "erth",
// affiliate = 0.
func TestRegistrationBindingPinned(t *testing.T) {
	got := RegistrationBinding("earth-1", U64(1), U64(2), []byte("anml"), U64(3), []byte("erth"), fr.Element{})
	t.Logf("RegistrationBinding = 0x%x", FieldBytes(got))
	if want := registrationBindingVector; fmt.Sprintf("%x", FieldBytes(got)) != want {
		t.Fatalf("RegistrationBinding = %x, want %s", FieldBytes(got), want)
	}
	if other := RegistrationBinding("earth-1", U64(1), U64(2), []byte("anmL"), U64(3), []byte("erth"), fr.Element{}); other == got {
		t.Fatal("binding does not cover ciphertext_anml")
	}
	if other := RegistrationBinding("earth-1", U64(1), U64(2), []byte("anml"), U64(3), []byte("ertH"), fr.Element{}); other == got {
		t.Fatal("binding does not cover ciphertext_erth")
	}
	if other := RegistrationBinding("earth-2", U64(1), U64(2), []byte("anml"), U64(3), []byte("erth"), fr.Element{}); other == got {
		t.Fatal("binding does not cover the chain id")
	}
}

const registrationBindingVector = "148b3513a501b6ff9c02314f355cb83fb544e22b2a9df79552fe49c944424159"
