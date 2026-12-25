package auth

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/pquerna/otp/totp"

	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/authkeys"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// BeginTOTPSetup makes a new TOTP secret for the session token belongs to, which is at StageTOTPSetup, and returns
// it for the setup page. Calling it again replaces the secret (e.g. after reloading the page). Nothing changes for the
// user until ConfirmTOTPSetup.
func (s *Service) BeginTOTPSetup(ctx context.Context, token string) (Enrollment, error) {
	return store.InTxValue(ctx, s.o.Store, func(tx store.Tx) (Enrollment, error) {
		sess, user, err := s.lockSession(ctx, tx, token, StageTOTPSetup)
		if err != nil {
			return Enrollment{}, err
		}
		key, err := totp.Generate(totp.GenerateOpts{
			Issuer: totpIssuer, AccountName: user.Email, Period: totpPeriod, SecretSize: totpSecretN,
			Digits: totpDigits, Algorithm: totpOpts.Algorithm, Rand: s.o.Random,
		})
		if err != nil {
			return Enrollment{}, fmt.Errorf("auth: make TOTP secret: %w", err)
		}
		userKey, err := s.o.Keys.Get(ctx, tx.Queries(), user.ID)
		if err != nil {
			return Enrollment{}, err
		}
		sealed, err := userKey.Seal([]byte(key.Secret()), enrollmentAAD(sess.ID))
		if err != nil {
			return Enrollment{}, err
		}
		err = tx.Queries().UpsertTOTPEnrollment(ctx, db.UpsertTOTPEnrollmentParams{
			SessionID: sess.ID, UserID: user.ID, SecretCiphertext: sealed.Ciphertext, Nonce: sealed.Nonce,
			WrappedDek: sealed.WrappedDEK, Now: s.now(),
		})
		if err != nil {
			return Enrollment{}, fmt.Errorf("auth: store TOTP enrollment: %w", err)
		}
		return newEnrollment(key)
	})
}

// SetupResult is a confirmed TOTP setup: the session is signed in, and the recovery codes are shown once.
type SetupResult struct {
	Started       Started
	RecoveryCodes []string
}

// ConfirmTOTPSetup checks code against the secret from BeginTOTPSetup. If it's right, that secret becomes the user's
// TOTP (replacing any old one), the old recovery codes are replaced by RecoveryCodeCount new ones, and the session is
// signed in with a new token. If the user had set up TOTP before (a replacement, after a recovery code or a reset), the
// address on file is told.
func (s *Service) ConfirmTOTPSetup(ctx context.Context, token, code string) (SetupResult, error) {
	var notify string
	result, err := store.InTxValue(ctx, s.o.Store, func(tx store.Tx) (SetupResult, error) {
		q := tx.Queries()
		sess, user, err := s.lockSession(ctx, tx, token, StageTOTPSetup)
		if err != nil {
			return SetupResult{}, err
		}
		enrollment, err := q.GetTOTPEnrollment(ctx, sess.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return SetupResult{}, apperr.Conflict(CodeWrongStage, "start the TOTP setup first")
		}
		if err != nil {
			return SetupResult{}, fmt.Errorf("auth: read TOTP enrollment: %w", err)
		}
		userKey, err := s.o.Keys.Get(ctx, q, user.ID)
		if err != nil {
			return SetupResult{}, err
		}
		plain, err := userKey.Open(authkeys.Sealed{
			Ciphertext: enrollment.SecretCiphertext, Nonce: enrollment.Nonce, WrappedDEK: enrollment.WrappedDek,
		}, enrollmentAAD(sess.ID))
		if err != nil {
			return SetupResult{}, fmt.Errorf("auth: open TOTP enrollment: %w", err)
		}
		secretB32 := string(plain)
		matched, ok := matchStep(secretB32, code, s.now(), 0)
		if !ok {
			return SetupResult{}, errInvalidCode()
		}
		sealed, err := userKey.Seal(plain, totpAAD(user.ID))
		clear(plain)
		if err != nil {
			return SetupResult{}, err
		}
		// user was read under its lock (lockSession), so this is the state before this setup.
		replaced := user.TotpFirstSetUpAt != nil
		if replaced {
			notify = user.Email
		}
		now := s.now()
		if err := q.MarkTOTPFirstSetUp(ctx, db.MarkTOTPFirstSetUpParams{ID: user.ID, Now: now}); err != nil {
			return SetupResult{}, fmt.Errorf("auth: record first TOTP setup: %w", err)
		}
		err = q.UpsertUserTOTP(ctx, db.UpsertUserTOTPParams{
			UserID: user.ID, SecretCiphertext: sealed.Ciphertext, Nonce: sealed.Nonce, WrappedDek: sealed.WrappedDEK,
			Now: now, LastUsedStep: matched,
		})
		if err != nil {
			return SetupResult{}, fmt.Errorf("auth: store TOTP: %w", err)
		}
		if err := q.DeleteTOTPEnrollment(ctx, sess.ID); err != nil {
			return SetupResult{}, fmt.Errorf("auth: delete TOTP enrollment: %w", err)
		}
		codes, err := s.replaceRecoveryCodes(ctx, tx, user.ID)
		if err != nil {
			return SetupResult{}, err
		}
		started, err := s.activate(ctx, tx, sess.ID)
		if err != nil {
			return SetupResult{}, err
		}
		who := userActor(user.ID)
		if err := s.record(ctx, tx, user.ID, who, EventTOTPSetupCompleted, subjectUser, user.ID,
			map[string]any{"session_id": sess.ID.String(), "recovery_codes": len(codes), "replaced": replaced}); err != nil {
			return SetupResult{}, err
		}
		if err := s.record(ctx, tx, user.ID, who, EventSignInSucceeded, subjectSession, sess.ID,
			map[string]any{"method": "totp_setup"}); err != nil {
			return SetupResult{}, err
		}
		return SetupResult{Started: started, RecoveryCodes: codes}, nil
	})
	if err != nil {
		return SetupResult{}, s.retryable(ctx, err)
	}
	if notify != "" {
		s.send("TOTP replaced notice", totpReplacedEmail(notify))
	}
	return result, nil
}

// replaceRecoveryCodes deletes the user's recovery codes and stores RecoveryCodeCount new ones, which it returns.
func (s *Service) replaceRecoveryCodes(ctx context.Context, tx store.Tx, userID uuid.UUID) ([]string, error) {
	q := tx.Queries()
	if _, err := q.DeleteRecoveryCodes(ctx, userID); err != nil {
		return nil, fmt.Errorf("auth: delete recovery codes: %w", err)
	}
	codes := make([]string, RecoveryCodeCount)
	for i := range codes {
		code, err := newRecoveryCode(s.o.Random)
		if err != nil {
			return nil, err
		}
		hash, err := hashRecoveryCode(s.o.Random, s.o.Argon2, code)
		if err != nil {
			return nil, err
		}
		if err := q.InsertRecoveryCode(ctx, db.InsertRecoveryCodeParams{ID: s.o.IDs.New(), UserID: userID, CodeHash: hash, Now: s.now()}); err != nil {
			return nil, fmt.Errorf("auth: store recovery code: %w", err)
		}
		codes[i] = code
	}
	return codes, nil
}
