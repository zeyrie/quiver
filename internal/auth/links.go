package auth

import (
	"context"
	"errors"
	"fmt"
	netmail "net/mail"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/zeyrie/gokit/mail"
	"github.com/zeyrie/gokit/secret"

	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// Console pages that links open. The token goes in the fragment, so browsers never send it to the server (nor to
// anyone in a Referer); the page posts it to the API when the person presses the button.
const (
	confirmPage = "/auth/confirm"
	setupPage   = "/auth/setup"
)

func lifetimeOfLink(p Purpose) time.Duration {
	switch p {
	case PurposeSetup:
		return SetupLinkLifetime
	case PurposeLoginLink:
		return LoginLinkLifetime
	default:
		return SignInLinkLifetime
	}
}

// NormalizeEmail returns the address as stored: trimmed and lower case. It fails for anything that isn't a bare
// address.
func NormalizeEmail(email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	parsed, err := netmail.ParseAddress(email)
	if err != nil || parsed.Address != email || len(email) > 254 {
		return "", apperr.Invalid("body.email", "must be an email address such as ann@example.com")
	}
	return email, nil
}

// issued is a new link with its token, which only its recipient sees.
type issued struct {
	id  uuid.UUID
	url string
}

// issueLink stores a new single-use link for user inside tx and returns its URL.
func (s *Service) issueLink(ctx context.Context, tx store.Tx, userID uuid.UUID, purpose Purpose, client Client) (issued, error) {
	token, err := s.secrets.New()
	if err != nil {
		return issued{}, fmt.Errorf("auth: make link token: %w", err)
	}
	now := s.now()
	row, err := tx.Queries().InsertMagicLink(ctx, db.InsertMagicLinkParams{
		ID: s.o.IDs.New(), UserID: userID, Purpose: string(purpose), TokenHash: secret.Hash(token),
		ExpiresAt: now.Add(lifetimeOfLink(purpose)), RequestedIp: client.storedIP(), UserAgent: client.storedUserAgent(), Now: now,
	})
	if err != nil {
		return issued{}, fmt.Errorf("auth: store link: %w", err)
	}
	err = s.record(ctx, tx, userID, events.System, EventLinkIssued, subjectMagicLink, row.ID,
		map[string]any{"purpose": string(purpose), "expires_at": row.ExpiresAt.Format(time.RFC3339)})
	if err != nil {
		return issued{}, err
	}
	page := confirmPage
	if purpose == PurposeSetup {
		page = setupPage
	}
	return issued{id: row.ID, url: s.o.PublicURL.String() + page + "#token=" + token}, nil
}

// RequestMagicLink emails a sign-in link to email if it belongs to a user. The result is the same whether it does or
// not: the only errors are a malformed address and internal ones. The email is sent in the background, so the time
// taken doesn't tell either.
func (s *Service) RequestMagicLink(ctx context.Context, email string, client Client) error {
	address, err := NormalizeEmail(email)
	if err != nil {
		return err
	}
	var msg *mail.Message
	var what string
	err = s.o.Store.InTx(ctx, func(tx store.Tx) error {
		user, err := tx.Queries().GetUserByEmail(ctx, address)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("auth: find user: %w", err)
		}
		hasTOTP, err := tx.Queries().UserHasTOTP(ctx, user.ID)
		if err != nil {
			return fmt.Errorf("auth: read TOTP: %w", err)
		}
		if !hasTOTP {
			// An emailed link can't set up TOTP (ConfirmLink), so a link would be useless: say what to do instead.
			m := notSetUpEmail(user.Email)
			msg, what = &m, "not set up notice"
			return nil
		}
		link, err := s.issueLink(ctx, tx, user.ID, PurposeSignIn, client)
		if err != nil {
			return err
		}
		m := signInEmail(user.Email, link)
		msg, what = &m, "sign-in link"
		return nil
	})
	if err != nil || msg == nil {
		return err
	}
	s.send(what, *msg)
	return nil
}

func signInEmail(to string, link issued) mail.Message {
	minutes := int(SignInLinkLifetime / time.Minute)
	text := fmt.Sprintf("Sign in to Quiver\n\n"+
		"Open this link to sign in. It works once, for %d minutes:\n\n%s\n\n"+
		"You'll also need a code from your authenticator app.\n\n"+
		"If you didn't ask to sign in, you can ignore this email: nobody can sign in with the link alone.\n", minutes, link.url)
	return mail.Message{To: to, Subject: "Sign in to Quiver", Text: text, IdempotencyKey: link.id.String()}
}

func notSetUpEmail(to string) mail.Message {
	text := fmt.Sprintf("Your Quiver account isn't set up yet\n\n"+
		"Someone asked to sign in to Quiver as %s, but this account has no authenticator (TOTP) yet, so it can't sign "+
		"in with an emailed link.\n\n"+
		"Ask your Quiver admin for a setup link (admin reset-totp or admin login-link). If you didn't ask to sign in, "+
		"you can ignore this email.\n", to)
	return mail.Message{To: to, Subject: "Your Quiver account isn't set up yet", Text: text}
}

func lockedEmail(to string, until time.Time) mail.Message {
	text := fmt.Sprintf("Sign-in to your Quiver account is locked\n\n"+
		"Someone who could get to the code step for %s (with your email inbox or a signed-in session) entered too many "+
		"wrong codes. Signing in and confirming actions with a code are locked until %s.\n\n"+
		"If this was you, wait until then and try again. If it wasn't, someone has access to your email or one of your "+
		"sessions: secure your email account and ask your Quiver admin to reset your sign-in (admin reset-totp).\n",
		to, until.UTC().Format("2006-01-02 15:04 MST"))
	return mail.Message{To: to, Subject: "Sign-in to your Quiver account is locked", Text: text}
}

func recoveryCodeUsedEmail(to string, remaining int) mail.Message {
	text := fmt.Sprintf("A recovery code was used to sign in to your Quiver account\n\n"+
		"Someone signed in to Quiver as %s with an emailed link and one of your recovery codes, instead of a code from "+
		"your authenticator app. They now have to set up a new authenticator. You have %d unused recovery codes left.\n\n"+
		"If this was you, there is nothing to do. If it wasn't, someone has access to your email and your recovery codes: "+
		"secure your email account and ask your Quiver admin to reset your sign-in (admin reset-totp).\n", to, remaining)
	return mail.Message{To: to, Subject: "A recovery code was used for your Quiver account", Text: text}
}

func totpReplacedEmail(to string) mail.Message {
	text := fmt.Sprintf("Your Quiver authenticator was replaced\n\n"+
		"A new authenticator (TOTP) was set up for %s, and new recovery codes were made. The old authenticator and the "+
		"old recovery codes no longer work.\n\n"+
		"If this was you, there is nothing to do. If it wasn't, someone has access to your account: secure your email "+
		"account and ask your Quiver admin to reset your sign-in (admin reset-totp).\n", to)
	return mail.Message{To: to, Subject: "Your Quiver authenticator was replaced", Text: text}
}

// send delivers msg in the background, so it never blocks or fails the request. A failure (or a panic in the
// driver) is logged with what the email was, never with the message, which may hold a link.
func (s *Service) send(what string, msg mail.Message) {
	if s.o.Mailer == nil {
		s.o.Logger.Error("no mailer configured; email dropped", "email", what)
		return
	}
	s.inFlight.Add(1)
	s.mails.Go(func() {
		defer s.inFlight.Add(-1)
		defer func() {
			if r := recover(); r != nil {
				s.o.Logger.Error("panic while sending email", "email", what)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := s.o.Mailer.Send(ctx, msg); err != nil {
			s.o.Logger.Error("failed to send email", "email", what, "error", err, "permanent", mail.IsPermanent(err))
		}
	})
}

// ConfirmLink uses up a sign-in, setup or login link and starts a session for its user at StageTOTP. A user without
// TOTP starts at StageTOTPSetup, but only from a setup or admin login link: an emailed link alone must never enrol a
// second factor. Every link that is wrong, expired, used, or an emailed link of a user without TOTP, fails with the
// same CodeSignInFailed.
func (s *Service) ConfirmLink(ctx context.Context, token string, client Client) (Started, error) {
	if token == "" {
		return Started{}, errSignInFailed()
	}
	started, err := store.InTxValue(ctx, s.o.Store, func(tx store.Tx) (Started, error) {
		q := tx.Queries()
		found, err := q.GetMagicLinkByTokenHash(ctx, secret.Hash(token))
		if errors.Is(err, pgx.ErrNoRows) {
			return Started{}, errSignInFailed()
		}
		if err != nil {
			return Started{}, fmt.Errorf("auth: find link: %w", err)
		}
		// The user first, then the link: the order of every sign-in step, so none can deadlock with another.
		// Either may have been deleted in between (the user, or an expired link by cleanup): a bad link like any other.
		if _, err := q.LockUser(ctx, found.UserID); errors.Is(err, pgx.ErrNoRows) {
			return Started{}, errSignInFailed()
		} else if err != nil {
			return Started{}, fmt.Errorf("auth: lock user: %w", err)
		}
		link, err := q.LockMagicLink(ctx, found.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return Started{}, errSignInFailed()
		}
		if err != nil {
			return Started{}, fmt.Errorf("auth: lock link: %w", err)
		}
		now := s.now() // after waiting for the locks
		if link.UsedAt != nil || !now.Before(link.ExpiresAt) {
			return Started{}, errSignInFailed()
		}
		hasTOTP, err := q.UserHasTOTP(ctx, link.UserID)
		if err != nil {
			return Started{}, fmt.Errorf("auth: read TOTP: %w", err)
		}
		stage := StageTOTP
		if !hasTOTP {
			if Purpose(link.Purpose) == PurposeSignIn {
				return Started{}, errSignInFailed()
			}
			stage = StageTOTPSetup
		}
		// Using one link uses up all of the user's open links.
		if err := q.CloseOpenMagicLinks(ctx, db.CloseOpenMagicLinksParams{UserID: link.UserID, Now: now}); err != nil {
			return Started{}, fmt.Errorf("auth: use link: %w", err)
		}
		started, err := s.startSession(ctx, tx, link.UserID, stage, client)
		if err != nil {
			return Started{}, err
		}
		err = s.record(ctx, tx, link.UserID, userActor(link.UserID), EventLinkConfirmed, subjectSession, started.Session.ID,
			map[string]any{"purpose": link.Purpose, "link_id": link.ID.String()})
		return started, err
	})
	return started, s.retryable(ctx, err)
}
