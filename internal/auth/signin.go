package auth

import (
	"context"
	"fmt"
	"uuid"

	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// VerifyTOTP completes sign-in for the session token belongs to, which is at StageTOTP. The session gets a new token.
// A wrong code counts towards the lock (MaxFailedCodes).
func (s *Service) VerifyTOTP(ctx context.Context, token, code string) (Started, error) {
	var check codeCheck
	var started Started
	err := s.o.Store.InTx(ctx, func(tx store.Tx) error {
		sess, _, err := s.lockSession(ctx, tx, token, StageTOTP)
		if err != nil {
			return err
		}
		if check, err = s.checkTOTP(ctx, tx, sess.UserID, code, "sign_in"); err != nil || !check.ok {
			return err // a wrong code commits its count
		}
		if started, err = s.activate(ctx, tx, sess.ID); err != nil {
			return err
		}
		return s.record(ctx, tx, sess.UserID, userActor(sess.UserID), EventSignInSucceeded, subjectSession, sess.ID,
			map[string]any{"method": "totp"})
	})
	if err != nil {
		return Started{}, s.retryable(ctx, err)
	}
	if err := s.checked(check); err != nil {
		return Started{}, err
	}
	return started, nil
}

// UseRecoveryCode replaces the TOTP step once for the session token belongs to, which is at StageTOTP. The code is
// used up, and the session moves to StageTOTPSetup: a new TOTP has to be set up before it's signed in. The old TOTP
// and the other recovery codes keep working until then, so giving up half-way locks nobody out. The address on file
// is told that a recovery code was used. A wrong code counts towards the lock, as a wrong TOTP code does.
func (s *Service) UseRecoveryCode(ctx context.Context, token, code string) (Session, error) {
	var check codeCheck
	var sess Session
	var user db.User
	var left int
	err := s.o.Store.InTx(ctx, func(tx store.Tx) error {
		var err error
		if sess, user, err = s.lockSession(ctx, tx, token, StageTOTP); err != nil {
			return err
		}
		row, hasTOTP, err := s.lockedTOTP(ctx, tx, sess.UserID)
		if err != nil || !hasTOTP {
			return err // without TOTP the session would be at StageTOTPSetup; check stays not ok
		}
		if row.LockedUntil != nil && s.now().Before(*row.LockedUntil) {
			check = codeCheck{lockedUntil: *row.LockedUntil}
			return nil
		}
		matched, remaining, err := s.matchRecoveryCode(ctx, tx, sess.UserID, code)
		if err != nil {
			return err
		}
		if matched == nil {
			check, err = s.recordFailure(ctx, tx, row, "recovery_code")
			return err
		}
		check.ok = true
		now := s.now()
		q := tx.Queries()
		if err := q.UseRecoveryCode(ctx, db.UseRecoveryCodeParams{ID: *matched, Now: now}); err != nil {
			return fmt.Errorf("auth: use recovery code: %w", err)
		}
		if err := q.RecordTOTPSuccess(ctx, db.RecordTOTPSuccessParams{UserID: sess.UserID, LastUsedStep: row.LastUsedStep, Now: now}); err != nil {
			return fmt.Errorf("auth: reset wrong codes: %w", err)
		}
		expires := now.Add(pendingSetupLifetime)
		err = q.SetSessionStage(ctx, db.SetSessionStageParams{ID: sess.ID, Stage: string(StageTOTPSetup), ExpiresAt: expires, Now: now})
		if err != nil {
			return fmt.Errorf("auth: move session to TOTP setup: %w", err)
		}
		sess.Stage, sess.ExpiresAt, left = StageTOTPSetup, expires, remaining
		return s.record(ctx, tx, sess.UserID, userActor(sess.UserID), EventRecoveryCodeUsed, subjectUser, sess.UserID,
			map[string]any{"remaining": remaining, "session_id": sess.ID.String()})
	})
	if err != nil {
		return Session{}, s.retryable(ctx, err)
	}
	if err := s.checked(check); err != nil {
		return Session{}, err
	}
	s.send("recovery code notice", recoveryCodeUsedEmail(user.Email, left))
	return sess, nil
}

// matchRecoveryCode returns the ID of the user's unused recovery code that code is, or nil, and how many unused codes
// remain after using it. It checks every code, so the time taken doesn't say which one matched.
func (s *Service) matchRecoveryCode(ctx context.Context, tx store.Tx, userID uuid.UUID, code string) (*uuid.UUID, int, error) {
	codes, err := tx.Queries().ListUnusedRecoveryCodes(ctx, userID)
	if err != nil {
		return nil, 0, fmt.Errorf("auth: list recovery codes: %w", err)
	}
	if len(normalizeRecoveryCode(code)) != recoveryLen {
		return nil, len(codes), nil
	}
	var matched *uuid.UUID
	for _, c := range codes {
		ok, err := recoveryCodeMatches(c.CodeHash, code)
		if err != nil {
			return nil, 0, fmt.Errorf("auth: recovery code %s: %w", c.ID, err)
		}
		if ok && matched == nil {
			id := c.ID
			matched = &id
		}
	}
	if matched == nil {
		return nil, len(codes), nil
	}
	return matched, len(codes) - 1, nil
}
