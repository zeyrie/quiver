// Package identity is the machine's X25519 key pair (ADR-008). The private key lives only in the keychain
// (account "machine-key") and never leaves this package except as an *ecdh.PrivateKey for decryption; it's
// never written to a file, printed or sent anywhere. The server gets the public key at enrollment, and secrets
// are sealed end-to-end to it (a later issue).
package identity

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"

	"github.com/zeyrie/quiver/internal/client/keychain"
)

// ErrNoKey means the machine has no key pair yet (not enrolled, or wiped after revocation).
var ErrNoKey = errors.New("this machine has no key pair; run quiver enroll")

// Generate creates a new key pair and stores the private key in the keychain, replacing any old one.
// It returns the public key.
func Generate(kc keychain.Store) (*ecdh.PublicKey, error) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	if err := kc.Set(keychain.AccountMachineKey, priv.Bytes()); err != nil {
		return nil, err
	}
	return priv.PublicKey(), nil
}

// PrivateKey reads the private key from the keychain (for decrypting sealed secrets).
func PrivateKey(kc keychain.Store) (*ecdh.PrivateKey, error) {
	b, err := kc.Get(keychain.AccountMachineKey)
	if errors.Is(err, keychain.ErrNotFound) {
		return nil, ErrNoKey
	}
	if err != nil {
		return nil, err
	}
	priv, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return nil, errors.New("the machine key in the keychain is invalid; re-enroll this machine")
	}
	return priv, nil
}

// PublicKey returns the machine's public key, derived from the private key in the keychain.
func PublicKey(kc keychain.Store) (*ecdh.PublicKey, error) {
	priv, err := PrivateKey(kc)
	if err != nil {
		return nil, err
	}
	return priv.PublicKey(), nil
}

// EncodePublic is the public key as the API sends it: standard base64 of the 32 raw bytes (the server stores
// it as bytea, which Huma encodes as base64).
func EncodePublic(pub *ecdh.PublicKey) string {
	return base64.StdEncoding.EncodeToString(pub.Bytes())
}
