package keyring_test

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/zeyrie/gokit/clock"

	"github.com/zeyrie/quiver/internal/authkeys"
	"github.com/zeyrie/quiver/internal/keyring"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/storetest"
)

var (
	ctx = context.Background()
	now = time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
)

func kek(t *testing.T, version int) authkeys.Key {
	t.Helper()
	b := make([]byte, authkeys.KeySize)
	_, _ = rand.Read(b)
	return authkeys.Key{Version: version, Bytes: b}
}

func newVault(t *testing.T, current authkeys.Key, old ...authkeys.Key) *authkeys.Master {
	t.Helper()
	v, err := authkeys.New(current, old...)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func createUser(t *testing.T, s *store.Store, name string) uuid.UUID {
	t.Helper()
	id := uuid.NewV7()
	if _, err := s.Pool.Exec(ctx, `INSERT INTO users (id, username, email, created_at, updated_at) VALUES ($1, $2, $3, $4, $4)`,
		id, name, name+"@example.com", now); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestCreateGetRotateShred(t *testing.T) {
	s := storetest.New(t)
	k1, k2 := kek(t, 1), kek(t, 2)
	ring := keyring.New(newVault(t, k1), clock.NewFake(now))
	ann, bob := createUser(t, s, "ann"), createUser(t, s, "bob")

	var sealed authkeys.Sealed
	aad := []byte("totp:" + ann.String())
	err := s.InTx(ctx, func(tx store.Tx) error {
		key, err := ring.Create(ctx, tx, ann)
		if err != nil {
			return err
		}
		if _, err := ring.Create(ctx, tx, bob); err != nil {
			return err
		}
		sealed, err = key.Seal([]byte("fake-secret"), aad)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	open := func(r *keyring.Keyring, user uuid.UUID) ([]byte, error) {
		key, err := r.Get(ctx, s.Q, user)
		if err != nil {
			return nil, err
		}
		return key.Open(sealed, aad)
	}
	if got, err := open(ring, ann); err != nil || string(got) != "fake-secret" {
		t.Fatalf("open = %q %v", got, err)
	}
	if _, err := open(ring, bob); !errors.Is(err, authkeys.ErrOpen) {
		t.Errorf("bob's key opened ann's value: %v", err)
	}

	// Rotation rewraps user keys only; the value still opens with just the new master key.
	rotated := keyring.New(newVault(t, k2, k1), clock.NewFake(now))
	n, err := store.InTxValue(ctx, s, func(tx store.Tx) (int, error) { return rotated.RewrapAll(ctx, tx) })
	if err != nil || n != 2 {
		t.Fatalf("RewrapAll = %d, %v", n, err)
	}
	if n, _ := store.InTxValue(ctx, s, func(tx store.Tx) (int, error) { return rotated.RewrapAll(ctx, tx) }); n != 0 {
		t.Errorf("second RewrapAll changed %d", n)
	}
	onlyNew := keyring.New(newVault(t, k2), clock.NewFake(now))
	if got, err := open(onlyNew, ann); err != nil || string(got) != "fake-secret" {
		t.Errorf("after rotation: %q %v", got, err)
	}
	if _, err := open(ring, ann); !errors.Is(err, authkeys.ErrOpen) {
		t.Errorf("old master key still opens: %v", err)
	}

	// Shredding: without the user key nothing opens, and the error says why without any secret.
	if err := s.InTx(ctx, func(tx store.Tx) error { return onlyNew.Shred(ctx, tx, ann) }); err != nil {
		t.Fatal(err)
	}
	_, err = open(onlyNew, ann)
	if !errors.Is(err, authkeys.ErrUserKeyMissing) || strings.Contains(err.Error(), "fake-secret") {
		t.Errorf("after shredding: %v", err)
	}
	if _, err := open(onlyNew, bob); errors.Is(err, authkeys.ErrUserKeyMissing) {
		t.Error("shredding ann removed bob's key")
	}
}

func TestTamperedWrappedKeyFails(t *testing.T) {
	s := storetest.New(t)
	ring := keyring.New(newVault(t, kek(t, 1)), clock.NewFake(now))
	ann, bob := createUser(t, s, "ann"), createUser(t, s, "bob")
	if err := s.InTx(ctx, func(tx store.Tx) error {
		if _, err := ring.Create(ctx, tx, ann); err != nil {
			return err
		}
		_, err := ring.Create(ctx, tx, bob)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(ctx, "UPDATE user_keys SET wrapped_key = set_byte(wrapped_key, 0, get_byte(wrapped_key, 0) # 1) WHERE user_id = $1", ann); err != nil {
		t.Fatal(err)
	}
	if _, err := ring.Get(ctx, s.Q, ann); !errors.Is(err, authkeys.ErrOpen) {
		t.Errorf("tampered key: %v", err)
	}
	// Copying bob's wrapped key into ann's row doesn't give ann bob's key.
	if _, err := s.Pool.Exec(ctx, `UPDATE user_keys a SET wrapped_key = b.wrapped_key, nonce = b.nonce
		FROM user_keys b WHERE a.user_id = $1 AND b.user_id = $2`, ann, bob); err != nil {
		t.Fatal(err)
	}
	if _, err := ring.Get(ctx, s.Q, ann); !errors.Is(err, authkeys.ErrOpen) {
		t.Errorf("swapped key: %v", err)
	}
}
