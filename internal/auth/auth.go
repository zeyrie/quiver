// Package auth signs the owner in to the console (docs/08-security.md#console-sign-in, ADR-007): an emailed magic
// link, then a TOTP code. It also owns sessions, recovery codes, step-up and the break-glass admin commands.
//
// A sign-in moves one session through stages. Confirming a link (sign-in, setup or admin login link) starts a session
// in StageTOTP, or in StageTOTPSetup if the user has no TOTP yet. A TOTP code makes it StageActive; a recovery code
// moves it to StageTOTPSetup, where a new TOTP must be confirmed before it becomes active. Only active sessions are
// signed in: the others can do nothing but finish their stage.
//
// Secrets never leave this package except to their one recipient: link tokens go into the email (or the admin's
// terminal), session tokens into the cookie, recovery codes to the screen once, the TOTP secret into the setup page
// once. The database holds hashes, and the TOTP secret sealed with the user's server-side key (internal/authkeys). No error and no
// log line carries any of them.
package auth

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zeyrie/gokit/clock"
	"github.com/zeyrie/gokit/ids"
	"github.com/zeyrie/gokit/mail"
	"github.com/zeyrie/gokit/secret"

	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/keyring"
	"github.com/zeyrie/quiver/internal/store"
)

// Stage is how far a session has come in signing in.
type Stage string

// Session stages.
const (
	StageTOTP      Stage = "totp"       // the link was confirmed; a TOTP or recovery code is needed
	StageTOTPSetup Stage = "totp_setup" // TOTP must be set up before anything else
	StageActive    Stage = "active"     // signed in
)

// Purpose says what a link is for.
type Purpose string

// Link purposes.
const (
	PurposeSignIn    Purpose = "sign_in"    // emailed on request
	PurposeSetup     Purpose = "setup"      // printed by `admin create-owner`
	PurposeLoginLink Purpose = "login_link" // printed by `admin login-link`
)

// Lifetimes and limits from docs/08-security.md.
const (
	SignInLinkLifetime = 15 * time.Minute
	SetupLinkLifetime  = 24 * time.Hour
	LoginLinkLifetime  = 10 * time.Minute

	// SessionLifetime is how long an active session lasts after its last use (sliding expiry).
	SessionLifetime = 30 * 24 * time.Hour
	// refreshEvery limits how often use of a session is written, to avoid a write per request.
	refreshEvery = time.Hour
	// pendingTOTPLifetime and pendingSetupLifetime bound sessions that haven't finished signing in.
	pendingTOTPLifetime  = 15 * time.Minute
	pendingSetupLifetime = 30 * time.Minute

	// StepUpWindow is how recent a TOTP code must be for sensitive actions.
	StepUpWindow = 5 * time.Minute

	// MaxFailedCodes wrong TOTP or recovery codes lock TOTP for LockDuration.
	// Each further lockout in a row doubles the wait, up to MaxLockDuration, until a code is accepted.
	MaxFailedCodes  = 5
	LockDuration    = 15 * time.Minute
	MaxLockDuration = 24 * time.Hour

	// RecoveryCodeCount codes are made at every TOTP setup.
	RecoveryCodeCount = 10
)

// Error codes the console branches on.
const (
	CodeSignInFailed     = "sign_in_failed"     // the link is wrong, expired or used
	CodeInvalidCode      = "invalid_code"       // a wrong TOTP or recovery code
	CodeTOTPLocked       = "totp_locked"        // too many wrong codes
	CodeStepUpRequired   = "step_up_required"   // the action needs a TOTP code within StepUpWindow
	CodeWrongStage       = "wrong_stage"        // the session isn't at the stage this step belongs to
	CodeOwnerExists      = "owner_exists"       // create-owner when there is one
	CodeSignInRequired   = "sign_in_required"   // no valid session
	CodeSignInIncomplete = "sign_in_incomplete" // a session that hasn't finished signing in
)

// Event kinds (and the subject types they use).
const (
	EventUserCreated        = "user.created"
	EventLinkIssued         = "auth.link_issued"
	EventLinkConfirmed      = "auth.link_confirmed"
	EventSignInSucceeded    = "auth.sign_in_succeeded"
	EventSignInFailed       = "auth.sign_in_failed"
	EventTOTPLocked         = "auth.totp_locked"
	EventRecoveryCodeUsed   = "auth.recovery_code_used"
	EventTOTPSetupCompleted = "auth.totp_setup_completed"
	EventTOTPReset          = "auth.totp_reset"
	EventStepUp             = "auth.step_up"
	EventSessionRevoked     = "session.revoked"
	EventSessionSignedOut   = "session.signed_out"

	subjectUser      = "user"
	subjectSession   = "session"
	subjectMagicLink = "magic_link"
)

// Client is the browser a request comes from.
type Client struct {
	UserAgent string
	IP        netip.Addr // zero if unknown
}

const maxUserAgent = 512

// storedUserAgent returns the user agent cut to a bounded length and to text Postgres accepts.
func (c Client) storedUserAgent() string {
	ua := c.UserAgent[:min(len(c.UserAgent), maxUserAgent)]
	return strings.ReplaceAll(strings.ToValidUTF8(ua, ""), "\x00", "")
}

func (c Client) storedIP() *netip.Addr {
	if !c.IP.IsValid() {
		return nil
	}
	ip := c.IP.Unmap().WithZone("")
	return &ip
}

// Options are what a Service needs.
type Options struct {
	Store     *store.Store
	Clock     clock.Clock
	IDs       ids.Source
	Random    io.Reader // crypto/rand.Reader, except in tests
	Events    *events.Recorder
	Keys      *keyring.Keyring
	PublicURL *url.URL
	Mailer    mail.Mailer
	Logger    *slog.Logger
	// Argon2 sets the cost of recovery code hashes. The zero value uses DefaultArgon2; tests make it cheap.
	Argon2 Argon2Params
	// NewAccount, when set, runs inside the transaction that creates a user (CreateOwner, CreateMember), after
	// the user and their key exist and before the user.created event; an error rolls the user back. The server
	// passes library.Service.CreateAccountProfile, so every new account starts with its own profile. Optional:
	// without it a user is created with no profiles.
	NewAccount func(ctx context.Context, tx store.Tx, userID uuid.UUID) error
}

// Service is console sign-in. It is safe for concurrent use.
type Service struct {
	o        Options
	secrets  *secret.Generator
	mails    sync.WaitGroup
	inFlight atomic.Int64
}

// New returns a Service.
func New(o Options) (*Service, error) {
	switch {
	case o.Store == nil, o.Clock == nil, o.IDs == nil, o.Random == nil, o.Events == nil, o.Keys == nil:
		return nil, errors.New("auth: Store, Clock, IDs, Random, Events and Keys are required")
	case o.PublicURL == nil:
		return nil, errors.New("auth: the public URL is required")
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Argon2 == (Argon2Params{}) {
		o.Argon2 = DefaultArgon2
	}
	return &Service{o: o, secrets: secret.NewGenerator(o.Random)}, nil
}

// Wait waits for emails that are still being sent.
func (s *Service) Wait() { s.mails.Wait() }

// WaitTimeout waits up to d for emails still being sent and returns how many were still in flight when it gave
// up (0 if they all finished in time).
func (s *Service) WaitTimeout(d time.Duration) int64 {
	done := make(chan struct{})
	go func() {
		s.mails.Wait()
		close(done)
	}()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
		return 0
	case <-timer.C:
		return s.inFlight.Load()
	}
}

func (s *Service) now() time.Time { return s.o.Clock.Now() }

func userActor(id uuid.UUID) events.Actor { return events.Actor{Type: events.ActorUser, ID: id} }

func errSignInFailed() error {
	return &apperr.Error{Kind: apperr.KindUnauthorized, Code: CodeSignInFailed,
		Message: "this sign-in link is wrong, expired or already used; request a new one"}
}

func errInvalidCode() error {
	return &apperr.Error{Kind: apperr.KindUnauthorized, Code: CodeInvalidCode,
		Message: "the code is wrong or was already used; try the next one"}
}

func errLocked(until time.Time) error {
	return apperr.Forbidden(CodeTOTPLocked, "too many wrong codes; try again after "+until.UTC().Format("15:04 MST"))
}

func errWrongStage() error {
	return apperr.Conflict(CodeWrongStage, "this sign-in step doesn't apply to your session; start again from the sign-in page")
}

// CodeRetry is the code of a sign-in step that collided with another one of the same user. Trying again works.
const CodeRetry = "retry"

// retryable turns a serialization failure or deadlock (which the lock order should prevent) into a 409 the client may
// retry, instead of an internal error. It logs a warning with the SQLSTATE only: one is a bug in the lock order.
func (s *Service) retryable(ctx context.Context, err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && (pgErr.Code == "40P01" || pgErr.Code == "40001") {
		s.o.Logger.WarnContext(ctx, "sign-in step collided with another one; answered 409 retry", "sqlstate", pgErr.Code)
		return &apperr.Error{Kind: apperr.KindConflict, Code: CodeRetry,
			Message: "another sign-in step was running at the same time; try again", Err: err}
	}
	return err
}

// ErrSignInRequired is returned for a request without a valid session.
func ErrSignInRequired() error {
	return &apperr.Error{Kind: apperr.KindUnauthorized, Code: CodeSignInRequired, Message: "sign in first"}
}
