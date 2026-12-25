// Package authkeys encrypts the sign-in material the server must use itself (today: TOTP secrets) with a three-level
// key hierarchy (docs/08-security.md#server-side-auth-keys, ADR-014):
//
//	master key (KEK)   from configuration, never in the database
//	  └─ wraps ─► user key      random, one per user, stored wrapped (WrappedUserKey) with the KEK's version
//	                └─ wraps ─► data key (DEK)   random, one per value, stored wrapped next to the value
//	                              └─ encrypts ─► the value
//
// It is not the user's vault: secrets are end-to-end encrypted on the clients with a vault key the server never sees
// (ADR-015). Nothing here may ever be used for vault secrets.
//
// Every wrap and every encryption is AES-256-GCM with a random nonce. Additional authenticated data (AAD) binds each
// layer to its owner: a user key to "user-key:" + user ID, and a value to whatever names its row (e.g. "totp:" + user
// ID). A ciphertext copied to another row or user doesn't open. AAD isn't secret and isn't stored; callers rebuild it.
//
// Consequences of the hierarchy:
//   - A database dump alone reveals nothing: the KEK is needed to unwrap any user key.
//   - Deleting a user's wrapped key makes everything sealed with it unrecoverable (crypto-shredding).
//   - Rotating the KEK only rewraps user keys (RewrapUserKey); values and their DEKs stay as they are.
//
// Plaintexts and keys never appear in errors, and UserKey can't be printed. Every failure to open looks the same
// (ErrOpen), whatever the cause. The package is a pure library: it knows nothing about configuration or the database.
package authkeys

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"uuid"
)

// KeySize is the length of every key in bytes (AES-256).
const KeySize = 32

const nonceSize = 12 // the standard GCM nonce

const redacted = "[redacted]"

// ErrOpen is the one error for a value or user key that can't be opened: tampered with, sealed for another record or
// user, or wrapped by a key this Master doesn't have.
var ErrOpen = errors.New("authkeys: can't open: the data was changed, belongs to another record or user, or its key is missing")

// ErrUserKeyMissing means the user has no key (any more). Their sealed values can't be recovered: that is what deleting
// a user key is for. Callers that look up user keys return it when the row isn't there.
var ErrUserKeyMissing = errors.New("authkeys: the user's key doesn't exist (it was deleted, so their encrypted data can't be recovered)")

// Key is a key encryption key (master key) with its version. Versions start at 1 and grow with every rotation.
type Key struct {
	Version int
	Bytes   []byte
}

// WrappedUserKey is a user key as stored: wrapped by the KEK of KEKVersion. None of its fields is secret on its own.
type WrappedUserKey struct {
	WrappedKey []byte // AES-256-GCM(KEK, user key) with its tag
	Nonce      []byte
	KEKVersion int
}

// Sealed is an encrypted value, ready to store next to its row. None of its fields is secret on its own.
type Sealed struct {
	Ciphertext []byte
	Nonce      []byte
	WrappedDEK []byte // nonce ‖ AES-256-GCM(user key, DEK)
}

// Master holds the master keys: it makes, unwraps and rewraps user keys. It is safe for concurrent use.
type Master struct {
	current int
	keks    map[int]cipher.AEAD
	random  io.Reader
}

// New returns a Master that wraps with current and can also unwrap user keys wrapped by the old keys. It copies the
// keys, so the caller may clear its slices afterwards.
func New(current Key, old ...Key) (*Master, error) {
	v := &Master{current: current.Version, keks: map[int]cipher.AEAD{}, random: rand.Reader}
	for _, k := range append([]Key{current}, old...) {
		if k.Version < 1 {
			return nil, fmt.Errorf("authkeys: key version %d: versions start at 1", k.Version)
		}
		if _, dup := v.keks[k.Version]; dup {
			return nil, fmt.Errorf("authkeys: key version %d given twice", k.Version)
		}
		if len(k.Bytes) != KeySize {
			return nil, fmt.Errorf("authkeys: key version %d must be %d bytes, not %d", k.Version, KeySize, len(k.Bytes))
		}
		aead, err := newGCM(k.Bytes)
		if err != nil {
			return nil, err
		}
		v.keks[k.Version] = aead
	}
	return v, nil
}

// WithRandom returns a copy of v that reads keys and nonces from random. Production keeps crypto/rand.
func (v *Master) WithRandom(random io.Reader) *Master {
	c := *v
	c.random = random
	return &c
}

// CurrentVersion is the version of the KEK new user keys are wrapped with.
func (v *Master) CurrentVersion() int { return v.current }

// NewUserKey makes a random key for userID and returns it, usable at once, together with its wrapped form to store.
func (v *Master) NewUserKey(userID uuid.UUID) (*UserKey, WrappedUserKey, error) {
	raw := make([]byte, KeySize)
	defer clear(raw)
	if _, err := io.ReadFull(v.random, raw); err != nil {
		return nil, WrappedUserKey{}, fmt.Errorf("authkeys: make user key: %w", err)
	}
	wrapped, err := v.wrapUserKey(raw, userID)
	if err != nil {
		return nil, WrappedUserKey{}, err
	}
	key, err := newUserKey(raw, v.random)
	if err != nil {
		return nil, WrappedUserKey{}, err
	}
	return key, wrapped, nil
}

// OpenUserKey unwraps userID's key. Every failure is ErrOpen.
func (v *Master) OpenUserKey(w WrappedUserKey, userID uuid.UUID) (*UserKey, error) {
	raw, err := v.unwrapUserKey(w, userID)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	return newUserKey(raw, v.random)
}

// RewrapUserKey wraps userID's key with the current KEK. Master key rotation calls it for every user; nothing
// sealed with the user key changes.
func (v *Master) RewrapUserKey(w WrappedUserKey, userID uuid.UUID) (WrappedUserKey, error) {
	raw, err := v.unwrapUserKey(w, userID)
	if err != nil {
		return WrappedUserKey{}, err
	}
	defer clear(raw)
	return v.wrapUserKey(raw, userID)
}

func (v *Master) wrapUserKey(raw []byte, userID uuid.UUID) (WrappedUserKey, error) {
	nonce, err := readNonce(v.random)
	if err != nil {
		return WrappedUserKey{}, err
	}
	return WrappedUserKey{
		WrappedKey: v.keks[v.current].Seal(nil, nonce, raw, userKeyAAD(v.current, userID)),
		Nonce:      nonce,
		KEKVersion: v.current,
	}, nil
}

func (v *Master) unwrapUserKey(w WrappedUserKey, userID uuid.UUID) ([]byte, error) {
	kek, ok := v.keks[w.KEKVersion]
	if !ok || len(w.Nonce) != nonceSize {
		return nil, ErrOpen
	}
	raw, err := kek.Open(nil, w.Nonce, w.WrappedKey, userKeyAAD(w.KEKVersion, userID))
	if err != nil || len(raw) != KeySize {
		clear(raw)
		return nil, ErrOpen
	}
	return raw, nil
}

// userKeyAAD binds a wrapped user key to its user and to the KEK version, so neither can be swapped.
func userKeyAAD(version int, userID uuid.UUID) []byte {
	return fmt.Appendf(nil, "user-key:%s:kek-v%d", userID, version)
}

// UserKey is one user's unwrapped key. It seals and opens that user's values. It can't be printed or marshalled.
type UserKey struct {
	aead   cipher.AEAD
	random io.Reader
}

func newUserKey(raw []byte, random io.Reader) (*UserKey, error) {
	aead, err := newGCM(raw)
	if err != nil {
		return nil, err
	}
	return &UserKey{aead: aead, random: random}, nil
}

// Seal encrypts plaintext with a new DEK, wrapped by k, for the record that aad names.
func (k *UserKey) Seal(plaintext, aad []byte) (Sealed, error) {
	dek := make([]byte, KeySize)
	defer clear(dek)
	if _, err := io.ReadFull(k.random, dek); err != nil {
		return Sealed{}, fmt.Errorf("authkeys: make data key: %w", err)
	}
	valueAEAD, err := newGCM(dek)
	if err != nil {
		return Sealed{}, err
	}
	nonce, err := readNonce(k.random)
	if err != nil {
		return Sealed{}, err
	}
	wrapNonce, err := readNonce(k.random)
	if err != nil {
		return Sealed{}, err
	}
	return Sealed{
		Ciphertext: valueAEAD.Seal(nil, nonce, plaintext, aad),
		Nonce:      nonce,
		WrappedDEK: k.aead.Seal(wrapNonce, wrapNonce, dek, dekAAD(aad)),
	}, nil
}

// Open decrypts s, which must have been sealed with k for the same aad. Every failure is ErrOpen.
func (k *UserKey) Open(s Sealed, aad []byte) ([]byte, error) {
	if len(s.WrappedDEK) < nonceSize || len(s.Nonce) != nonceSize {
		return nil, ErrOpen
	}
	dek, err := k.aead.Open(nil, s.WrappedDEK[:nonceSize], s.WrappedDEK[nonceSize:], dekAAD(aad))
	if err != nil {
		return nil, ErrOpen
	}
	defer clear(dek)
	valueAEAD, err := newGCM(dek)
	if err != nil {
		return nil, ErrOpen
	}
	plaintext, err := valueAEAD.Open(nil, s.Nonce, s.Ciphertext, aad)
	if err != nil {
		return nil, ErrOpen
	}
	return plaintext, nil
}

// String implements fmt.Stringer.
func (*UserKey) String() string { return redacted }

// GoString implements fmt.GoStringer (%#v).
func (*UserKey) GoString() string { return redacted }

// Format implements fmt.Formatter, so no verb prints the key.
func (*UserKey) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted) }

// MarshalJSON implements json.Marshaler.
func (*UserKey) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

// LogValue implements slog.LogValuer.
func (*UserKey) LogValue() slog.Value { return slog.StringValue(redacted) }

// dekAAD binds a wrapped DEK to its record.
func dekAAD(aad []byte) []byte { return append([]byte("quiver-dek:"), aad...) }

func readNonce(random io.Reader) ([]byte, error) {
	n := make([]byte, nonceSize)
	if _, err := io.ReadFull(random, n); err != nil {
		return nil, fmt.Errorf("authkeys: make nonce: %w", err)
	}
	return n, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.New("authkeys: bad key length")
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errors.New("authkeys: can't create GCM")
	}
	return aead, nil
}
