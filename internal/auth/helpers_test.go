package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"

	"crypto/rand"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zeyrie/quiver/internal/apperr"

	"github.com/pquerna/otp/totp"
)

const testSecret = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP" // generated fake

func codeAt(t *testing.T, at time.Time) string {
	t.Helper()
	c, err := totp.GenerateCodeCustom(testSecret, at, totpOpts)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMatchStep(t *testing.T) {
	now := time.Date(2026, 12, 25, 9, 0, 15, 0, time.UTC)
	cur := step(now)
	tests := []struct {
		name     string
		at       time.Time
		lastUsed int64
		want     bool
	}{
		{"current step", now, 0, true},
		{"one step behind", now.Add(-30 * time.Second), 0, true},
		{"one step ahead", now.Add(30 * time.Second), 0, true},
		{"two steps behind", now.Add(-60 * time.Second), 0, false},
		{"two steps ahead", now.Add(60 * time.Second), 0, false},
		{"current step already used", now, cur, false},
		{"older than the last used", now.Add(-30 * time.Second), cur, false},
		{"newer than the last used", now.Add(30 * time.Second), cur, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := matchStep(testSecret, codeAt(t, tt.at), now, tt.lastUsed)
			if ok != tt.want || (ok && got != step(tt.at)) {
				t.Errorf("matchStep = %d %v, want step %d %v", got, ok, step(tt.at), tt.want)
			}
		})
	}
	spaced := codeAt(t, now)
	spaced = spaced[:3] + " " + spaced[3:]
	if _, ok := matchStep(testSecret, spaced, now, 0); !ok {
		t.Error("a code with a space is refused")
	}
	for _, bad := range []string{"", "12345", "1234567", "abcdef"} {
		if _, ok := matchStep(testSecret, bad, now, 0); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRecoveryCodes(t *testing.T) {
	cheap := Argon2Params{Memory: 64, Time: 1, Threads: 1}
	pattern := regexp.MustCompile(`^[a-z2-9]{5}-[a-z2-9]{5}$`)
	seen := map[string]bool{}
	for range 50 {
		code, err := newRecoveryCode(rand.Reader)
		if err != nil || !pattern.MatchString(code) || strings.ContainsAny(code, "01ilo") {
			t.Fatalf("code %q, %v", code, err)
		}
		if seen[code] {
			t.Fatalf("repeated code %q", code)
		}
		seen[code] = true
	}
	code, _ := newRecoveryCode(rand.Reader)
	hash, err := hashRecoveryCode(rand.Reader, cheap, code)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=64,t=1,p=1$") || strings.Contains(hash, code) {
		t.Errorf("hash = %s", hash)
	}
	for _, variant := range []string{code, strings.ToUpper(code), strings.ReplaceAll(code, "-", ""), " " + strings.ReplaceAll(code, "-", " ") + " "} {
		if ok, err := recoveryCodeMatches(hash, variant); !ok || err != nil {
			t.Errorf("%q: %v %v", variant, ok, err)
		}
	}
	other, _ := newRecoveryCode(rand.Reader)
	if ok, _ := recoveryCodeMatches(hash, other); ok {
		t.Error("another code matches")
	}
	// The same code hashes differently each time (salt).
	if again, _ := hashRecoveryCode(rand.Reader, cheap, code); again == hash {
		t.Error("no salt")
	}
	for _, bad := range []string{"", "$argon2i$v=19$m=64,t=1,p=1$c2FsdA$aGFzaA", "$argon2id$v=19$m=x$c2FsdA$aGFzaA", "$argon2id$v=19$m=64,t=1,p=1$!!$aGFzaA"} {
		if _, err := recoveryCodeMatches(bad, code); err == nil {
			t.Errorf("malformed hash %q accepted", bad)
		}
	}
}

func TestRequireStepUpWindow(t *testing.T) {
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	at := now.Add(-StepUpWindow)
	if err := requireStepUp(Session{TOTPVerifiedAt: &at}, now); err != nil {
		t.Errorf("exactly 5 minutes: %v", err)
	}
	old := at.Add(-time.Second)
	if err := requireStepUp(Session{TOTPVerifiedAt: &old}, now); err == nil {
		t.Error("older than 5 minutes passes")
	}
	if err := requireStepUp(Session{}, now); err == nil {
		t.Error("never verified passes")
	}
}

func TestClientStoredValues(t *testing.T) {
	c := Client{UserAgent: strings.Repeat("é", 400) + "\x00"}
	if ua := c.storedUserAgent(); len(ua) > maxUserAgent || strings.Contains(ua, "\x00") || !strings.HasPrefix(ua, "é") {
		t.Errorf("user agent %d bytes", len(ua))
	}
	if c.storedIP() != nil {
		t.Error("unknown IP stored")
	}
}

// A deadlock or serialization failure becomes a retryable 409 and a warning with the SQLSTATE only.
func TestRetryable(t *testing.T) {
	var logs bytes.Buffer
	s := &Service{o: Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))}}
	for _, code := range []string{"40P01", "40001"} {
		err := s.retryable(context.Background(), fmt.Errorf("auth: lock user: %w", &pgconn.PgError{Code: code, Message: "deadlock detected"}))
		if !apperr.IsCode(err, CodeRetry) || !apperr.IsKind(err, apperr.KindConflict) {
			t.Errorf("%s: %v", code, err)
		}
		if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "sqlstate="+code) {
			t.Errorf("%s not logged: %s", code, logs.String())
		}
	}
	other := errors.New("boom")
	logs.Reset()
	if err := s.retryable(context.Background(), other); !errors.Is(err, other) || logs.Len() != 0 {
		t.Errorf("other error: %v, logs %q", err, logs.String())
	}
}
