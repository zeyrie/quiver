package auth

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/zeyrie/gokit/secret"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// Session is a browser's session, without its token.
type Session struct {
	ID             uuid.UUID
	UserID         uuid.UUID
	Stage          Stage
	UserAgent      string
	IP             netip.Addr // invalid if unknown
	CreatedAt      time.Time
	LastSeenAt     time.Time // accurate to about an hour
	ExpiresAt      time.Time
	TOTPVerifiedAt *time.Time
}

func sessionFromRow(row db.Session) Session {
	s := Session{
		ID: row.ID, UserID: row.UserID, Stage: Stage(row.Stage), UserAgent: row.UserAgent,
		CreatedAt: row.CreatedAt, LastSeenAt: row.LastSeenAt, ExpiresAt: row.ExpiresAt, TOTPVerifiedAt: row.TotpVerifiedAt,
	}
	if row.Ip != nil {
		s.IP = *row.Ip
	}
	return s
}

// Started is a session together with its token, which goes into the cookie and can't be read again.
type Started struct {
	Session Session
	Token   string
}

// Current is the session of the request being served.
type Current struct {
	Session Session
	// Refreshed is true when the sliding expiry just moved, so the cookie needs the new expiry.
	Refreshed bool
}

type currentKey struct{}

// WithCurrent returns a context that carries the request's session.
func WithCurrent(ctx context.Context, c Current) context.Context {
	return context.WithValue(ctx, currentKey{}, c)
}

// CurrentFrom returns the request's session, if it has one.
func CurrentFrom(ctx context.Context) (Current, bool) {
	c, ok := ctx.Value(currentKey{}).(Current)
	return c, ok
}

// ActorFor returns the actor of an active session.
func ActorFor(sess Session) actor.Actor {
	return actor.Actor{Kind: actor.User, ID: sess.UserID, OwnerID: sess.UserID}
}

// startSession inserts a session at stage for userID inside tx.
func (s *Service) startSession(ctx context.Context, tx store.Tx, userID uuid.UUID, stage Stage, client Client) (Started, error) {
	token, err := s.secrets.New()
	if err != nil {
		return Started{}, fmt.Errorf("auth: make session token: %w", err)
	}
	now := s.now()
	row, err := tx.Queries().InsertSession(ctx, db.InsertSessionParams{
		ID: s.o.IDs.New(), UserID: userID, TokenHash: secret.Hash(token), Stage: string(stage),
		ExpiresAt: now.Add(lifetimeOf(stage)), Now: now, UserAgent: client.storedUserAgent(), Ip: client.storedIP(),
	})
	if err != nil {
		return Started{}, fmt.Errorf("auth: start session: %w", err)
	}
	return Started{Session: sessionFromRow(row), Token: token}, nil
}

func lifetimeOf(stage Stage) time.Duration {
	switch stage {
	case StageTOTP:
		return pendingTOTPLifetime
	case StageTOTPSetup:
		return pendingSetupLifetime
	default:
		return SessionLifetime
	}
}

// activate completes sign-in for a session inside tx: it gets a new token, so the pending one stops working, and the
// full lifetime.
func (s *Service) activate(ctx context.Context, tx store.Tx, sessionID uuid.UUID) (Started, error) {
	token, err := s.secrets.New()
	if err != nil {
		return Started{}, fmt.Errorf("auth: make session token: %w", err)
	}
	now := s.now()
	row, err := tx.Queries().ActivateSession(ctx, db.ActivateSessionParams{
		ID: sessionID, TokenHash: secret.Hash(token), ExpiresAt: now.Add(SessionLifetime), Now: now,
	})
	if err != nil {
		return Started{}, fmt.Errorf("auth: activate session: %w", err)
	}
	return Started{Session: sessionFromRow(row), Token: token}, nil
}

// Authenticate returns the live session that token belongs to, at any stage. Active sessions have their sliding
// expiry moved, at most once per hour. Every token that isn't valid gives ErrSignInRequired.
func (s *Service) Authenticate(ctx context.Context, token string) (Current, error) {
	if token == "" {
		return Current{}, ErrSignInRequired()
	}
	now := s.now()
	row, err := s.o.Store.Q.GetLiveSessionByTokenHash(ctx, db.GetLiveSessionByTokenHashParams{TokenHash: secret.Hash(token), Now: now})
	if errors.Is(err, pgx.ErrNoRows) {
		return Current{}, ErrSignInRequired()
	}
	if err != nil {
		return Current{}, fmt.Errorf("auth: authenticate session: %w", err)
	}
	cur := Current{Session: sessionFromRow(row)}
	if Stage(row.Stage) != StageActive || now.Sub(row.LastSeenAt) < refreshEvery {
		return cur, nil
	}
	expiresAt := now.Add(SessionLifetime)
	changed, err := s.o.Store.Q.RefreshSession(ctx, db.RefreshSessionParams{
		ID: row.ID, Now: now, ExpiresAt: expiresAt, PreviousLastSeenAt: row.LastSeenAt,
	})
	if err != nil {
		// The session is valid either way.
		s.o.Logger.WarnContext(ctx, "failed to refresh session", "session_id", row.ID, "error", err)
		return cur, nil
	}
	if changed > 0 {
		cur.Session.LastSeenAt, cur.Session.ExpiresAt, cur.Refreshed = now, expiresAt, true
	}
	return cur, nil
}

// lockSession reads the live session that token belongs to inside tx, locks its user and then the session, and
// checks its stage.
func (s *Service) lockSession(ctx context.Context, tx store.Tx, token string, stages ...Stage) (Session, db.User, error) {
	now := s.now()
	row, err := tx.Queries().GetLiveSessionByTokenHash(ctx, db.GetLiveSessionByTokenHashParams{TokenHash: secret.Hash(token), Now: now})
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, db.User{}, ErrSignInRequired()
	}
	if err != nil {
		return Session{}, db.User{}, fmt.Errorf("auth: find session: %w", err)
	}
	user, err := tx.Queries().LockUser(ctx, row.UserID)
	if err != nil {
		return Session{}, db.User{}, fmt.Errorf("auth: lock user: %w", err)
	}
	// Read again under the lock: another request may have moved or ended it meanwhile.
	row, err = tx.Queries().LockLiveSession(ctx, db.LockLiveSessionParams{ID: row.ID, Now: now})
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, db.User{}, ErrSignInRequired()
	}
	if err != nil {
		return Session{}, db.User{}, fmt.Errorf("auth: lock session: %w", err)
	}
	if !stageIn(Stage(row.Stage), stages) || !bytesEqual(row.TokenHash, secret.Hash(token)) {
		return Session{}, db.User{}, errWrongStage()
	}
	return sessionFromRow(row), user, nil
}

func stageIn(stage Stage, stages []Stage) bool {
	for _, s := range stages {
		if s == stage {
			return true
		}
	}
	return false
}

func bytesEqual(a, b []byte) bool { return string(a) == string(b) }

// State returns the stage of the session token belongs to, and false for no valid session.
func (s *Service) State(ctx context.Context, token string) (Session, bool, error) {
	cur, err := s.Authenticate(ctx, token)
	if apperr.IsCode(err, CodeSignInRequired) {
		return Session{}, false, nil
	}
	if err != nil {
		return Session{}, false, err
	}
	return cur.Session, true, nil
}

// ListSessions returns the user's active sessions, newest first.
func (s *Service) ListSessions(ctx context.Context, who actor.Actor) ([]Session, error) {
	if who.Kind != actor.User {
		return nil, apperr.Forbidden("", "only a signed-in user can list their sessions")
	}
	rows, err := s.o.Store.Q.ListActiveSessions(ctx, db.ListActiveSessionsParams{UserID: who.ID, Now: s.now()})
	if err != nil {
		return nil, fmt.Errorf("auth: list sessions: %w", err)
	}
	out := make([]Session, len(rows))
	for i, row := range rows {
		out[i] = sessionFromRow(row)
	}
	return out, nil
}

// SignOut ends the session token belongs to, at any stage. A token without a live session is fine: there is
// nothing to end.
func (s *Service) SignOut(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	return s.o.Store.InTx(ctx, func(tx store.Tx) error {
		now := s.now()
		row, err := tx.Queries().GetLiveSessionByTokenHash(ctx, db.GetLiveSessionByTokenHashParams{TokenHash: secret.Hash(token), Now: now})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("auth: find session: %w", err)
		}
		if _, err := tx.Queries().RevokeSession(ctx, db.RevokeSessionParams{ID: row.ID, UserID: row.UserID, Now: now}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("auth: end session: %w", err)
		}
		return s.record(ctx, tx, row.UserID, userActor(row.UserID), EventSessionSignedOut, subjectSession, row.ID, nil)
	})
}

// RevokeSession ends one of the user's own sessions. Another user's session is not found.
func (s *Service) RevokeSession(ctx context.Context, who actor.Actor, id uuid.UUID) error {
	if who.Kind != actor.User {
		return apperr.Forbidden("", "only a signed-in user can end their sessions")
	}
	return s.o.Store.InTx(ctx, func(tx store.Tx) error {
		_, err := tx.Queries().RevokeSession(ctx, db.RevokeSessionParams{ID: id, UserID: who.ID, Now: s.now()})
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("no such session")
		}
		if err != nil {
			return fmt.Errorf("auth: end session: %w", err)
		}
		return s.record(ctx, tx, who.ID, userActor(who.ID), EventSessionRevoked, subjectSession, id, nil)
	})
}

// RequireStepUp refuses unless the session had a TOTP code accepted within StepUpWindow. Sensitive actions
// (approving a machine, revealing a secret, changing grants, exporting a backup, connecting an MCP server) call it.
func (s *Service) RequireStepUp(ctx context.Context) error {
	cur, ok := CurrentFrom(ctx)
	if !ok || cur.Session.Stage != StageActive {
		return ErrSignInRequired()
	}
	return requireStepUp(cur.Session, s.now())
}

func requireStepUp(sess Session, now time.Time) error {
	if sess.TOTPVerifiedAt != nil && now.Sub(*sess.TOTPVerifiedAt) <= StepUpWindow {
		return nil
	}
	return apperr.Forbidden(CodeStepUpRequired, "confirm this action with a code from your authenticator app")
}

// StepUp accepts a TOTP code for the active session token belongs to, which then counts as recently verified.
func (s *Service) StepUp(ctx context.Context, token, code string) (Session, error) {
	var check codeCheck
	var sess Session
	err := s.o.Store.InTx(ctx, func(tx store.Tx) error {
		var err error
		if sess, _, err = s.lockSession(ctx, tx, token, StageActive); err != nil {
			return err
		}
		if check, err = s.checkTOTP(ctx, tx, sess.UserID, code, "step_up"); err != nil || !check.ok {
			return err // a wrong code commits its count
		}
		now := s.now()
		if err := tx.Queries().MarkSessionTOTPVerified(ctx, db.MarkSessionTOTPVerifiedParams{ID: sess.ID, Now: now}); err != nil {
			return fmt.Errorf("auth: record step-up: %w", err)
		}
		sess.TOTPVerifiedAt = &now
		return s.record(ctx, tx, sess.UserID, userActor(sess.UserID), EventStepUp, subjectSession, sess.ID, nil)
	})
	if err != nil {
		return Session{}, s.retryable(ctx, err)
	}
	return sess, s.checked(check)
}
