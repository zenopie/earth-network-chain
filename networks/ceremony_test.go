package networks

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	"github.com/cosmos/cosmos-sdk/types/bech32"
	txv1beta1 "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	authtx "github.com/cosmos/cosmos-sdk/x/auth/tx"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/cosmos/gogoproto/proto"
)

// The committed placeholder sources, which the launch ceremony
// (scripts/ceremony.sh) replaces. These describe data in networks/genesis/,
// not launch decisions: the launch identities (operator, consensus key,
// accounts to remove, consensus keys never to reuse) are the operator's and
// reach this test only through EARTH_CEREMONY_CONFIG, the same launch file
// the script takes with --launch.
const (
	// placeholderOperator signs the placeholder gentx until the ceremony.
	placeholderOperator = "earth14e6sqtf5y7mtzwykqreewe9kg3w94t0f25d54a"
	// placeholderValidatorCoins is its balance, which the ceremony moves to
	// the launch operator.
	placeholderValidatorCoins = "1000000000uerth"
	// placeholderGenesisTime is the placeholder's (past) genesis_time.
	placeholderGenesisTime = "2026-10-02T12:00:00Z"
	// placeholderMoniker is the placeholder gentx's moniker (signed into it).
	placeholderMoniker = "earth-akash-devnet"
)

// launchConfig is scripts/ceremony.sh's --launch file.
type launchConfig struct {
	Operator          string   `json:"operator"`
	ConsensusPubkey   string   `json:"consensus_pubkey"`
	RemoveAccounts    []string `json:"remove_accounts"`
	UsedConsensusKeys []string `json:"used_consensus_keys"`
}

// loadLaunchConfig reads EARTH_CEREMONY_CONFIG, if set. With
// EARTH_REQUIRE_CEREMONY set it is required: the launch identities are what
// the ceremony is checked against.
func loadLaunchConfig(t *testing.T) *launchConfig {
	t.Helper()
	path := os.Getenv("EARTH_CEREMONY_CONFIG")
	if path == "" {
		if os.Getenv("EARTH_REQUIRE_CEREMONY") != "" {
			t.Fatal("EARTH_REQUIRE_CEREMONY is set but EARTH_CEREMONY_CONFIG (the launch file, as for scripts/ceremony.sh --launch) is not")
		}
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("EARTH_CEREMONY_CONFIG: %v", err)
	}
	var c launchConfig
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("EARTH_CEREMONY_CONFIG %s: %v", path, err)
	}
	if c.Operator == "" || c.ConsensusPubkey == "" || c.RemoveAccounts == nil || c.UsedConsensusKeys == nil {
		t.Fatalf("EARTH_CEREMONY_CONFIG %s must set operator, consensus_pubkey, remove_accounts and used_consensus_keys", path)
	}
	if _, err := consensusKey(c.ConsensusPubkey); err != nil {
		t.Fatalf("EARTH_CEREMONY_CONFIG consensus_pubkey: %v", err)
	}
	for i, k := range c.UsedConsensusKeys {
		if _, err := consensusKey(k); err != nil {
			t.Fatalf("EARTH_CEREMONY_CONFIG used_consensus_keys[%d]: %v", i, err)
		}
	}
	return &c
}

// consensusKey decodes an ed25519 consensus key as scripts/ceremony.sh does:
// canonical standard base64 (decoding alone accepts non-zero pad bits, so
// one key has several spellings) of exactly 32 bytes. Keys are compared as
// these bytes, never as strings.
func consensusKey(s string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("%q is not base64: %w", s, err)
	}
	if base64.StdEncoding.EncodeToString(raw) != s {
		return nil, fmt.Errorf("%q is not canonical base64", s)
	}
	if len(raw) != 32 {
		return nil, fmt.Errorf("%q is %d bytes, not 32 (ed25519)", s, len(raw))
	}
	return raw, nil
}

// publicPeer refuses a gentx memo that is not ID@HOST:PORT with a public
// host, mirroring scripts/ceremony.sh rule for rule: a lower-case 40-hex node
// id, a port in 1..65535, and a host that is a global IP (IPv4-mapped
// addresses judged as IPv4) or a fully qualified DNS name of valid labels
// whose last label is not one of the script's internal suffixes (nor under
// home.arpa). The script also resolves a name and refuses non-public
// answers; a test cannot rely on DNS, so that one step is the script's alone.
var (
	peerRE  = regexp.MustCompile(`^([0-9a-f]{40})@(.+):([0-9]{1,5})$`)
	labelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// internalTLDs is ceremony.sh's list, in its order.
	internalTLDs = []string{"localhost", "local", "internal", "lan", "home", "corp", "intranet", "test", "invalid", "example"}
)

func publicPeer(memo string) error {
	m := peerRE.FindStringSubmatch(memo)
	if m == nil {
		return fmt.Errorf("not <40-hex node id>@HOST:PORT")
	}
	host := m[2]
	if n, _ := strconv.Atoi(m[3]); n < 1 || n > 65535 {
		return fmt.Errorf("port %s is out of range", m[3])
	}
	bare := host
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		bare = host[1 : len(host)-1]
	}
	if ip, err := netip.ParseAddr(bare); err == nil {
		if !globalIP(ip.Unmap()) {
			return fmt.Errorf("host %s is not a public address", host)
		}
		return nil
	}
	name := strings.ToLower(strings.TrimRight(host, "."))
	labels := strings.Split(name, ".")
	if len(labels) < 2 || slices.Contains(internalTLDs, labels[len(labels)-1]) || strings.HasSuffix(name, ".home.arpa") {
		return fmt.Errorf("host %s is not a public DNS name", host)
	}
	for _, l := range labels {
		if !labelRE.MatchString(l) {
			return fmt.Errorf("host %s is not a public DNS name", host)
		}
	}
	return nil
}

// nonGlobal are the special-purpose ranges (RFC 6890 and successors) that are
// not reachable on the public internet, beyond what netip classifies.
var nonGlobal = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // CGNAT
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),  // documentation
	netip.MustParsePrefix("198.18.0.0/15"), // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("fc00::/7"),
}

func globalIP(ip netip.Addr) bool {
	if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() ||
		ip.IsMulticast() || ip.IsInterfaceLocalMulticast() || ip.IsLinkLocalMulticast() {
		return false
	}
	for _, p := range nonGlobal {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

type gentxDoc struct {
	Body struct {
		Memo     string `json:"memo"`
		Messages []struct {
			Type        string `json:"@type"`
			Description struct {
				Moniker string `json:"moniker"`
			} `json:"description"`
			ValidatorAddress string `json:"validator_address"`
			Pubkey           struct {
				Type string `json:"@type"`
				Key  string `json:"key"`
			} `json:"pubkey"`
			Value coin `json:"value"`
		} `json:"messages"`
	} `json:"body"`
	AuthInfo struct {
		SignerInfos []struct {
			PublicKey struct {
				Type string `json:"@type"`
				Key  string `json:"key"`
			} `json:"public_key"`
		} `json:"signer_infos"`
	} `json:"auth_info"`
}

type ceremonyGenesis struct {
	ChainID     string `json:"chain_id"`
	GenesisTime string `json:"genesis_time"`
	AppState    struct {
		Genutil struct {
			GenTxs []json.RawMessage `json:"gen_txs"`
		} `json:"genutil"`
		Auth struct {
			Accounts []struct {
				Type    string `json:"@type"`
				Address string `json:"address"`
			} `json:"accounts"`
		} `json:"auth"`
		Bank struct {
			Balances []struct {
				Address string `json:"address"`
			} `json:"balances"`
		} `json:"bank"`
	} `json:"app_state"`
}

// TestLaunchCeremony: the genesis is exactly one of two states, the
// placeholder (ceremony pending) or the launch genesis, never a mix. What
// holds in both is checked in both; what only the ceremony makes true is
// checked once it has run, and until then the test reports PENDING CEREMONY
// (a skip, or a failure with EARTH_REQUIRE_CEREMONY set, as scripts/ceremony.sh
// and a release build run it). The launch identities come from
// EARTH_CEREMONY_CONFIG; without it only what holds for any launch is checked.
func TestLaunchCeremony(t *testing.T) {
	g := readJSON[ceremonyGenesis](t, "genesis.json")
	accts := readJSON[accountsDoc](t, "genesis/accounts.json")
	launch := loadLaunchConfig(t)

	// Both states: one gentx with an ed25519 consensus key, signed by its
	// operator's own account, which genesis funds for the self-delegation.
	if len(g.AppState.Genutil.GenTxs) != 1 {
		t.Fatalf("%d gentxs; the launch genesis has exactly one", len(g.AppState.Genutil.GenTxs))
	}
	rawGenTx := g.AppState.Genutil.GenTxs[0]
	var tx gentxDoc
	if err := json.Unmarshal(rawGenTx, &tx); err != nil {
		t.Fatalf("gentx JSON: %v", err)
	}
	if len(tx.Body.Messages) != 1 || tx.Body.Messages[0].Type != "/cosmos.staking.v1beta1.MsgCreateValidator" {
		t.Fatalf("the gentx is not one MsgCreateValidator")
	}
	m := tx.Body.Messages[0]
	if m.Pubkey.Type != "/cosmos.crypto.ed25519.PubKey" {
		t.Errorf("gentx consensus key type %s, want ed25519", m.Pubkey.Type)
	}
	gentxKey, err := consensusKey(m.Pubkey.Key)
	if err != nil {
		t.Errorf("gentx consensus key: %v", err)
	}
	if launch != nil {
		want, _ := consensusKey(launch.ConsensusPubkey)
		if !bytes.Equal(gentxKey, want) {
			t.Errorf("gentx consensus key %s, want the launch key %s", m.Pubkey.Key, launch.ConsensusPubkey)
		}
		for _, used := range launch.UsedConsensusKeys {
			if u, _ := consensusKey(used); bytes.Equal(gentxKey, u) {
				t.Errorf("gentx consensus key %s signed an earlier chain (listed as %s)", m.Pubkey.Key, used)
			}
		}
	}
	_, valBz, err := bech32.DecodeAndConvert(m.ValidatorAddress)
	if err != nil {
		t.Fatalf("validator_address %q: %v", m.ValidatorAddress, err)
	}
	operator, err := bech32.ConvertAndEncode("earth", valBz)
	if err != nil {
		t.Fatal(err)
	}
	if len(tx.AuthInfo.SignerInfos) != 1 || tx.AuthInfo.SignerInfos[0].PublicKey.Type != "/cosmos.crypto.secp256k1.PubKey" {
		t.Fatalf("the gentx has no single secp256k1 signer")
	}
	pkBz, err := base64.StdEncoding.DecodeString(tx.AuthInfo.SignerInfos[0].PublicKey.Key)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := bech32.ConvertAndEncode("earth", (&secp256k1.PubKey{Key: pkBz}).Address())
	if err != nil {
		t.Fatal(err)
	}
	if signer != operator {
		t.Errorf("the gentx is signed by %s, not its operator %s", signer, operator)
	}

	// Verify the gentx's SIGN_MODE_DIRECT signature against g.ChainID so a
	// gentx copied from an earlier chain (e.g. earth-3 under earth-4) fails
	// ceremony checks before launch rather than failing InitChain at height 1.
	sigErr := verifyGentxDirectSig(rawGenTx, g.ChainID, pkBz)

	keyed := map[string]string{}
	for _, a := range accts.Keyed {
		keyed[a.Address] = a.Coins
	}
	if _, ok := keyed[operator]; !ok {
		t.Errorf("the gentx operator %s is not a keyed genesis account", operator)
	}
	inGenesis := map[string]bool{}
	for _, b := range g.AppState.Bank.Balances {
		inGenesis[b.Address] = true
	}

	if operator == placeholderOperator {
		// Pending: the placeholder gentx, moniker and genesis_time together,
		// so a half-run ceremony fails.
		if m.Description.Moniker != placeholderMoniker {
			t.Errorf("placeholder gentx but moniker %q: a partial ceremony", m.Description.Moniker)
		}
		if g.GenesisTime != placeholderGenesisTime {
			t.Errorf("placeholder gentx but genesis_time %s: a partial ceremony", g.GenesisTime)
		}
		if keyed[placeholderOperator] != placeholderValidatorCoins {
			t.Errorf("placeholder operator holds %s, want %s", keyed[placeholderOperator], placeholderValidatorCoins)
		}
		if launch != nil {
			// Exactly the placeholder set the launch file describes.
			want := append([]string{placeholderOperator}, launch.RemoveAccounts...)
			if len(accts.Keyed) != len(want) {
				t.Errorf("placeholder gentx with %d keyed accounts, want the placeholder set %v", len(accts.Keyed), want)
			}
			for _, a := range want {
				if _, ok := keyed[a]; !ok {
					t.Errorf("placeholder gentx but %s is missing from accounts.json: a partial ceremony", a)
				}
			}
			if _, ok := keyed[launch.Operator]; ok {
				t.Errorf("placeholder gentx but the launch operator is in accounts.json: a partial ceremony")
			}
		}
		msg := "PENDING CEREMONY: networks/genesis.json is the placeholder (gentx operator " + placeholderOperator + "). Run\n" +
			"  scripts/ceremony.sh --launch <launch.json> --genesis-time <RFC3339> --memo-peer ID@HOST:PORT --moniker NAME"
		if os.Getenv("EARTH_REQUIRE_CEREMONY") != "" {
			t.Fatal(msg)
		}
		t.Skip(msg)
	}

	// The launch genesis.
	if sigErr != nil {
		msg := fmt.Sprintf("PENDING CEREMONY: gentx signature does not verify for chain_id %q (%v). Re-run\n"+
			"  scripts/ceremony.sh --launch <launch.json> --genesis-time <RFC3339> --memo-peer ID@HOST:PORT --moniker NAME", g.ChainID, sigErr)
		if os.Getenv("EARTH_REQUIRE_CEREMONY") != "" {
			t.Fatal(msg)
		}
		t.Skip(msg)
	}
	if launch != nil && operator != launch.Operator {
		t.Fatalf("gentx operator %s is neither the placeholder %s nor the launch operator %s", operator, placeholderOperator, launch.Operator)
	}
	{
		gone := []string{placeholderOperator}
		if launch != nil {
			gone = append(gone, launch.RemoveAccounts...)
		}
		for _, a := range gone {
			if _, ok := keyed[a]; ok {
				t.Errorf("%s is in accounts.json of the launch genesis", a)
			}
			if inGenesis[a] {
				t.Errorf("%s holds a balance in the launch genesis", a)
			}
		}
		// Whatever the launch file listed (audit R7-C-3): the launch genesis
		// has one keyed account, the operator's. Every other placeholder
		// account (a devnet faucet, a hot wallet) had its key on a laptop.
		// Balances and auth accounts are the operator's and the module
		// accounts' only.
		for _, a := range accts.Keyed {
			if a.Address != operator {
				t.Errorf("keyed account %s besides the operator in the launch genesis: remove it (launch file remove_accounts)", a.Address)
			}
		}
		allowed := map[string]bool{operator: true}
		for _, mod := range accts.Modules {
			allowed[mod.Address] = true
		}
		for _, b := range g.AppState.Bank.Balances {
			if !allowed[b.Address] {
				t.Errorf("%s holds a balance in the launch genesis but is neither the operator nor a module account", b.Address)
			}
		}
		for _, acc := range g.AppState.Auth.Accounts {
			if acc.Type == "/cosmos.auth.v1beta1.BaseAccount" && acc.Address != operator {
				t.Errorf("auth account %s besides the operator in the launch genesis", acc.Address)
			}
		}
		// The memo is the launch genesis's only advertised peer, and the
		// moniker its validator's name: neither the placeholder's LAN peer
		// nor its devnet name (audit D-8).
		if m.Description.Moniker == placeholderMoniker {
			t.Errorf("the launch gentx keeps the placeholder moniker %q", placeholderMoniker)
		}
		if err := publicPeer(tx.Body.Memo); err != nil {
			t.Errorf("gentx memo %q: %v", tx.Body.Memo, err)
		}
		if keyed[operator] != placeholderValidatorCoins {
			t.Errorf("launch operator holds %s, want the placeholder's %s", keyed[operator], placeholderValidatorCoins)
		}
		if !inGenesis[operator] {
			t.Errorf("the launch operator holds nothing in genesis.json")
		}
		gt, err := time.Parse(time.RFC3339, g.GenesisTime)
		if err != nil {
			t.Fatalf("genesis_time %q: %v", g.GenesisTime, err)
		}
		pt, _ := time.Parse(time.RFC3339, placeholderGenesisTime)
		if !gt.After(pt) {
			t.Errorf("genesis_time %s is not after the placeholder's %s: the ceremony sets the launch instant", g.GenesisTime, placeholderGenesisTime)
		}
	}
}

func verifyGentxDirectSig(rawGenTx json.RawMessage, chainID string, pkBz []byte) error {
	ir := codectypes.NewInterfaceRegistry()
	cryptocodec.RegisterInterfaces(ir)
	stakingtypes.RegisterInterfaces(ir)
	cdc := codec.NewProtoCodec(ir)
	txCfg := authtx.NewTxConfig(cdc, authtx.DefaultSignModes)
	decoded, err := txCfg.TxJSONDecoder()(rawGenTx)
	if err != nil {
		return fmt.Errorf("decode gentx JSON: %w", err)
	}
	rawBz, err := txCfg.TxEncoder()(decoded)
	if err != nil {
		return fmt.Errorf("encode gentx protobuf: %w", err)
	}
	var txRaw txv1beta1.TxRaw
	if err := proto.Unmarshal(rawBz, &txRaw); err != nil {
		return fmt.Errorf("unmarshal TxRaw: %w", err)
	}
	if len(txRaw.Signatures) != 1 {
		return fmt.Errorf("expected 1 gentx signature, got %d", len(txRaw.Signatures))
	}
	var authInfo txv1beta1.AuthInfo
	if err := proto.Unmarshal(txRaw.AuthInfoBytes, &authInfo); err != nil {
		return fmt.Errorf("unmarshal AuthInfo: %w", err)
	}
	if len(authInfo.SignerInfos) != 1 {
		return fmt.Errorf("expected 1 gentx signer_info, got %d", len(authInfo.SignerInfos))
	}
	if authInfo.SignerInfos[0].Sequence != 0 {
		return fmt.Errorf("gentx signer sequence = %d, want 0", authInfo.SignerInfos[0].Sequence)
	}
	if authInfo.SignerInfos[0].ModeInfo.GetSingle().GetMode() != signing.SignMode_SIGN_MODE_DIRECT {
		return fmt.Errorf("gentx sign mode = %v, want SIGN_MODE_DIRECT", authInfo.SignerInfos[0].ModeInfo.GetSingle().GetMode())
	}
	signDoc := &txv1beta1.SignDoc{
		BodyBytes:     txRaw.BodyBytes,
		AuthInfoBytes: txRaw.AuthInfoBytes,
		ChainId:       chainID,
		AccountNumber: 0,
	}
	signBytes, err := proto.Marshal(signDoc)
	if err != nil {
		return fmt.Errorf("marshal SignDoc: %w", err)
	}
	pk := &secp256k1.PubKey{Key: pkBz}
	if !pk.VerifySignature(signBytes, txRaw.Signatures[0]) {
		return fmt.Errorf("invalid secp256k1 signature for chain_id %q", chainID)
	}
	return nil
}

func TestConsensusKeyCanonical(t *testing.T) {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i)
	}
	k := base64.StdEncoding.EncodeToString(raw) // ...Hh8=
	got, err := consensusKey(k)
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("consensusKey(%s) = %x, %v", k, got, err)
	}
	// The same 32 bytes with non-zero pad bits: Go's decoder accepts it.
	alt := k[:len(k)-2] + "9="
	if b, err := base64.StdEncoding.DecodeString(alt); err != nil || !bytes.Equal(b, raw) {
		t.Fatalf("expected %s to decode to the same bytes", alt)
	}
	for _, bad := range []string{alt, "AAAA", k + "AAAA", "not base64!", ""} {
		if _, err := consensusKey(bad); err == nil {
			t.Errorf("consensusKey(%q) accepted", bad)
		}
	}
}

func TestPublicPeer(t *testing.T) {
	id := strings.Repeat("ab", 20)
	for memo, want := range map[string]bool{
		id + "@8.8.8.8:26656":                       true,
		id + "@p2p.example.org:26656":               true,
		id + "@100.64.1.2:26656":                    false,
		id + "@192.168.0.2:26656":                   false,
		id + "@203.0.113.9:26656":                   false,
		id + "@[::ffff:10.0.0.1]:26656":             false,
		id + "@[2001:db8::1]:26656":                 false,
		id + "@node.local:26656":                    false,
		id + "@node:26656":                          false,
		id + "@8.8.8.8:0":                           false,
		strings.Repeat("zz", 20) + "@8.8.8.8:26656": false,
		strings.Repeat("AB", 20) + "@8.8.8.8:26656": false, // the script takes lower-case only
		id + "@node.intranet:26656":                 false,
		id + "@node.localhost:26656":                false,
		id + "@router.home.arpa:26656":              false,
		id + "@P2P.Example.Org.:26656":              true,
		id + "@bad_label.example.org:26656":         false,
		id + "@-x.example.org:26656":                false,
		id + "@[2606:4700::1111]:26656":             true,
		id + "@8.8.8.8:123456":                      false,
	} {
		if got := publicPeer(memo) == nil; got != want {
			t.Errorf("publicPeer(%q) = %v, want %v", memo, got, want)
		}
	}
}
