package types

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/earth-network/earth/zk/privacy"
)

// A handle's shielded address is bound by its bytes, and its text must be
// canonical: an uppercase re-spelling is refused. A bind names a handle and
// an address, a release neither.
func TestHandleAddressCanonical(t *testing.T) {
	var d [privacy.DiversifierBytes]byte
	d[0] = 7
	pkD, err := privacy.DiversifyPK(privacy.DiversifyBase(d), privacy.U64(9))
	require.NoError(t, err)
	msgPK, err := privacy.MsgAuthKey(privacy.ScalarU64(13))
	require.NoError(t, err)
	authD, err := privacy.DiversifyAuthPK(msgPK, [32]byte{1, 2, 3}, d)
	require.NoError(t, err)
	a, err := privacy.NewShieldedAddress(d, pkD, authD)
	require.NoError(t, err)
	addr := a.Encode()
	mem := Membership{Root: make([]byte, 32), Nullifier: make([]byte, 32)}
	_, err = (&MsgBindHandle{Handle: "alice", Address: strings.ToUpper(addr), Membership: mem}).SighashFields(nil)
	require.ErrorContains(t, err, "canonical")
	f, err := (&MsgBindHandle{Handle: "alice", Address: addr, Membership: mem}).SighashFields(nil)
	require.NoError(t, err)
	require.Len(t, f, 7)
	// Mutating auth_d MUST change sighash field index 3 (relayers cannot swap signing key)
	msgPK2, err := privacy.MsgAuthKey(privacy.ScalarU64(14))
	require.NoError(t, err)
	authD2, err := privacy.DiversifyAuthPK(msgPK2, [32]byte{1, 2, 3}, d)
	require.NoError(t, err)
	a2, err := privacy.NewShieldedAddress(d, pkD, authD2)
	require.NoError(t, err)
	f2, err := (&MsgBindHandle{Handle: "alice", Address: a2.Encode(), Membership: mem}).SighashFields(nil)
	require.NoError(t, err)
	require.NotEqual(t, f[3], f2[3])
	require.ErrorContains(t, (&MsgBindHandle{Handle: "alice"}).ValidateBasic(), "a bind names a handle and an address")
	require.ErrorContains(t, (&MsgBindHandle{Address: addr}).ValidateBasic(), "a bind names a handle and an address")
	require.ErrorContains(t, (&MsgBindHandle{Handle: "Alice", Address: addr}).ValidateBasic(), "only a-z")
}

// A registration's affiliate: none (0), or H(TAG_AFFILIATE, Bytes(handle))
// for a well-formed handle; the field binds the handle.
func TestRegisterAffiliateField(t *testing.T) {
	none, err := (&MsgRegister{}).AffiliateField()
	require.NoError(t, err)
	require.True(t, none.IsZero())
	full := &MsgRegister{AffiliateHandle: "alice"}
	f, err := full.AffiliateField()
	require.NoError(t, err)
	require.False(t, f.IsZero())
	require.Equal(t, privacy.AffiliateField("alice"), f)
	_, err = (&MsgRegister{AffiliateHandle: "Alice"}).AffiliateField()
	require.Error(t, err)
	g, err := (&MsgRegister{AffiliateHandle: "bob"}).AffiliateField()
	require.NoError(t, err)
	require.NotEqual(t, f, g)
}

func TestHandleFormat(t *testing.T) {
	for _, ok := range []string{"abc", "alice-2", "a1b2c3", "x-y-z", "0123456789abcdefghijklmnopqrstuv"} {
		require.NoError(t, ValidateHandle(ok), ok)
	}
	for _, bad := range []string{"", "ab", "Alice", "-abc", "abc-", "a_b", "a b", "ålice", "0123456789abcdefghijklmnopqrstuvw"} {
		require.Error(t, ValidateHandle(bad), bad)
	}
}
