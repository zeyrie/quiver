package identity

import (
	"bytes"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/zeyrie/quiver/internal/client/keychain"
)

func TestKeyPair(t *testing.T) {
	kc := keychain.NewMemory()
	if _, err := PublicKey(kc); !errors.Is(err, ErrNoKey) {
		t.Fatalf("PublicKey without a key: %v, want ErrNoKey", err)
	}
	pub, err := Generate(kc)
	if err != nil {
		t.Fatal(err)
	}
	got, err := PublicKey(kc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), pub.Bytes()) {
		t.Fatal("PublicKey doesn't match the generated key")
	}
	priv, err := PrivateKey(kc)
	if err != nil || !bytes.Equal(priv.PublicKey().Bytes(), pub.Bytes()) {
		t.Fatalf("PrivateKey: %v", err)
	}
	// The keychain holds exactly the private key and nothing else.
	if accts, _ := kc.List(); len(accts) != 1 || accts[0] != keychain.AccountMachineKey {
		t.Fatalf("keychain accounts = %v", accts)
	}
	raw, err := base64.StdEncoding.DecodeString(EncodePublic(pub))
	if err != nil || len(raw) != 32 {
		t.Fatalf("EncodePublic: %d bytes, %v", len(raw), err)
	}
	// A fresh key pair replaces the old one.
	pub2, _ := Generate(kc)
	if bytes.Equal(pub2.Bytes(), pub.Bytes()) {
		t.Fatal("Generate returned the same key twice")
	}

	if err := kc.Set(keychain.AccountMachineKey, []byte("short")); err != nil {
		t.Fatal(err)
	}
	_, err = PrivateKey(kc)
	if err == nil {
		t.Fatal("accepted an invalid key")
	}
	if bytes.Contains([]byte(err.Error()), []byte("short")) {
		t.Fatal("the error leaks key material")
	}
}
