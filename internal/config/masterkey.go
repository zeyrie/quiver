package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
)

// MasterKeySize is the length of the decoded master key in bytes.
const MasterKeySize = 32

const redacted = "[redacted]"

// MasterKey is the 32-byte key that wraps the per-user server-side auth keys (docs/08-security.md#server-side-auth-keys). Every way of printing it
// (String, GoString, any fmt verb, JSON, text, slog) shows "[redacted]"; only Bytes returns the key.
type MasterKey struct {
	key *[MasterKeySize]byte
}

// ParseMasterKey decodes a base64 master key. Its errors never contain the input.
func ParseMasterKey(encoded string) (MasterKey, error) {
	b, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return MasterKey{}, errors.New("must be base64")
	}
	if len(b) != MasterKeySize {
		return MasterKey{}, fmt.Errorf("must decode to exactly %d bytes, not %d", MasterKeySize, len(b))
	}
	var k [MasterKeySize]byte
	copy(k[:], b)
	clear(b)
	return MasterKey{key: &k}, nil
}

// GenerateMasterKey returns a new random master key, base64-encoded.
func GenerateMasterKey(random io.Reader) (string, error) {
	b := make([]byte, MasterKeySize)
	if _, err := io.ReadFull(random, b); err != nil {
		return "", fmt.Errorf("generate master key: %w", err)
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

// NewMasterKey returns a new random master key, base64-encoded, from crypto/rand.
func NewMasterKey() (string, error) { return GenerateMasterKey(rand.Reader) }

// IsSet reports whether the key holds a value.
func (k MasterKey) IsSet() bool { return k.key != nil }

// Bytes returns a copy of the key, or nil if it isn't set.
func (k MasterKey) Bytes() []byte {
	if k.key == nil {
		return nil
	}
	b := make([]byte, MasterKeySize)
	copy(b, k.key[:])
	return b
}

// String implements fmt.Stringer.
func (MasterKey) String() string { return redacted }

// GoString implements fmt.GoStringer (%#v).
func (MasterKey) GoString() string { return redacted }

// Format implements fmt.Formatter, so no verb (%x, %d, %+v …) prints the bytes.
func (MasterKey) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted) }

// MarshalJSON implements json.Marshaler.
func (MasterKey) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

// MarshalText implements encoding.TextMarshaler.
func (MasterKey) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// LogValue implements slog.LogValuer.
func (MasterKey) LogValue() slog.Value { return slog.StringValue(redacted) }
