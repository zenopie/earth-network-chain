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
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/curve25519"
	"golang.org/x/crypto/hkdf"
)

// Note ciphertexts ("earth note v1"). The chain treats a ciphertext as opaque
// bytes of a fixed length, bound into the signal so a relay cannot swap it;
// this is the layout every wallet and tool writes:
//
//	ct    = epk (32) || ChaCha20-Poly1305(key, nonce = 12 zero bytes, aad = none, pt)
//	key   = HKDF-SHA256(ikm = X25519(esk, ek_pub), salt = "earth.note.v1", info = epk || cm)
//	pt    = 0x01 || asset_id (32) || value (u64 BE) || rho (32) || rcm (32) || memo (64)
//
// 217 bytes for every note. esk is a fresh X25519 key per note, so the fixed
// nonce never repeats under one key; cm (the note's commitment, which the
// chain publishes beside the ciphertext) in info binds the ciphertext to its
// note, so a ciphertext cannot be replayed onto another output. The recipient
// opens it with ek (the secret behind ek_pub) and the cm at that position;
// pc is then recomputed from owner_pk, rho and rcm and cm checked, so a note
// is only accepted if it is really the one in the tree.

const (
	// NoteVersion is the plaintext's leading byte.
	NoteVersion byte = 0x01
	// NoteMemoBytes is the fixed memo length (zero padded).
	NoteMemoBytes = 64
	// NotePlaintextBytes is 1 + 32 + 8 + 32 + 32 + 64.
	NotePlaintextBytes = 1 + 32 + 8 + 32 + 32 + NoteMemoBytes
	// NoteCiphertextBytes is epk + plaintext + the Poly1305 tag.
	NoteCiphertextBytes = 32 + NotePlaintextBytes + chacha20poly1305.Overhead
)

var noteSalt = []byte("earth.note.v1")

// NotePlaintext is a note's opening as its recipient needs it.
type NotePlaintext struct {
	AssetID fr.Element // AssetID(denom)
	Value   uint64
	Rho     fr.Element
	Rcm     fr.Element
	Memo    [NoteMemoBytes]byte
}

// CM is the commitment of this note for owner ownerPK.
func (n NotePlaintext) CM(ownerPK fr.Element) fr.Element {
	return H(TagCM, n.AssetID, U64(n.Value), PC(ownerPK, n.Rho, n.Rcm))
}

func (n NotePlaintext) bytes() []byte {
	b := make([]byte, 0, NotePlaintextBytes)
	b = append(b, NoteVersion)
	b = append(b, FieldBytes(n.AssetID)...)
	b = binary.BigEndian.AppendUint64(b, n.Value)
	b = append(b, FieldBytes(n.Rho)...)
	b = append(b, FieldBytes(n.Rcm)...)
	return append(b, n.Memo[:]...)
}

func parseNotePlaintext(b []byte) (NotePlaintext, error) {
	var n NotePlaintext
	if len(b) != NotePlaintextBytes || b[0] != NoteVersion {
		return n, errors.New("note: unknown plaintext version or length")
	}
	var err error
	if n.AssetID, err = FieldFromBytes(b[1:33]); err != nil {
		return n, err
	}
	n.Value = binary.BigEndian.Uint64(b[33:41])
	if n.Rho, err = FieldFromBytes(b[41:73]); err != nil {
		return n, err
	}
	if n.Rcm, err = FieldFromBytes(b[73:105]); err != nil {
		return n, err
	}
	copy(n.Memo[:], b[105:])
	return n, nil
}

func noteKey(shared, epk []byte, cm fr.Element) ([]byte, error) {
	info := append(append([]byte{}, epk...), FieldBytes(cm)...)
	key := make([]byte, chacha20poly1305.KeySize)
	if _, err := io.ReadFull(hkdf.New(sha256.New, shared, noteSalt, info), key); err != nil {
		return nil, err
	}
	return key, nil
}

// EKPub is the X25519 public key of the encryption secret ek.
func EKPub(ek [32]byte) ([32]byte, error) {
	var out [32]byte
	pub, err := curve25519.X25519(ek[:], curve25519.Basepoint)
	if err != nil {
		return out, err
	}
	copy(out[:], pub)
	return out, nil
}

// EncryptNote encrypts n, whose commitment is cm, to ekPub with the ephemeral
// secret esk (32 random bytes; deterministic only in fixtures).
func EncryptNote(n NotePlaintext, cm fr.Element, ekPub [32]byte, esk [32]byte) ([]byte, error) {
	epk, err := curve25519.X25519(esk[:], curve25519.Basepoint)
	if err != nil {
		return nil, err
	}
	shared, err := curve25519.X25519(esk[:], ekPub[:])
	if err != nil {
		return nil, fmt.Errorf("note: %w", err) // a low-order ek_pub
	}
	key, err := noteKey(shared, epk, cm)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	return aead.Seal(epk, make([]byte, chacha20poly1305.NonceSize), n.bytes(), nil), nil
}

// DecryptNote opens ct with the encryption secret ek, for the note whose
// commitment is cm. An error means the note is not ours (or is malformed);
// callers trial-decrypting every output just skip it. The caller must still
// check n.CM(owner_pk) == cm before trusting the opening.
func DecryptNote(ct []byte, cm fr.Element, ek [32]byte) (NotePlaintext, error) {
	if len(ct) != NoteCiphertextBytes {
		return NotePlaintext{}, errors.New("note: wrong ciphertext length")
	}
	epk := ct[:32]
	shared, err := curve25519.X25519(ek[:], epk)
	if err != nil {
		return NotePlaintext{}, fmt.Errorf("note: %w", err)
	}
	key, err := noteKey(shared, epk, cm)
	if err != nil {
		return NotePlaintext{}, err
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return NotePlaintext{}, err
	}
	pt, err := aead.Open(nil, make([]byte, chacha20poly1305.NonceSize), ct[32:], nil)
	if err != nil {
		return NotePlaintext{}, errors.New("note: not ours")
	}
	return parseNotePlaintext(pt)
}

// ---- v2: value-blind ("earth note v2") ---------------------------------------
//
// A v1 ciphertext needs the note's cm, so its value, when it is made. Notes
// whose value the chain decides when the msg runs cannot have one: a dex
// swap's output (MsgBuyAnml, MsgNoteSwap), an LP withdrawal priced at
// maturity, an undelegation payout priced at maturity. For those the sender encrypts only
// the secrets the recipient cannot learn from the chain:
//
//	ct    = epk (32) || ChaCha20-Poly1305(key, nonce = 12 zero bytes, aad = none, pt)
//	key   = HKDF-SHA256(ikm = X25519(esk, ek_pub), salt = "earth.note.v2", info = epk)
//	pt    = 0x02 || rho (32) || rcm (32) || memo (64)
//
// 177 bytes; the length alone tells v1 (217) from v2. The asset and value are
// what the chain publishes for that note (the mint/shield event's amount at
// the note's position). The recipient opens ct, recomputes
// pc = PC(owner_pk, rho, rcm) and cm = CM(AssetID(denom), value, pc), and
// accepts the note only if cm equals the commitment in the tree. info cannot
// bind cm (the sender does not know it), so binding a v2 ciphertext to its
// note is exactly that cm check: a v2 ciphertext replayed onto another output
// opens but names a pc whose cm does not match, and is dropped. esk is fresh
// per note, so the fixed nonce never repeats under one key.

const (
	// BlindNoteVersion is the v2 plaintext's leading byte.
	BlindNoteVersion byte = 0x02
	// BlindNotePlaintextBytes is 1 + 32 + 32 + 64.
	BlindNotePlaintextBytes = 1 + 32 + 32 + NoteMemoBytes
	// BlindNoteCiphertextBytes is epk + plaintext + the Poly1305 tag.
	BlindNoteCiphertextBytes = 32 + BlindNotePlaintextBytes + chacha20poly1305.Overhead
)

var blindNoteSalt = []byte("earth.note.v2")

// BlindNote is a v2 opening: the note's secrets without its asset or value.
type BlindNote struct {
	Rho  fr.Element
	Rcm  fr.Element
	Memo [NoteMemoBytes]byte
}

// PC is the note's owner commitment for ownerPK.
func (n BlindNote) PC(ownerPK fr.Element) fr.Element { return PC(ownerPK, n.Rho, n.Rcm) }

func (n BlindNote) bytes() []byte {
	b := make([]byte, 0, BlindNotePlaintextBytes)
	b = append(b, BlindNoteVersion)
	b = append(b, FieldBytes(n.Rho)...)
	b = append(b, FieldBytes(n.Rcm)...)
	return append(b, n.Memo[:]...)
}

func blindAEAD(salt, shared, epk []byte) (cipher.AEAD, error) {
	key := make([]byte, chacha20poly1305.KeySize)
	if _, err := io.ReadFull(hkdf.New(sha256.New, shared, salt, epk), key); err != nil {
		return nil, err
	}
	return chacha20poly1305.New(key)
}

// EncryptBlindNote encrypts n's secrets to ekPub with the ephemeral secret esk
// (32 random bytes; deterministic only in fixtures).
func EncryptBlindNote(n BlindNote, ekPub [32]byte, esk [32]byte) ([]byte, error) {
	return encryptBlind(blindNoteSalt, n.bytes(), ekPub, esk)
}

func encryptBlind(salt, pt []byte, ekPub [32]byte, esk [32]byte) ([]byte, error) {
	epk, err := curve25519.X25519(esk[:], curve25519.Basepoint)
	if err != nil {
		return nil, err
	}
	shared, err := curve25519.X25519(esk[:], ekPub[:])
	if err != nil {
		return nil, fmt.Errorf("note: %w", err) // a low-order ek_pub
	}
	aead, err := blindAEAD(salt, shared, epk)
	if err != nil {
		return nil, err
	}
	return aead.Seal(epk, make([]byte, chacha20poly1305.NonceSize), pt, nil), nil
}

// DecryptBlindNote opens a v2 ciphertext with the encryption secret ek. An
// error means the note is not ours (or is malformed). The caller must still
// check CM(asset, value, n.PC(owner_pk)) == cm with the asset and value the
// chain published for the note before trusting the opening.
func DecryptBlindNote(ct []byte, ek [32]byte) (BlindNote, error) {
	return decryptBlind(blindNoteSalt, BlindNoteVersion, ct, ek)
}

func decryptBlind(salt []byte, version byte, ct []byte, ek [32]byte) (BlindNote, error) {
	var n BlindNote
	if len(ct) != BlindNoteCiphertextBytes {
		return n, errors.New("note: wrong ciphertext length")
	}
	epk := ct[:32]
	shared, err := curve25519.X25519(ek[:], epk)
	if err != nil {
		return n, fmt.Errorf("note: %w", err)
	}
	aead, err := blindAEAD(salt, shared, epk)
	if err != nil {
		return n, err
	}
	pt, err := aead.Open(nil, make([]byte, chacha20poly1305.NonceSize), ct[32:], nil)
	if err != nil {
		return n, errors.New("note: not ours")
	}
	if len(pt) != BlindNotePlaintextBytes || pt[0] != version {
		return n, errors.New("note: unknown plaintext version or length")
	}
	if n.Rho, err = FieldFromBytes(pt[1:33]); err != nil {
		return n, err
	}
	if n.Rcm, err = FieldFromBytes(pt[33:65]); err != nil {
		return n, err
	}
	copy(n.Memo[:], pt[65:])
	return n, nil
}

// ---- wallet stake ciphertext -----------------------------------------------
//
// The chain mints no stake note (ORCHARD_DESIGN.md 8.1, 12.1): every stake
// note is a stake proof's output and carries the wallet's own ciphertext of
// it, for the owner's other devices, in one length the chain checks:
//
//	ct = epk (32) || AEAD(0x04 || asset_id (32) || amount u64 || rho (32) ||
//	     rcm (32) || move_key (32) || move_time u64 || exposed u64) || tag (16)
//
// 201 bytes; the label fields are zero for an unlabelled note, so a note's
// ciphertext does not say whether it holds a redelegation's exposure. The
// wallet defines the AEAD (wallet stake note v2); the chain only checks the
// length.

// WalletStakeCiphertextBytes is the length of every stake proof output's
// ciphertext: 32 + 1 + 32 + 8 + 32 + 32 + 32 + 8 + 8 + 16.
const WalletStakeCiphertextBytes = 32 + 1 + 32 + 8 + 32 + 32 + 32 + 8 + 8 + 16

// ---- Outgoing viewing ciphertext ("earth.out.v1") ---------------------------
//
// Each bundle action carries an 80-byte out_ciphertext encrypted under the
// sender's ovk so an OVK/FVK holder can recover sent outputs (recipient,
// amount, asset, memo) from chain data alone:
//
//	key = HKDF-SHA256(ikm = ovk (32), salt = "earth.out.v1", info = cm (32) || cv (64) || epk (32))
//	pt  = recipient_ek_pub (32) || esk (32)
//	out_ciphertext = ChaCha20-Poly1305(key, nonce = 12 zero bytes, aad = none, pt)
//
// Dummy outputs carry 80 random bytes (indistinguishable).

const (
	// OutPlaintextBytes is recipient_ek_pub (32) + esk (32).
	OutPlaintextBytes = 32 + 32
	// OutCiphertextBytes is OutPlaintextBytes + Poly1305 tag = 80 bytes.
	OutCiphertextBytes = OutPlaintextBytes + chacha20poly1305.Overhead
)

var outSalt = []byte("earth.out.v1")

func outKey(ovk [32]byte, cm fr.Element, cvBytes []byte, epk []byte) ([]byte, error) {
	if len(cvBytes) != 64 || len(epk) != 32 {
		return nil, errors.New("out_ciphertext: cv must be 64 bytes and epk 32 bytes")
	}
	info := make([]byte, 0, 32+64+32)
	info = append(info, FieldBytes(cm)...)
	info = append(info, cvBytes...)
	info = append(info, epk...)
	key := make([]byte, chacha20poly1305.KeySize)
	if _, err := io.ReadFull(hkdf.New(sha256.New, ovk[:], outSalt, info), key); err != nil {
		return nil, err
	}
	return key, nil
}

// EncryptOutCiphertext encrypts (recipientEKPub || esk) under ovk bound to
// (cm, cv, epk).
func EncryptOutCiphertext(ovk, recipientEKPub, esk [32]byte, cm fr.Element, cvBytes []byte, epk []byte) ([]byte, error) {
	key, err := outKey(ovk, cm, cvBytes, epk)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	pt := make([]byte, 0, OutPlaintextBytes)
	pt = append(pt, recipientEKPub[:]...)
	pt = append(pt, esk[:]...)
	return aead.Seal(nil, make([]byte, chacha20poly1305.NonceSize), pt, nil), nil
}

// DecryptOutCiphertext opens an 80-byte out_ciphertext under ovk.
func DecryptOutCiphertext(ovk [32]byte, outCt []byte, cm fr.Element, cvBytes []byte, epk []byte) (recipientEKPub [32]byte, esk [32]byte, err error) {
	if len(outCt) != OutCiphertextBytes {
		return recipientEKPub, esk, errors.New("out_ciphertext: wrong length")
	}
	key, err := outKey(ovk, cm, cvBytes, epk)
	if err != nil {
		return recipientEKPub, esk, err
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return recipientEKPub, esk, err
	}
	pt, err := aead.Open(nil, make([]byte, chacha20poly1305.NonceSize), outCt, nil)
	if err != nil || len(pt) != OutPlaintextBytes {
		return recipientEKPub, esk, errors.New("out_ciphertext: not ours")
	}
	copy(recipientEKPub[:], pt[:32])
	copy(esk[:], pt[32:64])
	return recipientEKPub, esk, nil
}

// DecryptNoteWithEsk opens a v1 note ciphertext using the sender's ephemeral
// secret esk and the recipient's ekPub (used by OVK recovery and erthpay1...
// per-tx payment disclosure verification). Verifies that epk in ct matches
// X25519(esk, G).
func DecryptNoteWithEsk(ct []byte, cm fr.Element, recipientEKPub, esk [32]byte) (NotePlaintext, error) {
	if len(ct) != NoteCiphertextBytes {
		return NotePlaintext{}, errors.New("note: wrong ciphertext length")
	}
	epk := ct[:32]
	wantEpk, err := curve25519.X25519(esk[:], curve25519.Basepoint)
	if err != nil {
		return NotePlaintext{}, fmt.Errorf("note: %w", err)
	}
	if !bytes.Equal(epk, wantEpk) {
		return NotePlaintext{}, errors.New("note: esk does not match ciphertext epk")
	}
	shared, err := curve25519.X25519(esk[:], recipientEKPub[:])
	if err != nil {
		return NotePlaintext{}, fmt.Errorf("note: %w", err)
	}
	key, err := noteKey(shared, epk, cm)
	if err != nil {
		return NotePlaintext{}, err
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return NotePlaintext{}, err
	}
	pt, err := aead.Open(nil, make([]byte, chacha20poly1305.NonceSize), ct[32:], nil)
	if err != nil {
		return NotePlaintext{}, errors.New("note: decryption failed")
	}
	return parseNotePlaintext(pt)
}
