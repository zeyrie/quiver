package authkeys

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"uuid"
)

func key(t *testing.T, version int) Key {
	t.Helper()
	b := make([]byte, KeySize)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return Key{Version: version, Bytes: b}
}

func newVault(t *testing.T, current Key, old ...Key) *Master {
	t.Helper()
	v, err := New(current, old...)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func userKey(t *testing.T, v *Master, userID uuid.UUID) (*UserKey, WrappedUserKey) {
	t.Helper()
	k, w, err := v.NewUserKey(userID)
	if err != nil {
		t.Fatal(err)
	}
	return k, w
}

const plaintext = "JBSWY3DPEHPK3PXP-fake-totp-secret"

var (
	alice = uuid.MustParse("01940000-0000-7000-8000-00000000000a")
	bob   = uuid.MustParse("01940000-0000-7000-8000-00000000000b")
)

func TestRoundTrip(t *testing.T) {
	v := newVault(t, key(t, 1))
	k, w := userKey(t, v, alice)
	if w.KEKVersion != 1 || len(w.Nonce) != nonceSize || len(w.WrappedKey) != KeySize+16 {
		t.Errorf("wrapped user key = %+v", w)
	}
	aad := []byte("totp:" + alice.String())
	s, err := k.Seal([]byte(plaintext), aad)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Nonce) != nonceSize || bytes.Contains(s.Ciphertext, []byte(plaintext)) {
		t.Errorf("sealed = %+v", s)
	}
	// The stored wrapped key opens to a key that opens the value.
	reopened, err := v.OpenUserKey(w, alice)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Open(s, aad)
	if err != nil || string(got) != plaintext {
		t.Fatalf("Open = %q, %v", got, err)
	}
	// Two seals of the same value differ (fresh DEK and nonces).
	s2, _ := k.Seal([]byte(plaintext), aad)
	if bytes.Equal(s.Ciphertext, s2.Ciphertext) || bytes.Equal(s.WrappedDEK, s2.WrappedDEK) {
		t.Error("sealing twice gave the same output")
	}
}

func TestAnotherUsersKeyCantOpen(t *testing.T) {
	v := newVault(t, key(t, 1))
	aliceKey, aliceWrapped := userKey(t, v, alice)
	bobKey, _ := userKey(t, v, bob)
	aad := []byte("secret:1")
	s, err := aliceKey.Seal([]byte(plaintext), aad)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := bobKey.Open(s, aad); !errors.Is(err, ErrOpen) || got != nil {
		t.Errorf("bob opened alice's value: %q %v", got, err)
	}
	// Alice's wrapped key, presented as Bob's (copied into his row), doesn't unwrap.
	if _, err := v.OpenUserKey(aliceWrapped, bob); !errors.Is(err, ErrOpen) {
		t.Errorf("alice's key opened as bob's: %v", err)
	}
}

func TestTamperingIsDetected(t *testing.T) {
	v := newVault(t, key(t, 1))
	k, w := userKey(t, v, alice)
	aad := []byte("totp:user-a")
	s, err := k.Seal([]byte(plaintext), aad)
	if err != nil {
		t.Fatal(err)
	}
	flip := func(b []byte, i int) []byte {
		c := bytes.Clone(b)
		c[i] ^= 1
		return c
	}
	values := map[string]func() (Sealed, []byte){
		"wrong AAD":           func() (Sealed, []byte) { return s, []byte("totp:user-b") },
		"no AAD":              func() (Sealed, []byte) { return s, nil },
		"modified ciphertext": func() (Sealed, []byte) { c := s; c.Ciphertext = flip(s.Ciphertext, 0); return c, aad },
		"modified tag":        func() (Sealed, []byte) { c := s; c.Ciphertext = flip(s.Ciphertext, len(s.Ciphertext)-1); return c, aad },
		"modified nonce":      func() (Sealed, []byte) { c := s; c.Nonce = flip(s.Nonce, 3); return c, aad },
		"modified wrapped":    func() (Sealed, []byte) { c := s; c.WrappedDEK = flip(s.WrappedDEK, 20); return c, aad },
		"short wrapped":       func() (Sealed, []byte) { c := s; c.WrappedDEK = s.WrappedDEK[:5]; return c, aad },
		"short nonce":         func() (Sealed, []byte) { c := s; c.Nonce = s.Nonce[:5]; return c, aad },
	}
	for name, mk := range values {
		t.Run(name, func(t *testing.T) {
			sealed, aad := mk()
			got, err := k.Open(sealed, aad)
			if !errors.Is(err, ErrOpen) || got != nil {
				t.Errorf("Open = %q, %v; want ErrOpen", got, err)
			}
		})
	}
	keys := map[string]WrappedUserKey{
		"modified wrapped key": {WrappedKey: flip(w.WrappedKey, 0), Nonce: w.Nonce, KEKVersion: 1},
		"modified key tag":     {WrappedKey: flip(w.WrappedKey, len(w.WrappedKey)-1), Nonce: w.Nonce, KEKVersion: 1},
		"modified key nonce":   {WrappedKey: w.WrappedKey, Nonce: flip(w.Nonce, 0), KEKVersion: 1},
		"short key nonce":      {WrappedKey: w.WrappedKey, Nonce: w.Nonce[:4], KEKVersion: 1},
		"unknown kek version":  {WrappedKey: w.WrappedKey, Nonce: w.Nonce, KEKVersion: 7},
	}
	for name, bad := range keys {
		t.Run(name, func(t *testing.T) {
			if got, err := v.OpenUserKey(bad, alice); !errors.Is(err, ErrOpen) || got != nil {
				t.Errorf("OpenUserKey = %v, %v; want ErrOpen", got, err)
			}
		})
	}
}

func TestAnotherMasterKeyCantOpen(t *testing.T) {
	_, w := userKey(t, newVault(t, key(t, 1)), alice)
	if _, err := newVault(t, key(t, 1)).OpenUserKey(w, alice); !errors.Is(err, ErrOpen) {
		t.Errorf("err = %v", err)
	}
}

// Rotating the master key rewraps user keys only: values sealed before still open.
func TestRotation(t *testing.T) {
	k1, k2 := key(t, 1), key(t, 2)
	v1 := newVault(t, k1)
	uk, w := userKey(t, v1, alice)
	aad := []byte("secret:x:1")
	s, err := uk.Seal([]byte(plaintext), aad)
	if err != nil {
		t.Fatal(err)
	}
	v2 := newVault(t, k2, k1)
	if _, err := v2.OpenUserKey(w, alice); err != nil {
		t.Fatalf("open with the old KEK: %v", err)
	}
	rewrapped, err := v2.RewrapUserKey(w, alice)
	if err != nil {
		t.Fatal(err)
	}
	if rewrapped.KEKVersion != 2 {
		t.Errorf("rewrapped = %+v", rewrapped)
	}
	// Only the new KEK is needed now, and the untouched value opens.
	onlyNew := newVault(t, k2)
	reopened, err := onlyNew.OpenUserKey(rewrapped, alice)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reopened.Open(s, aad); err != nil || string(got) != plaintext {
		t.Errorf("open after rotation: %q %v", got, err)
	}
	// The wrapped key is bound to its KEK version: claiming another one fails.
	forged := rewrapped
	forged.KEKVersion = 1
	if _, err := v2.OpenUserKey(forged, alice); !errors.Is(err, ErrOpen) {
		t.Errorf("version swap: %v", err)
	}
	if _, err := v2.RewrapUserKey(w, bob); !errors.Is(err, ErrOpen) {
		t.Errorf("rewrap as another user: %v", err)
	}
}

func TestNewValidatesKeys(t *testing.T) {
	good := key(t, 1)
	for name, keys := range map[string][]Key{
		"version 0":      {{Version: 0, Bytes: good.Bytes}},
		"short key":      {{Version: 1, Bytes: good.Bytes[:16]}},
		"duplicate":      {good, good},
		"bad old key":    {good, {Version: 2, Bytes: []byte("x")}},
		"negative older": {good, {Version: -1, Bytes: good.Bytes}},
	} {
		if _, err := New(keys[0], keys[1:]...); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// A user key can't be printed, marshalled or logged.
func TestUserKeyIsRedacted(t *testing.T) {
	k, _ := userKey(t, newVault(t, key(t, 1)), alice)
	var logs bytes.Buffer
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("x", "key", k)
	j, _ := json.Marshal(k)
	for _, s := range []string{fmt.Sprint(k), fmt.Sprintf("%v %+v %#v %x %s", k, k, k, k, k), string(j), logs.String()} {
		if strings.ReplaceAll(s, redacted, "") == s && s != "" {
			t.Errorf("not redacted: %q", s)
		}
	}
}

// Errors never carry the plaintext or key material.
func TestErrorsCarryNoSecrets(t *testing.T) {
	kek := key(t, 1)
	v := newVault(t, kek)
	uk, w := userKey(t, v, alice)
	s, _ := uk.Seal([]byte(plaintext), []byte("a"))
	_, err1 := uk.Open(s, []byte("b"))
	_, err2 := New(Key{Version: 1, Bytes: append(bytes.Clone(kek.Bytes), 'x')})
	_, err3 := uk.Seal([]byte(plaintext), nil)
	_, err4 := v.OpenUserKey(w, bob)
	errs := []error{err1, err2, err4, ErrUserKeyMissing}
	if err3 != nil {
		t.Fatal(err3)
	}
	_, _, err5 := v.WithRandom(strings.NewReader("")).NewUserKey(alice)
	errs = append(errs, err5)
	for _, e := range errs {
		if e == nil {
			t.Fatal("want an error")
		}
		msg := fmt.Sprintf("%v %+v %#v", e, e, e)
		for _, secret := range [][]byte{[]byte(plaintext), kek.Bytes, w.WrappedKey} {
			if strings.Contains(msg, string(secret)) || strings.Contains(msg, fmt.Sprintf("%x", secret)) {
				t.Errorf("error leaks secret material: %s", msg)
			}
		}
	}
}
