// Package machines is the domain layer of machines and their enrollment (docs/05-cli-and-sync.md#enrollment,
// docs/08-security.md#tokens, ADR-008).
//
// Enrollment is a device flow modelled on RFC 8628. The CLI asks for enrollment with its X25519 public key and
// gets a device code (a secret it polls with) and a short user code (shown to the person). A signed-in user enters
// the user code in the console, which claims the request for them: from then on only they see it. They approve it
// (with TOTP step-up, checked by the API layer) on one of their profiles, or deny it. The CLI's next poll creates
// the machine and returns its token, exactly once.
//
// Secrets: device codes, user codes and machine tokens are stored only as SHA-256 hashes. The plain values leave
// this package only towards their one recipient (the CLI's enroll and poll answers, the person's screen); no error,
// event or log line carries one.
//
// Every machine belongs to one user (ADR-014). Machine actors read only their own row, manifest and blobs; the
// library checks blob reachability (internal/domain/library).
package machines

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"strings"
	"time"
	"unicode"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zeyrie/gokit/clock"
	"github.com/zeyrie/gokit/ids"
	"github.com/zeyrie/gokit/secret"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/store"
)

// Lifetimes and limits.
const (
	// EnrollmentLifetime is how long an enrollment request may wait for approval (docs/05).
	EnrollmentLifetime = 10 * time.Minute
	// PickupGrace is the least time the CLI has to pick up its token after approval, even if the request would
	// expire sooner.
	PickupGrace = time.Minute
	// PollInterval is the interval the CLI is told to poll at; every slow_down adds SlowDownStep (RFC 8628).
	PollInterval    = 5 * time.Second
	SlowDownStep    = 5 * time.Second
	maxPollInterval = 60 * time.Second
	// pollTolerance forgives polls that arrive this much early (network jitter) before answering slow_down.
	pollTolerance = time.Second

	// InactiveAfter is how long a machine may go unused before the daily job revokes it (owner decision).
	InactiveAfter = 90 * 24 * time.Hour
	// touchEvery limits how often use of a machine token is written.
	touchEvery = 5 * time.Minute
	// keepFinishedEnrollments is how long decided, expired and completed requests stay (their events stay forever).
	keepFinishedEnrollments = 30 * 24 * time.Hour
)

// TokenPrefix starts every machine token, so secret scanners recognise it (docs/08-security.md#tokens).
const TokenPrefix = "qv_dev_"

// Error codes clients branch on.
const (
	CodeMachineRevoked       = "machine_revoked"       // the machine token is revoked or unknown
	CodeAuthorizationPending = "authorization_pending" // poll: not approved yet
	CodeSlowDown             = "slow_down"             // poll: polling too fast
	CodeExpiredToken         = "expired_token"         // poll: the request expired
	CodeAccessDenied         = "access_denied"         // poll: the request was denied
	CodeInvalidGrant         = "invalid_grant"         // poll: unknown or already used device code
	CodeEnrollmentExpired    = "enrollment_expired"    // console: the request expired before a decision
	CodeProfileInUse         = "profile_in_use"        // a profile active machines are on can't be deleted
)

// Event kinds written by this package. Their data never holds a code or a token.
const (
	EventEnrollmentRequested = "enrollment.requested"
	EventEnrollmentClaimed   = "enrollment.claimed"
	EventEnrollmentApproved  = "enrollment.approved"
	EventEnrollmentDenied    = "enrollment.denied"
	EventEnrollmentExpired   = "enrollment.expired"
	EventMachineEnrolled     = "machine.enrolled"
	EventMachineRenamed      = "machine.renamed"
	EventMachineProfile      = "machine.profile_changed"
	EventMachineRevoked      = "machine.revoked"
	EventMachineReported     = "machine.reported"

	subjectEnrollment = "enrollment"
	subjectMachine    = "machine"
)

// Revoke reasons.
const (
	ReasonUser       = "user"       // revoked in the console
	ReasonInactive   = "inactive"   // unused for InactiveAfter
	ReasonUnenrolled = "unenrolled" // the machine revoked itself (quiver unenroll)
)

// Client is where an anonymous request (enrolling) comes from.
type Client struct {
	IP        netip.Addr // zero if unknown
	UserAgent string
}

const maxUserAgent = 512

func (c Client) storedIP() *netip.Addr {
	if !c.IP.IsValid() {
		return nil
	}
	ip := c.IP.Unmap().WithZone("")
	return &ip
}

func (c Client) storedUserAgent() string {
	return cleanText(c.UserAgent, maxUserAgent)
}

// cleanText cuts s to n bytes of valid UTF-8 without control or format characters (except line breaks and
// tabs), for text that is stored but not validated.
func cleanText(s string, n int) string {
	s = strings.ToValidUTF8(s[:min(len(s), n)], "")
	// Control characters (ANSI escapes start with ESC) and format characters (bidi overrides such as U+202E,
	// zero-width ones) could make the text display as something else in a terminal or the console. Line breaks
	// and tabs stay.
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// Options are what a Service needs.
type Options struct {
	Store  *store.Store
	Events *events.Recorder
	IDs    ids.Source
	Clock  clock.Clock
	Random io.Reader // crypto/rand.Reader, except in tests
	// OnRevoke runs inside the revoking transaction for every revoked machine. QVR-16 uses it to delete the
	// machine's vault seal and to collect what the machine downloaded; nil does nothing.
	OnRevoke func(ctx context.Context, tx store.Tx, m Machine) error
}

// Service is the machines domain service. It is safe for concurrent use.
type Service struct {
	o       Options
	secrets *secret.Generator
}

// New returns a Service.
func New(o Options) (*Service, error) {
	if o.Store == nil || o.Events == nil || o.IDs == nil || o.Clock == nil || o.Random == nil {
		return nil, errors.New("machines: Store, Events, IDs, Clock and Random are required")
	}
	return &Service{o: o, secrets: secret.NewGenerator(o.Random)}, nil
}

func (s *Service) now() time.Time { return s.o.Clock.Now() }

func (s *Service) inTx(ctx context.Context, fn func(tx store.Tx) error) error {
	return retryable(s.o.Store.InTx(ctx, fn))
}

func retryable(err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && (pgErr.Code == "40P01" || pgErr.Code == "40001") {
		return &apperr.Error{Kind: apperr.KindConflict, Code: "conflict_retry",
			Message: "another change got in the way; try again", Err: err}
	}
	return err
}

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func requireUser(a actor.Actor) error {
	if a.Kind != actor.User || a.ID == (uuid.UUID{}) || a.OwnerID != a.ID {
		if a.IsZero() {
			return apperr.Unauthorized("sign in first")
		}
		return apperr.Forbidden("", "only a signed-in user can manage machines")
	}
	return nil
}

func requireMachine(a actor.Actor) error {
	if a.Kind != actor.Machine || a.ID == (uuid.UUID{}) || a.OwnerID == (uuid.UUID{}) {
		if a.IsZero() {
			return apperr.Unauthorized("this endpoint needs a machine token")
		}
		return apperr.Forbidden("", "only an enrolled machine can call this endpoint")
	}
	return nil
}

func eventActor(a actor.Actor) events.Actor {
	switch a.Kind {
	case actor.User:
		return events.Actor{Type: events.ActorUser, ID: a.ID}
	case actor.Machine:
		return events.Actor{Type: events.ActorMachine, ID: a.ID}
	case actor.Token:
		return events.Actor{Type: events.ActorToken, ID: a.ID}
	default:
		return events.System
	}
}

func (s *Service) emit(ctx context.Context, tx store.Tx, owner uuid.UUID, who events.Actor, kind, subjectType string,
	subjectID uuid.UUID, data map[string]any) error {
	if _, err := s.o.Events.Append(ctx, tx, events.Event{
		OwnerID: owner, Actor: who, Kind: kind, SubjectType: subjectType, SubjectID: subjectID, Data: data,
	}); err != nil {
		return apperr.Internal(err)
	}
	return nil
}
