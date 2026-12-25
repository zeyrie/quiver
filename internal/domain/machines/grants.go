package machines

// Machine grants (docs/04-api.md#machine-grants). A machine token is read-only towards the library
// (docs/08-security.md#tokens). When `quiver import` has something to upload, the machine asks for a grant: a
// short-lived personal access token (qv_pat_…) with the import-only library:import scope that may also move this one machine
// to the one profile named in the request. The owner approves it in the console with TOTP step-up, typing or
// checking the user code the terminal shows, so a stolen machine token alone can never write to the library.
//
// The user code and the token are stored only as SHA-256 hashes and leave this package only towards their one
// recipient (the CLI's answers, the person's screen); no error, event or log line carries one.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"
	"uuid"

	"github.com/zeyrie/gokit/secret"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// Grant lifetimes.
const (
	// GrantRequestLifetime is how long a grant request waits for approval and pickup.
	GrantRequestLifetime = 10 * time.Minute
	// GrantTokenLifetime is how long an issued grant token works. The CLI revokes it as soon as it's done.
	GrantTokenLifetime = time.Hour
	// keepFinishedGrants is how long finished grant rows stay (their events stay forever).
	keepFinishedGrants = 30 * 24 * time.Hour
)

// GrantTokenPrefix starts every grant token: it's a personal access token (docs/08-security.md#tokens).
const GrantTokenPrefix = "qv_pat_"

var grantTokenPattern = regexp.MustCompile(`^` + GrantTokenPrefix + `[A-Z2-7]{52}$`)

// LooksLikeGrantToken reports whether s has the shape of a grant token. It says nothing about validity.
func LooksLikeGrantToken(s string) bool { return grantTokenPattern.MatchString(s) }

// GrantPurposeImport is the only purpose so far: `quiver import`.
const GrantPurposeImport = "import"

// GrantScope is a grant token's one scope, library:import (internal/domain/library ScopeLibraryImport): every
// library read; adding blobs, skills, skill versions and instruction fragments; creating the grant's profile and
// replacing its items. Moving the machine is checked against the grant itself (grantForMove).
const GrantScope = "library:import"

// GrantScopes are the scopes of a grant token.
var GrantScopes = []string{GrantScope}

// CodeTokenExpired is the 401 code of a grant token that expired or was revoked. It is deliberately not
// machine_revoked: the CLI wipes its credentials on that one.
const CodeTokenExpired = "token_expired"

// Event kinds of grants. Their data never holds a code or a token.
const (
	EventGrantRequested = "grant.requested"
	EventGrantApproved  = "grant.approved"
	EventGrantDenied    = "grant.denied"
	EventGrantIssued    = "grant.issued"
	EventGrantRevoked   = "grant.revoked"

	subjectGrant = "machine_grant"
)

// Grant is a machine grant as its owner and its machine see it.
type Grant struct {
	ID        uuid.UUID
	MachineID uuid.UUID
	Machine   GrantMachine
	Purpose   string
	Profile   string
	Status    string // pending | approved | denied | issued | revoked | expired (derived from expires_at)
	CreatedAt time.Time
	ExpiresAt time.Time
	DecidedAt *time.Time
	IssuedAt  *time.Time
}

// GrantMachine names the machine that asked, for the console.
type GrantMachine struct {
	Label    string
	Hostname string
	Platform string
}

// GrantStarted is a new grant request with its user code, shown once.
type GrantStarted struct {
	Grant    Grant
	UserCode string // XXXX-XXXX
}

// IssuedGrant is a grant token, returned once.
type IssuedGrant struct {
	Token     string
	ExpiresIn time.Duration
	Scopes    []string
}

// GrantInput is what a machine asks for.
type GrantInput struct {
	Purpose string
	Profile string // the profile slug the machine may move itself to
}

func grantStatus(g db.MachineGrant, now time.Time) string {
	switch g.Status {
	case "pending", "approved", "issued":
		if !now.Before(g.ExpiresAt) {
			return "expired"
		}
	}
	return g.Status
}

func grantFrom(g db.MachineGrant, m GrantMachine, now time.Time) Grant {
	return Grant{ID: g.ID, MachineID: g.MachineID, Machine: m, Purpose: g.Purpose, Profile: g.Profile,
		Status: grantStatus(g, now), CreatedAt: g.CreatedAt, ExpiresAt: g.ExpiresAt, DecidedAt: g.DecidedAt,
		IssuedAt: g.IssuedAt}
}

func grantData(g db.MachineGrant) map[string]any {
	return map[string]any{"purpose": g.Purpose, "profile": g.Profile, "machine_id": g.MachineID.String()}
}

func (s *Service) grantMachine(ctx context.Context, q *db.Queries, g db.MachineGrant) (GrantMachine, error) {
	m, err := q.GetGrantMachine(ctx, db.GetGrantMachineParams{OwnerID: g.OwnerID, ID: g.MachineID})
	if err != nil {
		return GrantMachine{}, apperr.Internal(err)
	}
	return GrantMachine{Label: m.Label, Hostname: m.Hostname, Platform: m.Platform}, nil
}

// RequestGrant is a machine asking for a grant. Its earlier grants that are still waiting or usable end: one
// machine has at most one open grant.
func (s *Service) RequestGrant(ctx context.Context, a actor.Actor, in GrantInput) (GrantStarted, error) {
	if err := requireMachine(a); err != nil {
		return GrantStarted{}, err
	}
	if in.Purpose != GrantPurposeImport {
		return GrantStarted{}, apperr.Invalid("purpose", "purpose must be import")
	}
	if err := validateProfileSlug("profile", in.Profile, true); err != nil {
		return GrantStarted{}, err
	}
	var out GrantStarted
	err := s.inTx(ctx, func(tx store.Tx) error {
		q := tx.Queries()
		now := s.now()
		m, err := q.LockMachine(ctx, db.LockMachineParams{OwnerID: a.OwnerID, ID: a.ID})
		if err != nil {
			return apperr.Internal(err)
		}
		if m.Status != "active" {
			return errRevoked()
		}
		// Import makes a new profile. An existing one is allowed only when an earlier grant of this machine
		// created it (a re-import); any other may have other machines on it.
		if p, err := q.KeyShareProfileBySlug(ctx, db.KeyShareProfileBySlugParams{OwnerID: a.OwnerID, Slug: in.Profile}); err == nil {
			if p.CreatedByMachine == nil || *p.CreatedByMachine != a.ID {
				return apperr.Conflict(CodeProfileExists, fmt.Sprintf("profile %q already exists and wasn't created by quiver import on this machine; choose another name for the new profile", in.Profile))
			}
		} else if !noRows(err) {
			return apperr.Internal(err)
		}
		old, err := q.RevokeOpenMachineGrants(ctx, db.RevokeOpenMachineGrantsParams{OwnerID: a.OwnerID, MachineID: a.ID, Now: now})
		if err != nil {
			return apperr.Internal(err)
		}
		for _, g := range old {
			if err := s.emit(ctx, tx, a.OwnerID, eventActor(a), EventGrantRevoked, subjectGrant, g.ID, grantData(g)); err != nil {
				return err
			}
		}
		for range maxCodeAttempts {
			userCode, err := newUserCode(s.o.Random)
			if err != nil {
				return err
			}
			row, err := q.InsertMachineGrant(ctx, db.InsertMachineGrantParams{
				ID: s.o.IDs.New(), OwnerID: a.OwnerID, MachineID: a.ID, Purpose: in.Purpose, Profile: in.Profile,
				UserCodeHash: hashUserCode(userCode), ExpiresAt: now.Add(GrantRequestLifetime), Now: now,
			})
			if noRows(err) {
				continue // the user code is taken by another pending grant of this owner
			}
			if err != nil {
				return apperr.Internal(fmt.Errorf("machines: insert grant: %w", err))
			}
			out = GrantStarted{
				Grant:    grantFrom(row, GrantMachine{Label: m.Label, Hostname: m.Hostname, Platform: m.Platform}, now),
				UserCode: FormatUserCode(userCode),
			}
			return s.emit(ctx, tx, a.OwnerID, eventActor(a), EventGrantRequested, subjectGrant, row.ID, grantData(row))
		}
		return apperr.Internal(errors.New("machines: no free user code after several attempts"))
	})
	if err != nil {
		return GrantStarted{}, err
	}
	return out, nil
}

// CodeProfileExists refuses a grant for a profile that exists and wasn't created by this machine's grants.
const CodeProfileExists = "profile_exists"

// Grant outcomes the machine's pickup sees (the API gives them the enrollment poll's statuses).
var (
	ErrGrantPending = &apperr.Error{Kind: apperr.KindConflict, Code: CodeAuthorizationPending, Message: "the grant hasn't been approved yet; keep polling"}
	ErrGrantExpired = &apperr.Error{Kind: apperr.KindConflict, Code: CodeExpiredToken, Message: "the grant request expired; run the command again"}
	ErrGrantDenied  = &apperr.Error{Kind: apperr.KindForbidden, Code: CodeAccessDenied, Message: "the grant was denied in the console"}
	ErrGrantUsed    = &apperr.Error{Kind: apperr.KindInvalid, Code: CodeInvalidGrant, Message: "this grant's token was already picked up, or the grant was revoked"}
)

// PickUpGrant is the machine asking for its grant's token. The first call after approval issues the token, once.
func (s *Service) PickUpGrant(ctx context.Context, a actor.Actor, id uuid.UUID) (IssuedGrant, error) {
	if err := requireMachine(a); err != nil {
		return IssuedGrant{}, err
	}
	token, err := s.secrets.New()
	if err != nil {
		return IssuedGrant{}, fmt.Errorf("machines: make grant token: %w", err)
	}
	token = GrantTokenPrefix + token
	var out IssuedGrant
	var outcome error
	err = s.inTx(ctx, func(tx store.Tx) error {
		q := tx.Queries()
		now := s.now()
		g, err := q.LockMachineGrant(ctx, db.LockMachineGrantParams{OwnerID: a.OwnerID, ID: id})
		if noRows(err) || (err == nil && g.MachineID != a.ID) {
			return apperr.NotFound("no such grant")
		}
		if err != nil {
			return apperr.Internal(err)
		}
		switch grantStatus(g, now) {
		case "pending":
			outcome = ErrGrantPending
			return nil
		case "expired":
			outcome = ErrGrantExpired
			return nil
		case "denied":
			outcome = ErrGrantDenied
			return nil
		case "approved":
		default:
			outcome = ErrGrantUsed
			return nil
		}
		row, err := q.IssueMachineGrant(ctx, db.IssueMachineGrantParams{
			ID: g.ID, TokenHash: secret.Hash(token), ExpiresAt: now.Add(GrantTokenLifetime), Now: now,
		})
		if err != nil {
			return apperr.Internal(err)
		}
		out = IssuedGrant{Token: token, ExpiresIn: GrantTokenLifetime, Scopes: append([]string(nil), GrantScopes...)}
		return s.emit(ctx, tx, a.OwnerID, eventActor(a), EventGrantIssued, subjectGrant, row.ID, grantData(row))
	})
	if err != nil {
		return IssuedGrant{}, err
	}
	if outcome != nil {
		return IssuedGrant{}, outcome
	}
	return out, nil
}

// RevokeGrant ends a grant: a machine ends its own (when import is done), a user any of theirs. Revoking an
// ended grant changes nothing.
func (s *Service) RevokeGrant(ctx context.Context, a actor.Actor, id uuid.UUID) error {
	owner := a.OwnerID
	switch a.Kind {
	case actor.Machine:
		if err := requireMachine(a); err != nil {
			return err
		}
	default:
		if err := requireUser(a); err != nil {
			return err
		}
	}
	return s.inTx(ctx, func(tx store.Tx) error {
		q := tx.Queries()
		g, err := q.LockMachineGrant(ctx, db.LockMachineGrantParams{OwnerID: owner, ID: id})
		if noRows(err) || (err == nil && a.Kind == actor.Machine && g.MachineID != a.ID) {
			return apperr.NotFound("no such grant")
		}
		if err != nil {
			return apperr.Internal(err)
		}
		row, err := q.RevokeMachineGrant(ctx, db.RevokeMachineGrantParams{ID: g.ID, Now: s.now()})
		if noRows(err) {
			return nil // already ended
		}
		if err != nil {
			return apperr.Internal(err)
		}
		return s.emit(ctx, tx, owner, eventActor(a), EventGrantRevoked, subjectGrant, row.ID, grantData(row))
	})
}

// errNoGrant is the one answer for a user code that is wrong, expired, decided or another user's.
func errNoGrant() error {
	return apperr.NotFound("no grant request waits with this code; check the code in your terminal, or run the command again")
}

// lockPendingGrant finds the caller's pending grant with this user code.
func (s *Service) lockPendingGrant(ctx context.Context, q *db.Queries, a actor.Actor, userCode string, now time.Time) (db.MachineGrant, error) {
	code, ok := normalizeUserCode(userCode)
	if !ok {
		return db.MachineGrant{}, errNoGrant()
	}
	g, err := q.LockPendingGrantByUserCode(ctx, db.LockPendingGrantByUserCodeParams{
		OwnerID: a.ID, UserCodeHash: hashUserCode(code), Now: now,
	})
	if noRows(err) {
		return db.MachineGrant{}, errNoGrant()
	}
	if err != nil {
		return db.MachineGrant{}, apperr.Internal(err)
	}
	return g, nil
}

// FindGrant returns the caller's pending grant with this user code, for the console to show before approving.
func (s *Service) FindGrant(ctx context.Context, a actor.Actor, userCode string) (Grant, error) {
	if err := requireUser(a); err != nil {
		return Grant{}, err
	}
	var out Grant
	err := s.inTx(ctx, func(tx store.Tx) error {
		q := tx.Queries()
		now := s.now()
		g, err := s.lockPendingGrant(ctx, q, a, userCode, now)
		if err != nil {
			return err
		}
		m, err := s.grantMachine(ctx, q, g)
		if err != nil {
			return err
		}
		out = grantFrom(g, m, now)
		return nil
	})
	return out, err
}

// DecideGrant approves or denies the caller's pending grant with this user code. Approving needs TOTP step-up,
// which the API layer checks.
func (s *Service) DecideGrant(ctx context.Context, a actor.Actor, userCode string, approve bool) (Grant, error) {
	if err := requireUser(a); err != nil {
		return Grant{}, err
	}
	var out Grant
	err := s.inTx(ctx, func(tx store.Tx) error {
		q := tx.Queries()
		now := s.now()
		g, err := s.lockPendingGrant(ctx, q, a, userCode, now)
		if err != nil {
			return err
		}
		kind := EventGrantDenied
		var row db.MachineGrant
		if approve {
			kind = EventGrantApproved
			row, err = q.ApproveMachineGrant(ctx, db.ApproveMachineGrantParams{ID: g.ID, Now: now})
		} else {
			row, err = q.DenyMachineGrant(ctx, db.DenyMachineGrantParams{ID: g.ID, Now: now})
		}
		if err != nil {
			return apperr.Internal(err)
		}
		m, err := s.grantMachine(ctx, q, row)
		if err != nil {
			return err
		}
		out = grantFrom(row, m, now)
		return s.emit(ctx, tx, a.ID, eventActor(a), kind, subjectGrant, row.ID, grantData(row))
	})
	return out, err
}

// AuthenticateGrantToken returns the token actor of an issued, unexpired grant whose machine is active. Every
// other token, of the right shape or not, is the same 401: tokens can't be probed.
func (s *Service) AuthenticateGrantToken(ctx context.Context, token string) (actor.Actor, error) {
	expired := &apperr.Error{Kind: apperr.KindUnauthorized, Code: CodeTokenExpired,
		Message: "this access token is expired, revoked or unknown"}
	if !LooksLikeGrantToken(token) {
		return actor.Actor{}, expired
	}
	row, err := s.o.Store.Q.GetGrantByTokenHash(ctx, secret.Hash(token))
	if noRows(err) {
		return actor.Actor{}, expired
	}
	if err != nil {
		return actor.Actor{}, apperr.Internal(fmt.Errorf("machines: authenticate grant: %w", err))
	}
	g := row.MachineGrant
	if g.Status != "issued" || !s.now().Before(g.ExpiresAt) || row.MachineStatus != "active" {
		return actor.Actor{}, expired
	}
	return actor.Actor{Kind: actor.Token, ID: g.ID, OwnerID: g.OwnerID, Scopes: append([]string(nil), GrantScopes...), GrantProfile: g.Profile,
		GrantMachine: g.MachineID}, nil
}

// grantForMove checks that a token actor may move machine id to profile: its grant is issued and unexpired, was
// asked for by that machine and names that profile. (Update checks that the machine is active.)
func (s *Service) grantForMove(ctx context.Context, q *db.Queries, a actor.Actor, id uuid.UUID, profile *string) error {
	g, err := q.GetMachineGrant(ctx, db.GetMachineGrantParams{OwnerID: a.OwnerID, ID: a.ID})
	if noRows(err) {
		return apperr.Unauthorized("this access token is expired or revoked")
	}
	if err != nil {
		return apperr.Internal(err)
	}
	if g.Status != "issued" || !s.now().Before(g.ExpiresAt) {
		return apperr.Unauthorized("this access token is expired or revoked")
	}
	if g.MachineID != id {
		return apperr.Forbidden("", "this access token may only move the machine that asked for it")
	}
	if profile == nil || *profile != g.Profile {
		return apperr.Forbidden("", fmt.Sprintf("this access token may only move its machine to the profile %q", g.Profile))
	}
	return nil
}
