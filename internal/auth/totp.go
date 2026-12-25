package auth

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"image/png"
	"strings"
	"time"
	"uuid"

	"github.com/zeyrie/gokit/mail"

	"github.com/jackc/pgx/v5"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/zeyrie/quiver/internal/authkeys"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// TOTP parameters (RFC 6238), chosen for authenticator compatibility.
const (
	totpIssuer  = "Quiver"
	totpPeriod  = 30
	totpDigits  = otp.DigitsSix
	totpSkew    = 1 // steps of clock drift accepted either way
	totpSecretN = 20
	qrSize      = 256
)

var totpOpts = totp.ValidateOpts{Period: totpPeriod, Digits: totpDigits, Algorithm: otp.AlgorithmSHA1}

// step returns the TOTP time step of t.
func step(t time.Time) int64 { return t.Unix() / totpPeriod }

// cleanCode removes the spaces and dashes people type or paste with a code, as in "123 456".
func cleanCode(code string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' {
			return -1
		}
		return r
	}, strings.TrimSpace(code))
}

// matchStep returns the step within ±totpSkew of now whose code is code and that comes after lastUsed, so every
// step is accepted only once. It compares in constant time and checks every candidate step.
func matchStep(secretB32, code string, now time.Time, lastUsed int64) (int64, bool) {
	code = cleanCode(code)
	if len(code) != int(totpDigits) {
		return 0, false
	}
	current := step(now)
	var matched int64
	found := false
	for s := current - totpSkew; s <= current+totpSkew; s++ {
		want, err := totp.GenerateCodeCustom(secretB32, time.Unix(s*totpPeriod, 0), totpOpts)
		if err != nil {
			return 0, false
		}
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 && s > lastUsed && !found {
			matched, found = s, true
		}
	}
	return matched, found
}

// Enrollment is a TOTP secret being set up, shown once on the setup page.
type Enrollment struct {
	// URI is the otpauth:// URI (issuer Quiver, account = email). It contains the secret.
	URI string
	// Secret is the base32 secret, for typing it in by hand.
	Secret string
	// QRCode is a PNG of URI as a data: URI.
	QRCode string
}

func newEnrollment(key *otp.Key) (Enrollment, error) {
	img, err := key.Image(qrSize, qrSize)
	if err != nil {
		return Enrollment{}, fmt.Errorf("auth: draw QR code: %w", err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return Enrollment{}, fmt.Errorf("auth: encode QR code: %w", err)
	}
	return Enrollment{
		URI:    key.URL(),
		Secret: key.Secret(),
		QRCode: "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()),
	}, nil
}

func totpAAD(userID uuid.UUID) []byte { return []byte("totp:" + userID.String()) }
func enrollmentAAD(sessionID uuid.UUID) []byte {
	return []byte("totp-enrollment:" + sessionID.String())
}

func (s *Service) openTOTP(ctx context.Context, q *db.Queries, row db.UsersTotp) (string, error) {
	key, err := s.o.Keys.Get(ctx, q, row.UserID)
	if err != nil {
		return "", fmt.Errorf("auth: TOTP secret: %w", err)
	}
	plain, err := key.Open(authkeys.Sealed{Ciphertext: row.SecretCiphertext, Nonce: row.Nonce, WrappedDEK: row.WrappedDek},
		totpAAD(row.UserID))
	if err != nil {
		return "", fmt.Errorf("auth: open TOTP secret of user %s: %w", row.UserID, err)
	}
	return string(plain), nil
}

// codeCheck is what checking a TOTP or recovery code found out. A wrong code is not an error of the transaction:
// its failure count has to be committed.
type codeCheck struct {
	ok          bool
	lockedUntil time.Time     // set when TOTP is (now) locked
	notice      *mail.Message // the lockout notice, when this check locked TOTP; sent after the commit
}

// checked sends the lockout notice, if this check locked TOTP, and returns the check's error. Call it after the
// transaction committed.
func (s *Service) checked(c codeCheck) error {
	if c.notice != nil {
		s.send("lockout notice", *c.notice)
	}
	return c.err()
}

func (c codeCheck) err() error {
	switch {
	case c.ok:
		return nil
	case !c.lockedUntil.IsZero():
		return errLocked(c.lockedUntil)
	default:
		return errInvalidCode()
	}
}

// lockedTOTP returns the user's TOTP row inside tx, which holds the lock on the user, and whether it's locked now.
func (s *Service) lockedTOTP(ctx context.Context, tx store.Tx, userID uuid.UUID) (db.UsersTotp, bool, error) {
	row, err := tx.Queries().GetUserTOTP(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.UsersTotp{}, false, nil
	}
	if err != nil {
		return db.UsersTotp{}, false, fmt.Errorf("auth: read TOTP: %w", err)
	}
	return row, true, nil
}

// checkTOTP checks code against the user's TOTP inside tx, which must hold the lock on the user (LockUser). It records
// success (the step, so it can't be used again) or failure (and the lock after MaxFailedCodes).
func (s *Service) checkTOTP(ctx context.Context, tx store.Tx, userID uuid.UUID, code, during string) (codeCheck, error) {
	now := s.now()
	row, ok, err := s.lockedTOTP(ctx, tx, userID)
	if err != nil {
		return codeCheck{}, err
	}
	if !ok {
		return codeCheck{}, nil // no TOTP: nothing can match, and there is no counter
	}
	if row.LockedUntil != nil && now.Before(*row.LockedUntil) {
		return codeCheck{lockedUntil: *row.LockedUntil}, nil
	}
	secretB32, err := s.openTOTP(ctx, tx.Queries(), row)
	if err != nil {
		return codeCheck{}, err
	}
	matched, ok := matchStep(secretB32, code, now, row.LastUsedStep)
	if !ok {
		return s.recordFailure(ctx, tx, row, during)
	}
	if err := tx.Queries().RecordTOTPSuccess(ctx, db.RecordTOTPSuccessParams{UserID: userID, LastUsedStep: matched, Now: now}); err != nil {
		return codeCheck{}, fmt.Errorf("auth: record TOTP use: %w", err)
	}
	return codeCheck{ok: true}, nil
}

// recordFailure counts a wrong code against the user's TOTP, and locks it after MaxFailedCodes.
func (s *Service) recordFailure(ctx context.Context, tx store.Tx, row db.UsersTotp, during string) (codeCheck, error) {
	now := s.now()
	failed, lockouts := row.FailedAttempts+1, row.ConsecutiveLockouts
	var lockedUntil *time.Time
	if failed >= MaxFailedCodes {
		lockouts++
		until := now.Add(lockDuration(lockouts))
		lockedUntil, failed = &until, 0
	}
	err := tx.Queries().RecordTOTPFailure(ctx, db.RecordTOTPFailureParams{
		UserID: row.UserID, FailedAttempts: failed, LockedUntil: lockedUntil, ConsecutiveLockouts: lockouts, Now: now,
	})
	if err != nil {
		return codeCheck{}, fmt.Errorf("auth: record wrong code: %w", err)
	}
	if err := s.record(ctx, tx, row.UserID, userActor(row.UserID), EventSignInFailed, subjectUser, row.UserID,
		map[string]any{"reason": "wrong_code", "step": during}); err != nil {
		return codeCheck{}, err
	}
	if lockedUntil == nil {
		return codeCheck{}, nil
	}
	if err := s.record(ctx, tx, row.UserID, userActor(row.UserID), EventTOTPLocked, subjectUser, row.UserID,
		map[string]any{"until": lockedUntil.UTC().Format(time.RFC3339)}); err != nil {
		return codeCheck{}, err
	}
	user, err := tx.Queries().GetUser(ctx, row.UserID)
	if err != nil {
		return codeCheck{}, fmt.Errorf("auth: read user: %w", err)
	}
	notice := lockedEmail(user.Email, *lockedUntil)
	return codeCheck{lockedUntil: *lockedUntil, notice: &notice}, nil
}

// lockDuration is how long the nth lockout in a row lasts: LockDuration, doubled for every earlier one, at most
// MaxLockDuration.
func lockDuration(n int32) time.Duration {
	d := LockDuration
	for i := int32(1); i < n && d < MaxLockDuration; i++ {
		d *= 2
	}
	return min(d, MaxLockDuration)
}

// record appends an event about ownerID's account.
func (s *Service) record(ctx context.Context, tx store.Tx, ownerID uuid.UUID, who events.Actor, kind, subjectType string,
	subjectID uuid.UUID, data map[string]any) error {
	e := events.Event{OwnerID: ownerID, Actor: who, Kind: kind, SubjectType: subjectType, SubjectID: subjectID}
	if data != nil {
		e.Data = data
	}
	_, err := s.o.Events.Append(ctx, tx, e)
	return err
}
