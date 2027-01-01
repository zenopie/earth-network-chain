package privacy

import (
	"bytes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	gfr "github.com/consensys/gnark-crypto/ecc/grumpkin/fr"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

// Note ciphertexts (pure Grumpkin DH + ZIP-212 rseed hardening).
//
// Every pool note derives both its commitment trapdoor rcm and its ephemeral
// Grumpkin DH secret esk from a single 32-byte rseed carried in the plaintext:
//
//	rcm = FrFromWideBytes(HKDF-SHA256(rseed, "earth.rcm.v2", FieldBytes(rho), 64))
//	esk = ScalarFromWideBytes(HKDF-SHA256(rseed, "earth.esk.v2", d || FieldBytes(rho), 64)) (1 if 0)
//	epk = CompressPoint([esk] * g_d)
//	shared = CompressPoint([esk] * pk_d) == CompressPoint([ivk] * epk_pt)
//
// Recipients trial-decrypt in O(1) using only ivk (one Grumpkin scalar mul per
// note, zero address lookup table), then enforce BOTH ZIP-212 epk consistency
// (CompressPoint([esk] * g_d) == epk) and note commitment equality before
// accepting a note.

const (
	// NoteVersion is the bundle output plaintext's leading byte.
	NoteVersion byte = 0x02
	// NoteMemoBytes is the Zcash ZIP-302 standard fixed memo length (512 bytes, zero padded).
	NoteMemoBytes = 512
	// NotePlaintextBytes is 1 + 11 (d) + 32 (asset) + 8 (value) + 32 (rho) + 32 (rseed) + 512 (memo) = 628.
	NotePlaintextBytes = 1 + DiversifierBytes + 32 + 8 + 32 + 32 + NoteMemoBytes
	// NoteCiphertextBytes is epk (32) + plaintext (628) + Poly1305 tag (16) = 676.
	NoteCiphertextBytes = 32 + NotePlaintextBytes + chacha20poly1305.Overhead

	// BlindNoteVersion is the value-blind plaintext's leading byte.
	BlindNoteVersion byte = 0x03
	// BlindNotePlaintextBytes is 1 + 11 (d) + 32 (rho) + 32 (rseed) + 512 (memo) = 588.
	BlindNotePlaintextBytes = 1 + DiversifierBytes + 32 + 32 + NoteMemoBytes
	// BlindNoteCiphertextBytes is epk (32) + plaintext (588) + Poly1305 tag (16) = 636.
	BlindNoteCiphertextBytes = 32 + BlindNotePlaintextBytes + chacha20poly1305.Overhead

	// StakeNoteVersion is the wallet stake plaintext's leading byte.
	StakeNoteVersion byte = 0x04
	// WalletStakePlaintextBytes is 1 + 32 + 8 + 32 + 32 + 32 + 8 + 8 = 153.
	WalletStakePlaintextBytes = 1 + 32 + 8 + 32 + 32 + 32 + 8 + 8
	// WalletStakeCiphertextBytes is epk (32) + plaintext (153) + Poly1305 tag (16) = 201.
	WalletStakeCiphertextBytes = 32 + WalletStakePlaintextBytes + chacha20poly1305.Overhead

	// OutPlaintextBytes is CompressPoint(pk_d) (32) + CompressPoint(auth_d) (32) + BigEndian32(esk) (32) = 96.
	OutPlaintextBytes = 32 + 32 + 32
	// OutCiphertextBytes is OutPlaintextBytes + Poly1305 tag = 112.
	OutCiphertextBytes = OutPlaintextBytes + chacha20poly1305.Overhead
)

var (
	rcmSalt       = []byte("earth.rcm.v2")
	eskSalt       = []byte("earth.esk.v2")
	noteSalt      = []byte("earth.note.v2")
	blindNoteSalt = []byte("earth.blind.v2")
	stakeNoteSalt = []byte("earth.stake.v3")
	outSalt       = []byte("earth.out.v2")
)

func hkdfExpand(ikm, salt, info []byte, n int) ([]byte, error) {
	out := make([]byte, n)
	if _, err := io.ReadFull(hkdf.New(sha256.New, ikm, salt, info), out); err != nil {
		return nil, err
	}
	return out, nil
}

// DeriveRcm derives the note commitment randomness rcm from (rseed, rho):
// FrFromWideBytes(HKDF-SHA256(rseed, "earth.rcm.v2", FieldBytes(rho), 64)).
func DeriveRcm(rseed [32]byte, rho fr.Element) fr.Element {
	wide, err := hkdfExpand(rseed[:], rcmSalt, FieldBytes(rho), 64)
	if err != nil {
		panic(err)
	}
	return FrFromWideBytes(wide)
}

// DeriveEsk derives the non-zero ephemeral Grumpkin DH secret esk from (rseed, d, rho):
// ScalarFromWideBytes(HKDF-SHA256(rseed, "earth.esk.v2", d || FieldBytes(rho), 64)) (1 if 0).
func DeriveEsk(rseed [32]byte, d [DiversifierBytes]byte, rho fr.Element) gfr.Element {
	info := make([]byte, 0, DiversifierBytes+32)
	info = append(info, d[:]...)
	info = append(info, FieldBytes(rho)...)
	wide, err := hkdfExpand(rseed[:], eskSalt, info, 64)
	if err != nil {
		panic(err)
	}
	s := ScalarFromWideBytes(wide)
	if s.IsZero() {
		s.SetOne()
	}
	return s
}

// ---- Bundle output ciphertext ("earth.note.v2", 676 bytes) ------------------

// NotePlaintext is a diversified pool note's opening.
type NotePlaintext struct {
	Diversifier [DiversifierBytes]byte
	AssetID     fr.Element // AssetID(denom)
	Value       uint64
	Rho         fr.Element
	Rseed       [32]byte
	Memo        [NoteMemoBytes]byte
}

// Rcm derives the note's commitment randomness from Rseed and Rho.
func (n NotePlaintext) Rcm() fr.Element { return DeriveRcm(n.Rseed, n.Rho) }

// Esk derives the note's ephemeral DH scalar from Rseed, Diversifier, and Rho.
func (n NotePlaintext) Esk() gfr.Element { return DeriveEsk(n.Rseed, n.Diversifier, n.Rho) }

// CM is the commitment of this note for diversified owner commitment dpk.
func (n NotePlaintext) CM(dpk fr.Element) fr.Element {
	return CM(n.AssetID, n.Value, PC(dpk, n.Rho, n.Rcm()))
}

func (n NotePlaintext) bytes() []byte {
	b := make([]byte, 0, NotePlaintextBytes)
	b = append(b, NoteVersion)
	b = append(b, n.Diversifier[:]...)
	b = append(b, FieldBytes(n.AssetID)...)
	b = binary.BigEndian.AppendUint64(b, n.Value)
	b = append(b, FieldBytes(n.Rho)...)
	b = append(b, n.Rseed[:]...)
	return append(b, n.Memo[:]...)
}

func parseNotePlaintext(b []byte) (NotePlaintext, error) {
	var n NotePlaintext
	if len(b) != NotePlaintextBytes || b[0] != NoteVersion {
		return n, errors.New("note: unknown plaintext version or length")
	}
	copy(n.Diversifier[:], b[1:12])
	var err error
	if n.AssetID, err = FieldFromBytes(b[12:44]); err != nil {
		return n, err
	}
	n.Value = binary.BigEndian.Uint64(b[44:52])
	if n.Rho, err = FieldFromBytes(b[52:84]); err != nil {
		return n, err
	}
	copy(n.Rseed[:], b[84:116])
	copy(n.Memo[:], b[116:116+NoteMemoBytes])
	return n, nil
}

func noteAEAD(salt, shared, epk []byte, cm *fr.Element) (cipher.AEAD, error) {
	var info []byte
	if cm != nil {
		info = make([]byte, 0, 64)
		info = append(info, epk...)
		info = append(info, FieldBytes(*cm)...)
	} else {
		info = epk
	}
	key, err := hkdfExpand(shared, salt, info, chacha20poly1305.KeySize)
	if err != nil {
		return nil, err
	}
	return chacha20poly1305.New(key)
}

// EncryptNote encrypts n (whose commitment is cm) to the diversified address to.
// n.Diversifier must equal to.Diversifier; esk is derived from (n.Rseed, d, n.Rho).
func EncryptNote(n NotePlaintext, cm fr.Element, to ShieldedAddress) ([]byte, error) {
	if n.Diversifier != to.Diversifier {
		return nil, errors.New("note: plaintext diversifier does not match recipient address")
	}
	pkD, err := DecompressPoint(to.PkD[:])
	if err != nil {
		return nil, fmt.Errorf("note: recipient pk_d: %w", err)
	}
	gD := DiversifyBase(to.Diversifier)
	esk := n.Esk()
	epk, err := CompressPoint(Mul(gD, esk))
	if err != nil {
		return nil, err
	}
	shared, err := CompressPoint(Mul(pkD, esk))
	if err != nil {
		return nil, err
	}
	aead, err := noteAEAD(noteSalt, shared[:], epk[:], &cm)
	if err != nil {
		return nil, err
	}
	return aead.Seal(epk[:], make([]byte, chacha20poly1305.NonceSize), n.bytes(), nil), nil
}

// DummyNoteCiphertext produces a 676-byte ciphertext indistinguishable from a
// real bundle output ciphertext, using epk = CompressPoint([esk] * G_SPEND).
func DummyNoteCiphertext(esk gfr.Element, key [32]byte) ([]byte, error) {
	if esk.IsZero() {
		return nil, errors.New("note: zero dummy esk")
	}
	epk, err := CompressPoint(Mul(GSpend, esk))
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.New(key[:])
	if err != nil {
		return nil, err
	}
	return aead.Seal(epk[:], make([]byte, chacha20poly1305.NonceSize), make([]byte, NotePlaintextBytes), nil), nil
}

// DecryptNote opens a 676-byte bundle output ciphertext in O(1) using only ivk,
// enforcing ZIP-212 epk consistency (CompressPoint([esk] * g_d) == epk) AND
// commitment equality (CM == cm) before returning the opening.
func DecryptNote(ct []byte, cm fr.Element, ivk fr.Element) (NotePlaintext, error) {
	if len(ct) != NoteCiphertextBytes {
		return NotePlaintext{}, errors.New("note: wrong ciphertext length")
	}
	if ivk.IsZero() {
		return NotePlaintext{}, ErrZeroIVK
	}
	epkPt, err := DecompressPoint(ct[:32])
	if err != nil {
		return NotePlaintext{}, errors.New("note: bad epk")
	}
	shared, err := CompressPoint(Mul(epkPt, ScalarFromField(ivk)))
	if err != nil {
		return NotePlaintext{}, err
	}
	aead, err := noteAEAD(noteSalt, shared[:], ct[:32], &cm)
	if err != nil {
		return NotePlaintext{}, err
	}
	pt, err := aead.Open(nil, make([]byte, chacha20poly1305.NonceSize), ct[32:], nil)
	if err != nil {
		return NotePlaintext{}, errors.New("note: not ours")
	}
	n, err := parseNotePlaintext(pt)
	if err != nil {
		return NotePlaintext{}, err
	}
	gD := DiversifyBase(n.Diversifier)
	wantEpk, err := CompressPoint(Mul(gD, n.Esk()))
	if err != nil || !bytes.Equal(wantEpk[:], ct[:32]) {
		return NotePlaintext{}, errors.New("note: epk mismatch (ZIP-212 check failed)")
	}
	pkD, err := DiversifyPK(gD, ivk)
	if err != nil {
		return NotePlaintext{}, err
	}
	gx, gy := XY(gD)
	px, py := XY(pkD)
	dpk := DiversifiedOwnerPK(gx, gy, px, py)
	if n.CM(dpk) != cm {
		return NotePlaintext{}, errors.New("note: commitment mismatch")
	}
	return n, nil
}

// ---- Value-blind ciphertext ("earth.blind.v2", 636 bytes) -------------------

// BlindNote is a value-blind note opening (without asset or value, which the
// chain supplies when minting).
type BlindNote struct {
	Diversifier [DiversifierBytes]byte
	Rho         fr.Element
	Rseed       [32]byte
	Memo        [NoteMemoBytes]byte
}

// Rcm derives the note's commitment randomness from Rseed and Rho.
func (n BlindNote) Rcm() fr.Element { return DeriveRcm(n.Rseed, n.Rho) }

// Esk derives the note's ephemeral DH scalar from Rseed, Diversifier, and Rho.
func (n BlindNote) Esk() gfr.Element { return DeriveEsk(n.Rseed, n.Diversifier, n.Rho) }

// PC is the note's owner commitment for diversified owner commitment dpk.
func (n BlindNote) PC(dpk fr.Element) fr.Element { return PC(dpk, n.Rho, n.Rcm()) }

func (n BlindNote) bytes() []byte {
	b := make([]byte, 0, BlindNotePlaintextBytes)
	b = append(b, BlindNoteVersion)
	b = append(b, n.Diversifier[:]...)
	b = append(b, FieldBytes(n.Rho)...)
	b = append(b, n.Rseed[:]...)
	return append(b, n.Memo[:]...)
}

func parseBlindNotePlaintext(b []byte) (BlindNote, error) {
	var n BlindNote
	if len(b) != BlindNotePlaintextBytes || b[0] != BlindNoteVersion {
		return n, errors.New("blind note: unknown plaintext version or length")
	}
	copy(n.Diversifier[:], b[1:12])
	var err error
	if n.Rho, err = FieldFromBytes(b[12:44]); err != nil {
		return n, err
	}
	copy(n.Rseed[:], b[44:76])
	copy(n.Memo[:], b[76:76+NoteMemoBytes])
	return n, nil
}

// EncryptBlindNote encrypts n's secrets to the diversified address to.
func EncryptBlindNote(n BlindNote, to ShieldedAddress) ([]byte, error) {
	if n.Diversifier != to.Diversifier {
		return nil, errors.New("blind note: plaintext diversifier does not match recipient address")
	}
	pkD, err := DecompressPoint(to.PkD[:])
	if err != nil {
		return nil, fmt.Errorf("blind note: recipient pk_d: %w", err)
	}
	gD := DiversifyBase(to.Diversifier)
	esk := n.Esk()
	epk, err := CompressPoint(Mul(gD, esk))
	if err != nil {
		return nil, err
	}
	shared, err := CompressPoint(Mul(pkD, esk))
	if err != nil {
		return nil, err
	}
	aead, err := noteAEAD(blindNoteSalt, shared[:], epk[:], nil)
	if err != nil {
		return nil, err
	}
	return aead.Seal(epk[:], make([]byte, chacha20poly1305.NonceSize), n.bytes(), nil), nil
}

// DecryptBlindNote opens a 636-byte value-blind ciphertext in O(1) using only
// ivk, enforcing ZIP-212 epk consistency (CompressPoint([esk] * g_d) == epk).
// Callers must still verify CM(asset, value, n.PC(dpk)) == cm against the
// asset, value, and commitment published by the chain.
func DecryptBlindNote(ct []byte, ivk fr.Element) (BlindNote, error) {
	if len(ct) != BlindNoteCiphertextBytes {
		return BlindNote{}, errors.New("blind note: wrong ciphertext length")
	}
	if ivk.IsZero() {
		return BlindNote{}, ErrZeroIVK
	}
	epkPt, err := DecompressPoint(ct[:32])
	if err != nil {
		return BlindNote{}, errors.New("blind note: bad epk")
	}
	shared, err := CompressPoint(Mul(epkPt, ScalarFromField(ivk)))
	if err != nil {
		return BlindNote{}, err
	}
	aead, err := noteAEAD(blindNoteSalt, shared[:], ct[:32], nil)
	if err != nil {
		return BlindNote{}, err
	}
	pt, err := aead.Open(nil, make([]byte, chacha20poly1305.NonceSize), ct[32:], nil)
	if err != nil {
		return BlindNote{}, errors.New("blind note: not ours")
	}
	n, err := parseBlindNotePlaintext(pt)
	if err != nil {
		return BlindNote{}, err
	}
	gD := DiversifyBase(n.Diversifier)
	wantEpk, err := CompressPoint(Mul(gD, n.Esk()))
	if err != nil || !bytes.Equal(wantEpk[:], ct[:32]) {
		return BlindNote{}, errors.New("blind note: epk mismatch (ZIP-212 check failed)")
	}
	return n, nil
}

// ---- Wallet stake ciphertext ("earth.stake.v3", 201 bytes) ------------------

// StakeNotePlaintext is a wallet-encrypted stake note opening.
type StakeNotePlaintext struct {
	AssetID  fr.Element
	Amount   uint64
	Rho      fr.Element
	Rcm      fr.Element
	MoveKey  fr.Element
	MoveTime uint64
	Exposed  uint64
}

// CM computes the stake note commitment for ownerPK.
func (n StakeNotePlaintext) CM(ownerPK fr.Element) fr.Element {
	var label fr.Element
	if !n.MoveKey.IsZero() || n.MoveTime != 0 || n.Exposed != 0 {
		label = StakeLabel(n.MoveKey, n.MoveTime, n.Exposed)
	}
	return StakeCM(n.AssetID, n.Amount, StakePC(ownerPK, n.Rho, n.Rcm), label)
}

func (n StakeNotePlaintext) bytes() []byte {
	b := make([]byte, 0, WalletStakePlaintextBytes)
	b = append(b, StakeNoteVersion)
	b = append(b, FieldBytes(n.AssetID)...)
	b = binary.BigEndian.AppendUint64(b, n.Amount)
	b = append(b, FieldBytes(n.Rho)...)
	b = append(b, FieldBytes(n.Rcm)...)
	b = append(b, FieldBytes(n.MoveKey)...)
	b = binary.BigEndian.AppendUint64(b, n.MoveTime)
	return binary.BigEndian.AppendUint64(b, n.Exposed)
}

func parseStakeNotePlaintext(b []byte) (StakeNotePlaintext, error) {
	var n StakeNotePlaintext
	if len(b) != WalletStakePlaintextBytes || b[0] != StakeNoteVersion {
		return n, errors.New("stake note: unknown plaintext version or length")
	}
	var err error
	if n.AssetID, err = FieldFromBytes(b[1:33]); err != nil {
		return n, err
	}
	n.Amount = binary.BigEndian.Uint64(b[33:41])
	if n.Rho, err = FieldFromBytes(b[41:73]); err != nil {
		return n, err
	}
	if n.Rcm, err = FieldFromBytes(b[73:105]); err != nil {
		return n, err
	}
	if n.MoveKey, err = FieldFromBytes(b[105:137]); err != nil {
		return n, err
	}
	n.MoveTime = binary.BigEndian.Uint64(b[137:145])
	n.Exposed = binary.BigEndian.Uint64(b[145:153])
	return n, nil
}

// EncryptStakeNote encrypts a stake note to pkStake = [ivk] * G_STAKE using
// ephemeral scalar esk under "earth.stake.v3" (201 bytes).
func EncryptStakeNote(n StakeNotePlaintext, cm fr.Element, pkStake Point, esk gfr.Element) ([]byte, error) {
	if esk.IsZero() {
		return nil, errors.New("stake note: zero esk")
	}
	if pkStake.IsInfinity() || !pkStake.IsOnCurve() {
		return nil, ErrNotOnCurve
	}
	epk, err := CompressPoint(Mul(GStake, esk))
	if err != nil {
		return nil, err
	}
	shared, err := CompressPoint(Mul(pkStake, esk))
	if err != nil {
		return nil, err
	}
	aead, err := noteAEAD(stakeNoteSalt, shared[:], epk[:], &cm)
	if err != nil {
		return nil, err
	}
	return aead.Seal(epk[:], make([]byte, chacha20poly1305.NonceSize), n.bytes(), nil), nil
}

// DecryptStakeNote opens a 201-byte wallet stake ciphertext under ivk.
// Callers with ownerPK must still verify n.CM(ownerPK) == cm.
func DecryptStakeNote(ct []byte, cm fr.Element, ivk fr.Element) (StakeNotePlaintext, error) {
	if len(ct) != WalletStakeCiphertextBytes {
		return StakeNotePlaintext{}, errors.New("stake note: wrong ciphertext length")
	}
	if ivk.IsZero() {
		return StakeNotePlaintext{}, ErrZeroIVK
	}
	epkPt, err := DecompressPoint(ct[:32])
	if err != nil {
		return StakeNotePlaintext{}, errors.New("stake note: bad epk")
	}
	shared, err := CompressPoint(Mul(epkPt, ScalarFromField(ivk)))
	if err != nil {
		return StakeNotePlaintext{}, err
	}
	aead, err := noteAEAD(stakeNoteSalt, shared[:], ct[:32], &cm)
	if err != nil {
		return StakeNotePlaintext{}, err
	}
	pt, err := aead.Open(nil, make([]byte, chacha20poly1305.NonceSize), ct[32:], nil)
	if err != nil {
		return StakeNotePlaintext{}, errors.New("stake note: not ours")
	}
	return parseStakeNotePlaintext(pt)
}

// ---- Outgoing viewing ciphertext ("earth.out.v2", 112 bytes) ----------------

func outKey(ovk [32]byte, cm fr.Element, cvBytes []byte, epk []byte) ([]byte, error) {
	if len(cvBytes) != 64 || len(epk) != 32 {
		return nil, errors.New("out_ciphertext: cv must be 64 bytes and epk 32 bytes")
	}
	info := make([]byte, 0, 32+64+32)
	info = append(info, FieldBytes(cm)...)
	info = append(info, cvBytes...)
	info = append(info, epk...)
	return hkdfExpand(ovk[:], outSalt, info, chacha20poly1305.KeySize)
}

// EncryptOutCiphertext encrypts (CompressPoint(pk_d) || CompressPoint(auth_d) || BigEndian32(esk))
// under ovk bound to (cm, cv, epk).
func EncryptOutCiphertext(ovk [32]byte, recipientPkD, recipientAuthD [32]byte, esk gfr.Element, cm fr.Element, cvBytes []byte, epk []byte) ([]byte, error) {
	if _, err := DecompressPoint(recipientPkD[:]); err != nil {
		return nil, fmt.Errorf("out_ciphertext: recipient pk_d: %w", err)
	}
	if _, err := DecompressPoint(recipientAuthD[:]); err != nil {
		return nil, fmt.Errorf("out_ciphertext: recipient auth_d: %w", err)
	}
	if esk.IsZero() {
		return nil, errors.New("out_ciphertext: zero esk")
	}
	key, err := outKey(ovk, cm, cvBytes, epk)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	eskBytes := esk.Bytes()
	pt := make([]byte, 0, OutPlaintextBytes)
	pt = append(pt, recipientPkD[:]...)
	pt = append(pt, recipientAuthD[:]...)
	pt = append(pt, eskBytes[:]...)
	return aead.Seal(nil, make([]byte, chacha20poly1305.NonceSize), pt, nil), nil
}

// DecryptOutCiphertext opens a 112-byte out_ciphertext under ovk.
func DecryptOutCiphertext(ovk [32]byte, outCt []byte, cm fr.Element, cvBytes []byte, epk []byte) (recipientPkD, recipientAuthD [32]byte, esk gfr.Element, err error) {
	if len(outCt) != OutCiphertextBytes {
		return recipientPkD, recipientAuthD, esk, errors.New("out_ciphertext: wrong length")
	}
	key, err := outKey(ovk, cm, cvBytes, epk)
	if err != nil {
		return recipientPkD, recipientAuthD, esk, err
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return recipientPkD, recipientAuthD, esk, err
	}
	pt, err := aead.Open(nil, make([]byte, chacha20poly1305.NonceSize), outCt, nil)
	if err != nil || len(pt) != OutPlaintextBytes {
		return recipientPkD, recipientAuthD, esk, errors.New("out_ciphertext: not ours")
	}
	if _, err := DecompressPoint(pt[:32]); err != nil {
		return recipientPkD, recipientAuthD, esk, errors.New("out_ciphertext: invalid recipient pk_d")
	}
	if _, err := DecompressPoint(pt[32:64]); err != nil {
		return recipientPkD, recipientAuthD, esk, errors.New("out_ciphertext: invalid recipient auth_d")
	}
	if err := esk.SetBytesCanonical(pt[64:96]); err != nil || esk.IsZero() {
		return recipientPkD, recipientAuthD, esk, errors.New("out_ciphertext: invalid esk scalar")
	}
	copy(recipientPkD[:], pt[:32])
	copy(recipientAuthD[:], pt[32:64])
	return recipientPkD, recipientAuthD, esk, nil
}

// DecryptNoteWithEsk opens a 676-byte bundle output ciphertext using the
// sender's ephemeral scalar esk and recipient's compressed (pk_d, auth_d)
// (used by OVK recovery and erthpay1... payment disclosure verification).
// Enforces ZIP-212 esk consistency, epk == CompressPoint([esk] * g_d), and
// cm == CM(...), returning the verified plaintext and complete ShieldedAddress.
func DecryptNoteWithEsk(ct []byte, cm fr.Element, recipientPkD, recipientAuthD [32]byte, esk gfr.Element) (NotePlaintext, ShieldedAddress, error) {
	if len(ct) != NoteCiphertextBytes {
		return NotePlaintext{}, ShieldedAddress{}, errors.New("note: wrong ciphertext length")
	}
	if esk.IsZero() {
		return NotePlaintext{}, ShieldedAddress{}, errors.New("note: zero esk")
	}
	pkD, err := DecompressPoint(recipientPkD[:])
	if err != nil {
		return NotePlaintext{}, ShieldedAddress{}, fmt.Errorf("note: recipient pk_d: %w", err)
	}
	if _, err := DecompressPoint(recipientAuthD[:]); err != nil {
		return NotePlaintext{}, ShieldedAddress{}, fmt.Errorf("note: recipient auth_d: %w", err)
	}
	shared, err := CompressPoint(Mul(pkD, esk))
	if err != nil {
		return NotePlaintext{}, ShieldedAddress{}, err
	}
	aead, err := noteAEAD(noteSalt, shared[:], ct[:32], &cm)
	if err != nil {
		return NotePlaintext{}, ShieldedAddress{}, err
	}
	pt, err := aead.Open(nil, make([]byte, chacha20poly1305.NonceSize), ct[32:], nil)
	if err != nil {
		return NotePlaintext{}, ShieldedAddress{}, errors.New("note: decryption failed")
	}
	n, err := parseNotePlaintext(pt)
	if err != nil {
		return NotePlaintext{}, ShieldedAddress{}, err
	}
	if n.Esk() != esk {
		return NotePlaintext{}, ShieldedAddress{}, errors.New("note: esk does not match rseed derivation")
	}
	gD := DiversifyBase(n.Diversifier)
	wantEpk, err := CompressPoint(Mul(gD, esk))
	if err != nil || !bytes.Equal(wantEpk[:], ct[:32]) {
		return NotePlaintext{}, ShieldedAddress{}, errors.New("note: esk does not match ciphertext epk")
	}
	gx, gy := XY(gD)
	px, py := XY(pkD)
	dpk := DiversifiedOwnerPK(gx, gy, px, py)
	if n.CM(dpk) != cm {
		return NotePlaintext{}, ShieldedAddress{}, errors.New("note: commitment mismatch")
	}
	return n, ShieldedAddress{Diversifier: n.Diversifier, PkD: recipientPkD, AuthD: recipientAuthD}, nil
}
