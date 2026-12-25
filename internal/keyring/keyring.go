// Package keyring keeps each user's server-side auth key (internal/authkeys) in the user_keys table: it creates it
// with the user, unwraps it to seal and open that user's sign-in material (TOTP secrets), rewraps every key when the
// master key rotates, and deletes it to shred that material. It has nothing to do with the end-to-end vault (ADR-015).
package keyring

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/zeyrie/gokit/clock"

	"github.com/zeyrie/quiver/internal/authkeys"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// Keyring stores user keys wrapped by the master key.
type Keyring struct {
	master *authkeys.Master
	clock  clock.Clock
}

// New returns a Keyring.
func New(v *authkeys.Master, c clock.Clock) *Keyring { return &Keyring{master: v, clock: c} }

// Create makes and stores a key for a new user inside tx, and returns it ready to use.
func (k *Keyring) Create(ctx context.Context, tx store.Tx, userID uuid.UUID) (*authkeys.UserKey, error) {
	key, wrapped, err := k.master.NewUserKey(userID)
	if err != nil {
		return nil, err
	}
	err = tx.Queries().InsertUserKey(ctx, db.InsertUserKeyParams{
		UserID: userID, WrappedKey: wrapped.WrappedKey, Nonce: wrapped.Nonce,
		KekVersion: int32(wrapped.KEKVersion), //nolint:gosec // G115: small version numbers
		Now:        k.clock.Now(),
	})
	if err != nil {
		return nil, fmt.Errorf("keyring: store user key: %w", err)
	}
	return key, nil
}

// Get unwraps userID's key. Without one it returns an error wrapping authkeys.ErrUserKeyMissing: the user's encrypted
// values can't be recovered.
func (k *Keyring) Get(ctx context.Context, q *db.Queries, userID uuid.UUID) (*authkeys.UserKey, error) {
	row, err := q.GetUserKey(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("keyring: user %s: %w", userID, authkeys.ErrUserKeyMissing)
	}
	if err != nil {
		return nil, fmt.Errorf("keyring: read user key: %w", err)
	}
	key, err := k.master.OpenUserKey(wrappedOf(row), userID)
	if err != nil {
		return nil, fmt.Errorf("keyring: user %s: %w", userID, err)
	}
	return key, nil
}

// ErrWrongMasterKey means the configured master key can't unwrap the stored user keys.
var ErrWrongMasterKey = errors.New("keyring: the master key can't unwrap the stored user keys: " +
	"QUIVER_MASTER_KEY (or QUIVER_MASTER_KEY_FILE) is not the key this database was set up with")

// Check unwraps one stored user key, if there is any, so a server with the wrong master key refuses to start instead
// of failing every sign-in.
//
// TODO(rotate-master-key): check one key per kek_version still stored, so a half-finished rotation with a missing old
// key is caught too.
func (k *Keyring) Check(ctx context.Context, q *db.Queries) error {
	row, err := q.GetAnyUserKey(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("keyring: read a user key: %w", err)
	}
	if _, err := k.master.OpenUserKey(wrappedOf(row), row.UserID); err != nil {
		return ErrWrongMasterKey
	}
	return nil
}

// Shred deletes userID's key inside tx. Everything sealed with it becomes unrecoverable.
func (k *Keyring) Shred(ctx context.Context, tx store.Tx, userID uuid.UUID) error {
	if _, err := tx.Queries().DeleteUserKey(ctx, userID); err != nil {
		return fmt.Errorf("keyring: delete user key: %w", err)
	}
	return nil
}

// RewrapAll wraps every user key that isn't wrapped by the current master key yet with it, inside tx, and returns
// how many it changed. Master key rotation calls it; no encrypted value changes.
func (k *Keyring) RewrapAll(ctx context.Context, tx store.Tx) (int, error) {
	rows, err := tx.Queries().ListUserKeys(ctx)
	if err != nil {
		return 0, fmt.Errorf("keyring: list user keys: %w", err)
	}
	changed := 0
	for _, row := range rows {
		if int(row.KekVersion) == k.master.CurrentVersion() {
			continue
		}
		w, err := k.master.RewrapUserKey(wrappedOf(row), row.UserID)
		if err != nil {
			return changed, fmt.Errorf("keyring: rewrap key of user %s: %w", row.UserID, err)
		}
		err = tx.Queries().UpdateUserKey(ctx, db.UpdateUserKeyParams{
			UserID: row.UserID, WrappedKey: w.WrappedKey, Nonce: w.Nonce,
			KekVersion: int32(w.KEKVersion), //nolint:gosec // G115: small version numbers
		})
		if err != nil {
			return changed, fmt.Errorf("keyring: store rewrapped key: %w", err)
		}
		changed++
	}
	return changed, nil
}

func wrappedOf(row db.UserKey) authkeys.WrappedUserKey {
	return authkeys.WrappedUserKey{WrappedKey: row.WrappedKey, Nonce: row.Nonce, KEKVersion: int(row.KekVersion)}
}
