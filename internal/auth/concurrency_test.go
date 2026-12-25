package auth_test

import (
	"sync"
	"testing"

	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/auth/authtest"
)

// Each test runs n requests at once on separate connections (READ COMMITTED, store.InTx) and checks that the
// single-use and counting rules hold exactly.

const racers = 8

// race runs fn(i) for i in [0, n) at the same moment and returns the errors.
func race(n int, fn func(i int) error) []error {
	errs := make([]error, n)
	var ready, wg sync.WaitGroup
	start := make(chan struct{})
	ready.Add(n)
	for i := range n {
		wg.Go(func() {
			ready.Done()
			<-start
			errs[i] = fn(i)
		})
	}
	ready.Wait()
	close(start)
	wg.Wait()
	return errs
}

// tally counts nil errors and the codes of the others; an error without one of the allowed codes fails the test.
func tally(t *testing.T, errs []error, allowed ...string) (ok int, codes map[string]int) {
	t.Helper()
	codes = map[string]int{}
	for _, err := range errs {
		if err == nil {
			ok++
			continue
		}
		matched := false
		for _, code := range allowed {
			if apperr.IsCode(err, code) {
				codes[code]++
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("unexpected error: %v", err)
		}
	}
	return ok, codes
}

func TestConcurrentConfirmOfOneLink(t *testing.T) {
	f := authtest.NewWithConns(t, racers+2)
	f.CreateAndSetUp("ann", "ann@example.com", true)
	link, err := f.Auth.IssueLoginLink(ctx, "ann")
	if err != nil {
		t.Fatal(err)
	}
	token := authtest.Token(t, link)
	errs := race(racers, func(int) error {
		_, err := f.Auth.ConfirmLink(ctx, token, auth.Client{})
		return err
	})
	if ok, _ := tally(t, errs, auth.CodeSignInFailed); ok != 1 {
		t.Errorf("%d confirms succeeded, want 1", ok)
	}
}

// Two different links of one user, confirmed at once: one wins (using a link closes the others), and nothing
// deadlocks. Repeated, since a deadlock depends on timing.
func TestConcurrentConfirmOfTwoLinks(t *testing.T) {
	f := authtest.NewWithConns(t, 4)
	f.CreateAndSetUp("ann", "ann@example.com", true)
	for round := range 20 {
		var tokens [2]string
		for i := range tokens {
			link, err := f.Auth.IssueLoginLink(ctx, "ann")
			if err != nil {
				t.Fatal(err)
			}
			tokens[i] = authtest.Token(t, link)
		}
		errs := race(2, func(i int) error {
			_, err := f.Auth.ConfirmLink(ctx, tokens[i], auth.Client{})
			return err
		})
		if ok, _ := tally(t, errs, auth.CodeSignInFailed); ok != 1 {
			t.Fatalf("round %d: %d confirms succeeded, want 1", round, ok)
		}
	}
}

func TestConcurrentTOTPCode(t *testing.T) {
	f := authtest.NewWithConns(t, racers+2)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	// One fewer than would lock: every refusal is a replay.
	n := auth.MaxFailedCodes
	tokens := make([]string, n)
	for i := range tokens {
		tokens[i] = pendingTOTP(t, f, "ann")
	}
	code := f.Code(ann.Secret)
	errs := race(n, func(i int) error {
		_, err := f.Auth.VerifyTOTP(ctx, tokens[i], code)
		return err
	})
	if ok, codes := tally(t, errs, auth.CodeInvalidCode); ok != 1 || codes[auth.CodeInvalidCode] != n-1 {
		t.Errorf("%d accepted, %v; want 1 and %d invalid", ok, codes, n-1)
	}
}

func TestConcurrentRecoveryCode(t *testing.T) {
	f := authtest.NewWithConns(t, racers+2)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	n := auth.MaxFailedCodes
	tokens := make([]string, n)
	for i := range tokens {
		tokens[i] = pendingTOTP(t, f, "ann")
	}
	errs := race(n, func(i int) error {
		_, err := f.Auth.UseRecoveryCode(ctx, tokens[i], ann.RecoveryCodes[0])
		return err
	})
	if ok, codes := tally(t, errs, auth.CodeInvalidCode); ok != 1 || codes[auth.CodeInvalidCode] != n-1 {
		t.Errorf("%d accepted, %v; want 1 and %d invalid", ok, codes, n-1)
	}
	if left := count(t, f, "SELECT count(*) FROM recovery_codes WHERE user_id = $1 AND used_at IS NULL", ann.User.ID); left != 9 {
		t.Errorf("%d codes left, want 9", left)
	}
}

// More wrong codes at once than the limit: exactly one lockout, and the counter is exact.
func TestConcurrentWrongCodes(t *testing.T) {
	f := authtest.NewWithConns(t, racers+2)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	token := pendingTOTP(t, f, "ann")
	n := auth.MaxFailedCodes + 3
	errs := race(n, func(int) error {
		_, err := f.Auth.VerifyTOTP(ctx, token, "000000")
		return err
	})
	_, codes := tally(t, errs, auth.CodeInvalidCode, auth.CodeTOTPLocked)
	if codes[auth.CodeInvalidCode] != auth.MaxFailedCodes-1 || codes[auth.CodeTOTPLocked] != 4 {
		t.Errorf("results %v, want %d invalid and 4 locked", codes, auth.MaxFailedCodes-1)
	}
	if n := count(t, f, "SELECT count(*) FROM events WHERE owner_id = $1 AND kind = $2", ann.User.ID, auth.EventTOTPLocked); n != 1 {
		t.Errorf("%d lock events, want 1", n)
	}
	if n := count(t, f, "SELECT count(*) FROM events WHERE owner_id = $1 AND kind = $2", ann.User.ID, auth.EventSignInFailed); n != auth.MaxFailedCodes {
		t.Errorf("%d failure events, want %d", n, auth.MaxFailedCodes)
	}
	if n := count(t, f, "SELECT consecutive_lockouts FROM users_totp WHERE user_id = $1", ann.User.ID); n != 1 {
		t.Errorf("consecutive lockouts = %d, want 1", n)
	}
	if n := count(t, f, "SELECT failed_attempts FROM users_totp WHERE user_id = $1", ann.User.ID); n != 0 {
		t.Errorf("failed attempts = %d, want 0 after the lock", n)
	}
}

func TestConcurrentCreateOwner(t *testing.T) {
	f := authtest.NewWithConns(t, racers+2)
	errs := race(racers, func(i int) error {
		_, err := f.Auth.CreateOwner(ctx, "owner"+string(rune('a'+i)), "owner"+string(rune('a'+i))+"@example.com")
		return err
	})
	if ok, _ := tally(t, errs, "owner_exists"); ok != 1 {
		t.Errorf("%d owners created, want 1", ok)
	}
	if n := count(t, f, "SELECT count(*) FROM users WHERE role = 'owner'"); n != 1 {
		t.Errorf("%d owners in the database", n)
	}
}
