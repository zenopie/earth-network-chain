package certs

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/cryptobyte"
	cbasn1 "golang.org/x/crypto/cryptobyte/asn1"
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

// TestStrictASN1RejectsStuffing verifies R2-M1-A:
//   - Non-PSS signatureAlgorithm with non-NULL stuffed parameters is rejected.
//   - Non-octet-aligned signatureValue BIT STRING is rejected.
//   - Trailing bytes inside or outside an ECDSA signature SEQUENCE are rejected.
//   - Trailing bytes inside or outside RSASSA-PSS-params are rejected.
func TestStrictASN1RejectsStuffing(t *testing.T) {
	der := makeTestCertDER(t)

	// Unpack outer Certificate { tbs, sigAlgo, sigValue }.
	in := cryptobyte.String(der)
	var cert, tbs, sigAlgo, sigBitsRaw cryptobyte.String
	require.True(t, in.ReadASN1(&cert, cbasn1.SEQUENCE))
	require.True(t, cert.ReadASN1Element(&tbs, cbasn1.SEQUENCE))
	require.True(t, cert.ReadASN1(&sigAlgo, cbasn1.SEQUENCE))
	require.True(t, cert.ReadASN1(&sigBitsRaw, cbasn1.BIT_STRING))
	var sigOID asn1.ObjectIdentifier
	require.True(t, sigAlgo.ReadASN1ObjectIdentifier(&sigOID))

	// 1. Stuffed non-NULL parameters on non-PSS signatureAlgorithm.
	var b1 cryptobyte.Builder
	b1.AddASN1(cbasn1.SEQUENCE, func(c *cryptobyte.Builder) {
		c.AddBytes(tbs)
		c.AddASN1(cbasn1.SEQUENCE, func(a *cryptobyte.Builder) {
			a.AddASN1ObjectIdentifier(sigOID)
			a.AddASN1OctetString([]byte("stuffed-garbage-payload"))
		})
		c.AddASN1(cbasn1.BIT_STRING, func(s *cryptobyte.Builder) {
			s.AddBytes(sigBitsRaw)
		})
	})
	stuffedDER, err := b1.Bytes()
	require.NoError(t, err)
	_, err = ParseCert(stuffedDER)
	require.Error(t, err)
	require.Contains(t, err.Error(), "non-NULL signatureAlgorithm parameters")

	// 2. Non-octet-aligned signatureValue BIT STRING (unused-bits byte = 1,
	// last bit cleared so ReadASN1BitString parses it and our alignment check rejects it).
	badBits := append([]byte(nil), sigBitsRaw...)
	require.Greater(t, len(badBits), 1)
	badBits[0] = 1
	badBits[len(badBits)-1] &^= 1
	var b2 cryptobyte.Builder
	b2.AddASN1(cbasn1.SEQUENCE, func(c *cryptobyte.Builder) {
		c.AddBytes(tbs)
		c.AddASN1(cbasn1.SEQUENCE, func(a *cryptobyte.Builder) {
			a.AddASN1ObjectIdentifier(sigOID)
		})
		c.AddASN1(cbasn1.BIT_STRING, func(s *cryptobyte.Builder) {
			s.AddBytes(badBits)
		})
	})
	badBitsDER, err := b2.Bytes()
	require.NoError(t, err)
	_, err = ParseCert(badBitsDER)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not octet-aligned")

	// 3. Trailing bytes outside and inside ECDSA signature SEQUENCE.
	var ecdsaB cryptobyte.Builder
	ecdsaB.AddASN1(cbasn1.SEQUENCE, func(s *cryptobyte.Builder) {
		s.AddASN1BigInt(big.NewInt(123))
		s.AddASN1BigInt(big.NewInt(456))
	})
	goodSig, err := ecdsaB.Bytes()
	require.NoError(t, err)
	_, _, err = parseECDSASig(goodSig)
	require.NoError(t, err)

	_, _, err = parseECDSASig(append(append([]byte(nil), goodSig...), 0x00))
	require.Error(t, err, "trailing byte after ECDSA sig SEQUENCE must fail")

	var ecdsaInner cryptobyte.Builder
	ecdsaInner.AddASN1(cbasn1.SEQUENCE, func(s *cryptobyte.Builder) {
		s.AddASN1BigInt(big.NewInt(123))
		s.AddASN1BigInt(big.NewInt(456))
		s.AddASN1BigInt(big.NewInt(789))
	})
	badInnerSig, err := ecdsaInner.Bytes()
	require.NoError(t, err)
	_, _, err = parseECDSASig(badInnerSig)
	require.Error(t, err, "extra element inside ECDSA sig SEQUENCE must fail")

	// 4. Trailing bytes outside and inside RSASSA-PSS-params.
	var pssOuter cryptobyte.Builder
	pssOuter.AddASN1(cbasn1.SEQUENCE, func(_ *cryptobyte.Builder) {})
	goodPSS, err := pssOuter.Bytes()
	require.NoError(t, err)
	_, err = pssHash(goodPSS)
	require.NoError(t, err)
	_, err = pssHash(append(append([]byte(nil), goodPSS...), 0x00))
	require.Error(t, err, "trailing byte after RSASSA-PSS-params must fail")

	var pssInner cryptobyte.Builder
	pssInner.AddASN1(cbasn1.SEQUENCE, func(s *cryptobyte.Builder) {
		s.AddASN1OctetString([]byte("junk"))
	})
	badPSSInner, err := pssInner.Bytes()
	require.NoError(t, err)
	_, err = pssHash(badPSSInner)
	require.Error(t, err, "trailing element inside RSASSA-PSS-params must fail")
}
