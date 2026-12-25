package auth_test

import (
	"context"
	"errors"
	"testing"
	"uuid"

	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/auth/authtest"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// CreateOwner and CreateMember run the NewAccount hook once each, inside the account's transaction, with the new
// user's ID, after the user row and the user.created event exist.
func TestNewAccountHookRunsForNewUsers(t *testing.T) {
	type call struct {
		userID uuid.UUID
		// The user row is visible in the hook's transaction: it was written before the hook ran.
		userInTx bool
		// Event kinds recorded for the user so far: user.created alone, because the hook runs after it (the
		// setup link is issued after the hook).
		eventsSoFar []string
	}
	var calls []call
	f := authtest.NewWith(t, func(o *auth.Options) {
		o.NewAccount = func(ctx context.Context, tx store.Tx, userID uuid.UUID) error {
			u, err := tx.Queries().GetUser(ctx, userID)
			prior, err2 := tx.Queries().ListSubjectEvents(ctx, db.ListSubjectEventsParams{SubjectType: "user", SubjectID: &userID})
			var kinds []string
			for _, row := range prior {
				kinds = append(kinds, row.Kind)
			}
			calls = append(calls, call{userID: userID, userInTx: err == nil && u.ID == userID, eventsSoFar: kinds})
			if err2 != nil {
				t.Errorf("ListSubjectEvents in hook: %v", err2)
			}
			return nil
		}
	})
	owner, err := f.Auth.CreateOwner(ctx, "ann", "ann@example.com")
	if err != nil {
		t.Fatal(err)
	}
	member, err := f.Auth.CreateMember(ctx, "bob", "bob@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatalf("NewAccount called %d times, want 2: %+v", len(calls), calls)
	}
	for i, want := range []uuid.UUID{owner.User.ID, member.User.ID} {
		c := calls[i]
		if c.userID != want {
			t.Errorf("call %d: userID = %s, want %s", i, c.userID, want)
		}
		if !c.userInTx {
			t.Errorf("call %d: the user row isn't visible in the hook's transaction", i)
		}
		if len(c.eventsSoFar) != 1 || c.eventsSoFar[0] != auth.EventUserCreated {
			t.Errorf("call %d: events before the hook = %v, want [%s] (user.created is recorded before it)", i, c.eventsSoFar, auth.EventUserCreated)
		}
	}
	// user.created is recorded before the hook, then the setup link.
	for _, u := range []uuid.UUID{owner.User.ID, member.User.ID} {
		want := []string{auth.EventUserCreated, auth.EventLinkIssued}
		if kinds := eventKinds(t, f, u); len(kinds) != len(want) || kinds[0] != want[0] || kinds[1] != want[1] {
			t.Errorf("events of %s = %v, want %v", u, kinds, want)
		}
	}
}

// A hook that fails rolls the whole account back: no user row, no key, no events; and a second try works.
func TestNewAccountHookErrorRollsBackTheUser(t *testing.T) {
	boom := errors.New("account setup failed")
	fail := true
	f := authtest.NewWith(t, func(o *auth.Options) {
		o.NewAccount = func(_ context.Context, _ store.Tx, _ uuid.UUID) error {
			if fail {
				return boom
			}
			return nil
		}
	})
	_, err := f.Auth.CreateOwner(ctx, "ann", "ann@example.com")
	if !errors.Is(err, boom) {
		t.Fatalf("CreateOwner err = %v, want %v", err, boom)
	}
	var exists bool
	if err := f.Store.Pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE username = 'ann')").Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Error("the user row survived a failed NewAccount hook")
	}
	if n := count(t, f, "SELECT count(*) FROM user_keys"); n != 0 {
		t.Errorf("user keys = %d, want 0", n)
	}
	if n := count(t, f, "SELECT count(*) FROM events"); n != 0 {
		t.Errorf("events = %d, want 0", n)
	}
	if n := count(t, f, "SELECT count(*) FROM magic_links"); n != 0 {
		t.Errorf("links = %d, want 0", n)
	}

	// The same username works once the hook succeeds: nothing was left behind to clash with it.
	fail = false
	created, err := f.Auth.CreateOwner(ctx, "ann", "ann@example.com")
	if err != nil {
		t.Fatalf("second CreateOwner: %v", err)
	}
	if created.User.Username != "ann" || created.SetupLink == "" {
		t.Errorf("created = %+v", created)
	}
}
