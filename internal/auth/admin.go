package auth

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// Role is what a user may do on the server.
type Role string

// Roles. The owner is the server admin (later: invites and manages users); members are regular users. Sign-in is
// the same for both.
const (
	RoleOwner  Role = "owner"
	RoleMember Role = "member"
)

// User is an account.
type User struct {
	ID          uuid.UUID
	Username    string
	DisplayName string
	Email       string
	Role        Role
	CreatedAt   time.Time
}

func userFromRow(row db.User) User {
	return User{ID: row.ID, Username: row.Username, DisplayName: row.DisplayName, Email: row.Email,
		Role: Role(row.Role), CreatedAt: row.CreatedAt}
}

var usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,38}$`)

// NormalizeUsername returns the username as stored, or an error if it can't be one.
func NormalizeUsername(username string) (string, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	if !usernamePattern.MatchString(username) {
		return "", apperr.Invalid("username", "must be 1–39 lower-case letters, digits, - or _, starting with a letter or digit")
	}
	return username, nil
}

// GetUser returns the user with id.
func (s *Service) GetUser(ctx context.Context, id uuid.UUID) (User, error) {
	row, err := s.o.Store.Q.GetUser(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, apperr.NotFound("no such user")
	}
	if err != nil {
		return User{}, fmt.Errorf("auth: read user: %w", err)
	}
	return userFromRow(row), nil
}

// Created is a new user and the setup link that only they should open (valid SetupLinkLifetime, single use).
type Created struct {
	User      User
	SetupLink string
}

// CreateOwner creates the first server admin, and refuses if there is an owner already. `admin create-owner` runs it.
func (s *Service) CreateOwner(ctx context.Context, username, email string) (Created, error) {
	return s.createUser(ctx, username, email, RoleOwner)
}

// CreateMember creates a regular user. `admin create-user` runs it, until the console can invite people.
func (s *Service) CreateMember(ctx context.Context, username, email string) (Created, error) {
	return s.createUser(ctx, username, email, RoleMember)
}

// createUser creates a user with their key, and a setup link that leads through TOTP setup.
func (s *Service) createUser(ctx context.Context, username, email string, role Role) (Created, error) {
	username, err := NormalizeUsername(username)
	if err != nil {
		return Created{}, err
	}
	if email, err = NormalizeEmail(email); err != nil {
		return Created{}, apperr.Invalid("email", "must be an email address such as ann@example.com")
	}
	return store.InTxValue(ctx, s.o.Store, func(tx store.Tx) (Created, error) {
		q := tx.Queries()
		// One user creation at a time, so two create-owner runs can't both succeed.
		if err := q.LockUserCreation(ctx); err != nil {
			return Created{}, fmt.Errorf("auth: lock user creation: %w", err)
		}
		if role == RoleOwner {
			exists, err := q.OwnerExists(ctx)
			if err != nil {
				return Created{}, fmt.Errorf("auth: check owner: %w", err)
			}
			if exists {
				return Created{}, apperr.Conflict(CodeOwnerExists, "the server has an owner already; use `admin create-user` to add people")
			}
		}
		row, err := q.InsertUser(ctx, db.InsertUserParams{
			ID: s.o.IDs.New(), Username: username, DisplayName: "", Email: email, Role: string(role), Now: s.now(),
		})
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" {
			return Created{}, apperr.Conflict("user_exists", "a user with this username or email address exists already")
		}
		if err != nil {
			return Created{}, fmt.Errorf("auth: create user: %w", err)
		}
		if _, err := s.o.Keys.Create(ctx, tx, row.ID); err != nil {
			return Created{}, err
		}
		if err := s.record(ctx, tx, row.ID, events.System, EventUserCreated, subjectUser, row.ID,
			map[string]any{"username": username, "role": string(role)}); err != nil {
			return Created{}, err
		}
		// After user.created, so the account's events read in order: the user, then what NewAccount writes.
		if s.o.NewAccount != nil {
			if err := s.o.NewAccount(ctx, tx, row.ID); err != nil {
				return Created{}, err
			}
		}
		link, err := s.issueLink(ctx, tx, row.ID, PurposeSetup, Client{})
		if err != nil {
			return Created{}, err
		}
		return Created{User: userFromRow(row), SetupLink: link.url}, nil
	})
}

// findUser returns the user with username inside tx.
func findUser(ctx context.Context, q *db.Queries, username string) (db.User, error) {
	username, err := NormalizeUsername(username)
	if err != nil {
		return db.User{}, err
	}
	row, err := q.GetUserByUsername(ctx, username)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.User{}, apperr.NotFound("no user named " + username)
	}
	if err != nil {
		return db.User{}, fmt.Errorf("auth: find user: %w", err)
	}
	return row, nil
}

// IssueLoginLink returns a one-time sign-in link for username, valid for LoginLinkLifetime. It still asks for TOTP
// (or leads through TOTP setup if there is none). `admin login-link` runs it on the server: break-glass for a lost
// inbox.
func (s *Service) IssueLoginLink(ctx context.Context, username string) (string, error) {
	return store.InTxValue(ctx, s.o.Store, func(tx store.Tx) (string, error) {
		user, err := findUser(ctx, tx.Queries(), username)
		if err != nil {
			return "", err
		}
		link, err := s.issueLink(ctx, tx, user.ID, PurposeLoginLink, Client{})
		return link.url, err
	})
}

// ResetTOTP clears username's TOTP and recovery codes, ends their sessions, uses up their open links and returns a
// fresh setup link (valid SetupLinkLifetime) for setting up TOTP again. An emailed link alone can't do that.
// `admin reset-totp` runs it on the server.
func (s *Service) ResetTOTP(ctx context.Context, username string) (string, error) {
	return store.InTxValue(ctx, s.o.Store, func(tx store.Tx) (string, error) {
		q := tx.Queries()
		user, err := findUser(ctx, q, username)
		if err != nil {
			return "", err
		}
		if _, err := q.LockUser(ctx, user.ID); err != nil {
			return "", fmt.Errorf("auth: lock user: %w", err)
		}
		hadTOTP, err := q.DeleteUserTOTP(ctx, user.ID)
		if err != nil {
			return "", fmt.Errorf("auth: delete TOTP: %w", err)
		}
		codes, err := q.DeleteRecoveryCodes(ctx, user.ID)
		if err != nil {
			return "", fmt.Errorf("auth: delete recovery codes: %w", err)
		}
		now := s.now()
		revoked, err := q.RevokeUserSessions(ctx, db.RevokeUserSessionsParams{UserID: user.ID, Now: now})
		if err != nil {
			return "", fmt.Errorf("auth: end sessions: %w", err)
		}
		if err := q.CloseOpenMagicLinks(ctx, db.CloseOpenMagicLinksParams{UserID: user.ID, Now: now}); err != nil {
			return "", fmt.Errorf("auth: use up open links: %w", err)
		}
		if err := s.record(ctx, tx, user.ID, events.System, EventTOTPReset, subjectUser, user.ID, map[string]any{
			"had_totp": hadTOTP > 0, "recovery_codes_deleted": codes, "sessions_revoked": len(revoked),
		}); err != nil {
			return "", err
		}
		link, err := s.issueLink(ctx, tx, user.ID, PurposeSetup, Client{})
		return link.url, err
	})
}
