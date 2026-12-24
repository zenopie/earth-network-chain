package certs

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func makeTestCertDER(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test-dsc", Country: []string{"US"}},
		NotBefore:    time.Unix(1_700_000_000, 0),
		NotAfter:     time.Unix(1_900_000_000, 0),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return der
}

// TestParseCertRejectsTrailingBytes verifies CH-M1: ParseCert rejects trailing
// ASN.1 bytes both after the outer Certificate SEQUENCE and inside the outer
// SEQUENCE after signatureValue.
func TestParseCertRejectsTrailingBytes(t *testing.T) {
	der := makeTestCertDER(t)
	_, err := ParseCert(der)
	require.NoError(t, err, "canonical DER must parse")

	// 1. Trailing byte outside the outer SEQUENCE.
	withOuterTrailing := append(append([]byte(nil), der...), 0x00)
	_, err = ParseCert(withOuterTrailing)
	require.Error(t, err)
	require.Contains(t, err.Error(), "trailing bytes after certificate")

	// 2. Trailing byte inside the outer SEQUENCE (bump the outer SEQUENCE
	// length by 2 and append an ASN.1 NULL tag).
	inner := make([]byte, 0, len(der)+2)
	require.Equal(t, byte(0x30), der[0])
	switch der[1] {
	case 0x82:
		origLen := int(der[2])<<8 | int(der[3])
		newLen := origLen + 2
		inner = append(inner, 0x30, 0x82, byte(newLen>>8), byte(newLen&0xff))
		inner = append(inner, der[4:]...)
		inner = append(inner, 0x05, 0x00)
	case 0x81:
		origLen := int(der[2])
		newLen := origLen + 2
		require.Less(t, newLen, 256)
		inner = append(inner, 0x30, 0x81, byte(newLen))
		inner = append(inner, der[3:]...)
		inner = append(inner, 0x05, 0x00)
	default:
		t.Fatalf("unexpected DER length byte 0x%x", der[1])
	}
	_, err = ParseCert(inner)
	require.Error(t, err)
	require.Contains(t, err.Error(), "trailing bytes inside certificate")
}
