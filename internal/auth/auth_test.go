package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/pquerna/otp"
	"github.com/zeyrie/gokit/mail"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/auth/authtest"
	"github.com/zeyrie/quiver/internal/authkeys"
)

var ctx = context.Background()

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if !apperr.IsCode(err, code) {
		t.Fatalf("err = %v, want code %s", err, code)
	}
}

// eventKinds returns the kinds of the user's events, oldest first.
func eventKinds(t *testing.T, f *authtest.Fixture, userID uuid.UUID) []string {
	t.Helper()
	rows, err := f.Store.Pool.Query(ctx, "SELECT kind, data::text FROM events WHERE owner_id = $1 ORDER BY id", userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var kind, data string
		if err := rows.Scan(&kind, &data); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, kind)
	}
	return kinds
}

func count(t *testing.T, f *authtest.Fixture, query string, args ...any) int {
	t.Helper()
	var n int
	if err := f.Store.Pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The whole flow: create-owner → setup link → TOTP setup → magic link → TOTP → signed in.
func TestOwnerSetupThenSignIn(t *testing.T) {
	f := authtest.New(t)
	created, err := f.Auth.CreateOwner(ctx, "Ann", "Ann@Example.com")
	if err != nil {
		t.Fatal(err)
	}
	if created.User.Username != "ann" || created.User.Email != "ann@example.com" || created.User.Role != auth.RoleOwner {
		t.Errorf("user = %+v", created.User)
	}
	if !strings.HasPrefix(created.SetupLink, "https://quiver.example.com/auth/setup#token=") {
		t.Errorf("setup link = %q", created.SetupLink)
	}
	if n := count(t, f, "SELECT count(*) FROM user_keys WHERE user_id = $1", created.User.ID); n != 1 {
		t.Errorf("user keys = %d, want 1 created with the user", n)
	}

	pending, err := f.Auth.ConfirmLink(ctx, authtest.Token(t, created.SetupLink), auth.Client{UserAgent: "test", IP: netip.MustParseAddr("192.0.2.1")})
	if err != nil {
		t.Fatal(err)
	}
	if pending.Session.Stage != auth.StageTOTPSetup {
		t.Fatalf("stage = %s", pending.Session.Stage)
	}
	// A pending session isn't signed in.
	if _, err := f.Auth.VerifyTOTP(ctx, pending.Token, "000000"); !apperr.IsCode(err, auth.CodeWrongStage) {
		t.Errorf("VerifyTOTP at setup stage: %v", err)
	}

	enrollment, err := f.Auth.BeginTOTPSetup(ctx, pending.Token)
	if err != nil {
		t.Fatal(err)
	}
	key, err := otp.NewKeyFromURL(enrollment.URI)
	if err != nil {
		t.Fatal(err)
	}
	if key.Issuer() != "Quiver" || key.AccountName() != "ann@example.com" || key.Period() != 30 || key.Digits() != otp.DigitsSix ||
		key.Algorithm() != otp.AlgorithmSHA1 || key.Secret() != enrollment.Secret {
		t.Errorf("otpauth URI = %s", enrollment.URI)
	}
	if !strings.HasPrefix(enrollment.QRCode, "data:image/png;base64,") || len(enrollment.QRCode) < 200 {
		t.Errorf("QR code = %.60s…", enrollment.QRCode)
	}
	// The secret is stored only encrypted.
	if n := count(t, f, "SELECT count(*) FROM totp_enrollments WHERE position($1::bytea in secret_ciphertext) > 0", []byte(enrollment.Secret)); n != 0 {
		t.Error("enrollment secret stored in plain text")
	}

	if _, err := f.Auth.ConfirmTOTPSetup(ctx, pending.Token, "000000"); !apperr.IsCode(err, auth.CodeInvalidCode) {
		t.Errorf("wrong first code: %v", err)
	}
	result, err := f.Auth.ConfirmTOTPSetup(ctx, pending.Token, f.Code(enrollment.Secret))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.RecoveryCodes) != 10 || result.Started.Session.Stage != auth.StageActive {
		t.Errorf("setup result: %d codes, stage %s", len(result.RecoveryCodes), result.Started.Session.Stage)
	}
	if result.Started.Token == pending.Token {
		t.Error("the session kept its pending token")
	}
	if _, err := f.Auth.Authenticate(ctx, pending.Token); !apperr.IsCode(err, auth.CodeSignInRequired) {
		t.Errorf("pending token still works: %v", err)
	}
	cur, err := f.Auth.Authenticate(ctx, result.Started.Token)
	if err != nil || cur.Session.Stage != auth.StageActive || cur.Session.TOTPVerifiedAt == nil {
		t.Fatalf("Authenticate = %+v, %v", cur, err)
	}
	if n := count(t, f, "SELECT count(*) FROM users_totp WHERE position($1::bytea in secret_ciphertext) > 0", []byte(enrollment.Secret)); n != 0 {
		t.Error("TOTP secret stored in plain text")
	}
	f.NextStep()

	// Later: sign in with a magic link and a TOTP code.
	signedIn := f.SignIn("ann@example.com", enrollment.Secret)
	if signedIn.Session.Stage != auth.StageActive || signedIn.Session.ExpiresAt != f.Clock.Now().Add(-30*time.Second).Add(auth.SessionLifetime) {
		t.Errorf("session = %+v", signedIn.Session)
	}
	msg, _ := f.Mailer.Last("ann@example.com")
	if msg.Subject != "Sign in to Quiver" || !strings.Contains(msg.Text, "https://quiver.example.com/auth/confirm#token=") {
		t.Errorf("email = %+v", msg)
	}

	want := []string{
		auth.EventUserCreated, auth.EventLinkIssued, auth.EventLinkConfirmed, auth.EventTOTPSetupCompleted,
		auth.EventSignInSucceeded, auth.EventLinkIssued, auth.EventLinkConfirmed, auth.EventSignInSucceeded,
	}
	if got := eventKinds(t, f, created.User.ID); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("events = %v\nwant     %v", got, want)
	}
}

func TestCreateUsers(t *testing.T) {
	f := authtest.New(t)
	if _, err := f.Auth.CreateOwner(ctx, "ann", "ann@example.com"); err != nil {
		t.Fatal(err)
	}
	_, err := f.Auth.CreateOwner(ctx, "bob", "bob@example.com")
	wantCode(t, err, auth.CodeOwnerExists)
	member, err := f.Auth.CreateMember(ctx, "bob", "bob@example.com")
	if err != nil || member.User.Role != auth.RoleMember || !strings.Contains(member.SetupLink, "/auth/setup#token=") {
		t.Fatalf("member = %+v, %v", member, err)
	}
	_, err = f.Auth.CreateMember(ctx, "bob2", "BOB@example.com")
	wantCode(t, err, "user_exists")
	_, err = f.Auth.CreateMember(ctx, "Not Valid!", "c@example.com")
	wantCode(t, err, apperr.CodeInvalid)
	_, err = f.Auth.CreateMember(ctx, "carol", "not-an-email")
	wantCode(t, err, apperr.CodeInvalid)
}

// Asking for a link looks the same whether or not the address has an account.
func TestRequestMagicLinkDoesntRevealAccounts(t *testing.T) {
	f := authtest.New(t)
	f.CreateAndSetUp("ann", "ann@example.com", true)
	before := count(t, f, "SELECT count(*) FROM magic_links")
	if err := f.Auth.RequestMagicLink(ctx, "nobody@example.com", auth.Client{}); err != nil {
		t.Errorf("unknown address: %v", err)
	}
	if err := f.Auth.RequestMagicLink(ctx, " ANN@example.com ", auth.Client{}); err != nil {
		t.Errorf("known address: %v", err)
	}
	f.Auth.Wait()
	if n := count(t, f, "SELECT count(*) FROM magic_links"); n != before+1 {
		t.Errorf("links = %d, want %d", n, before+1)
	}
	sent := f.Mailer.Sent()
	if len(sent) != 1 || sent[0].To != "ann@example.com" {
		t.Errorf("sent = %+v", sent)
	}
	wantCode(t, f.Auth.RequestMagicLink(ctx, "not an address", auth.Client{}), apperr.CodeInvalid)
}

func TestLinksAreSingleUseAndExpire(t *testing.T) {
	f := authtest.New(t)
	f.CreateAndSetUp("ann", "ann@example.com", true)
	request := func() string {
		t.Helper()
		if err := f.Auth.RequestMagicLink(ctx, "ann@example.com", auth.Client{}); err != nil {
			t.Fatal(err)
		}
		f.Auth.Wait()
		msg, _ := f.Mailer.Last("ann@example.com")
		return authtest.Token(t, authtest.LinkIn(msg.Text))
	}

	first, second := request(), request()
	if _, err := f.Auth.ConfirmLink(ctx, second, auth.Client{}); err != nil {
		t.Fatal(err)
	}
	_, err := f.Auth.ConfirmLink(ctx, second, auth.Client{})
	wantCode(t, err, auth.CodeSignInFailed) // used
	_, err = f.Auth.ConfirmLink(ctx, first, auth.Client{})
	wantCode(t, err, auth.CodeSignInFailed) // using one used up the other

	expiring := request()
	f.Clock.Advance(auth.SignInLinkLifetime)
	_, err = f.Auth.ConfirmLink(ctx, expiring, auth.Client{})
	wantCode(t, err, auth.CodeSignInFailed)

	_, err = f.Auth.ConfirmLink(ctx, "WRONGTOKEN", auth.Client{})
	wantCode(t, err, auth.CodeSignInFailed)
	_, err = f.Auth.ConfirmLink(ctx, "", auth.Client{})
	wantCode(t, err, auth.CodeSignInFailed)
}

func TestSetupLinkExpiresAfter24Hours(t *testing.T) {
	f := authtest.New(t)
	created, err := f.Auth.CreateOwner(ctx, "ann", "ann@example.com")
	if err != nil {
		t.Fatal(err)
	}
	f.Clock.Advance(auth.SetupLinkLifetime)
	_, err = f.Auth.ConfirmLink(ctx, authtest.Token(t, created.SetupLink), auth.Client{})
	wantCode(t, err, auth.CodeSignInFailed)
}

func pendingTOTP(t *testing.T, f *authtest.Fixture, username string) string {
	t.Helper()
	link, err := f.Auth.IssueLoginLink(ctx, username)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := f.Auth.ConfirmLink(ctx, authtest.Token(t, link), auth.Client{})
	if err != nil {
		t.Fatal(err)
	}
	if pending.Session.Stage != auth.StageTOTP {
		t.Fatalf("stage = %s", pending.Session.Stage)
	}
	return pending.Token
}

func TestTOTPCodeWorksOnce(t *testing.T) {
	f := authtest.New(t)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	code := f.Code(ann.Secret)
	if _, err := f.Auth.VerifyTOTP(ctx, pendingTOTP(t, f, "ann"), code); err != nil {
		t.Fatal(err)
	}
	// The same code again, in the same step, from another sign-in: refused.
	_, err := f.Auth.VerifyTOTP(ctx, pendingTOTP(t, f, "ann"), code)
	wantCode(t, err, auth.CodeInvalidCode)
	// So is the previous step's code (within the drift window, but older than the last one used).
	f.NextStep()
	_, err = f.Auth.VerifyTOTP(ctx, pendingTOTP(t, f, "ann"), code)
	wantCode(t, err, auth.CodeInvalidCode)
	// The next step's code works, and so does one a step ahead (clock drift).
	f.Clock.Advance(-30 * time.Second)
	f.Clock.Advance(60 * time.Second)
	ahead := f.Code(ann.Secret)
	f.Clock.Advance(-30 * time.Second)
	if _, err := f.Auth.VerifyTOTP(ctx, pendingTOTP(t, f, "ann"), ahead); err != nil {
		t.Errorf("code one step ahead: %v", err)
	}
}

func TestTOTPLocksAfterFiveWrongCodes(t *testing.T) {
	f := authtest.New(t)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	token := pendingTOTP(t, f, "ann")
	for i := range auth.MaxFailedCodes - 1 {
		_, err := f.Auth.VerifyTOTP(ctx, token, "000000")
		if !apperr.IsCode(err, auth.CodeInvalidCode) {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
	}
	_, err := f.Auth.VerifyTOTP(ctx, token, "000000")
	wantCode(t, err, auth.CodeTOTPLocked)
	// The user is told, once, until when.
	f.Auth.Wait()
	notice, ok := f.Mailer.Last("ann@example.com")
	until := f.Clock.Now().Add(auth.LockDuration).UTC().Format("2006-01-02 15:04 MST")
	if !ok || !strings.Contains(notice.Subject, "locked") || !strings.Contains(notice.Text, until) || !strings.Contains(notice.Text, "reset-totp") {
		t.Fatalf("lockout notice: %q %q", notice.Subject, notice.Text)
	}
	authtest.AssertNoLeak(t, "lockout notice", notice.Text, append([]string{ann.Secret, token}, ann.RecoveryCodes...)...)
	if strings.Contains(notice.Text, "https://") {
		t.Error("the lockout notice holds a link")
	}
	// Locked: even the right code (and a recovery code) is refused, and the wait doesn't grow.
	_, err = f.Auth.VerifyTOTP(ctx, token, f.Code(ann.Secret))
	wantCode(t, err, auth.CodeTOTPLocked)
	_, err = f.Auth.UseRecoveryCode(ctx, token, ann.RecoveryCodes[0])
	wantCode(t, err, auth.CodeTOTPLocked)
	// Step-up is locked as well.
	_, err = f.Auth.StepUp(ctx, ann.Session.Token, f.Code(ann.Secret))
	wantCode(t, err, auth.CodeTOTPLocked)

	f.Auth.Wait()
	if n := len(f.Mailer.Sent()); n != 1 {
		t.Errorf("%d emails, want only the lockout notice", n)
	}
	f.Clock.Advance(auth.LockDuration)
	if _, err := f.Auth.VerifyTOTP(ctx, pendingTOTP(t, f, "ann"), f.Code(ann.Secret)); err != nil {
		t.Errorf("after the lock: %v", err)
	}
	kinds := strings.Join(eventKinds(t, f, ann.User.ID), " ")
	if strings.Count(kinds, auth.EventSignInFailed) != auth.MaxFailedCodes || strings.Count(kinds, auth.EventTOTPLocked) != 1 {
		t.Errorf("events = %s", kinds)
	}
}

func TestRecoveryCode(t *testing.T) {
	f := authtest.New(t)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	code := ann.RecoveryCodes[3]

	token := pendingTOTP(t, f, "ann")
	_, err := f.Auth.UseRecoveryCode(ctx, token, "aaaaa-bbbbb")
	wantCode(t, err, auth.CodeInvalidCode)
	sess, err := f.Auth.UseRecoveryCode(ctx, token, strings.ToUpper(strings.ReplaceAll(code, "-", " ")))
	if err != nil {
		t.Fatal(err)
	}
	if sess.Stage != auth.StageTOTPSetup {
		t.Fatalf("stage = %s, want totp_setup", sess.Stage)
	}
	// Not signed in yet: it has to set up TOTP.
	if cur, _ := f.Auth.Authenticate(ctx, token); cur.Session.Stage != auth.StageTOTPSetup {
		t.Errorf("stage = %s", cur.Session.Stage)
	}

	// The code is used up.
	_, err = f.Auth.UseRecoveryCode(ctx, pendingTOTP(t, f, "ann"), code)
	wantCode(t, err, auth.CodeInvalidCode)
	// Until the new TOTP is confirmed, the old one still works (giving up half-way locks nobody out).
	if _, err := f.Auth.VerifyTOTP(ctx, pendingTOTP(t, f, "ann"), f.Code(ann.Secret)); err != nil {
		t.Errorf("old TOTP before re-setup: %v", err)
	}
	f.NextStep()

	newSecret, newCodes, started := f.FinishSetup(token)
	if started.Session.Stage != auth.StageActive || len(newCodes) != 10 || newSecret == ann.Secret {
		t.Fatalf("re-setup: %s, %d codes", started.Session.Stage, len(newCodes))
	}
	// The old TOTP and the old recovery codes are gone.
	_, err = f.Auth.VerifyTOTP(ctx, pendingTOTP(t, f, "ann"), f.Code(ann.Secret))
	wantCode(t, err, auth.CodeInvalidCode)
	_, err = f.Auth.UseRecoveryCode(ctx, pendingTOTP(t, f, "ann"), ann.RecoveryCodes[0])
	wantCode(t, err, auth.CodeInvalidCode)
	f.NextStep()
	if _, err := f.Auth.UseRecoveryCode(ctx, pendingTOTP(t, f, "ann"), newCodes[0]); err != nil {
		t.Errorf("new recovery code: %v", err)
	}
	if !strings.Contains(strings.Join(eventKinds(t, f, ann.User.ID), " "), auth.EventRecoveryCodeUsed) {
		t.Error("no recovery_code_used event")
	}
}

func TestStepUp(t *testing.T) {
	f := authtest.New(t)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	require := func() error {
		cur, err := f.Auth.Authenticate(ctx, ann.Session.Token)
		if err != nil {
			t.Fatal(err)
		}
		return f.Auth.RequireStepUp(auth.WithCurrent(ctx, cur))
	}
	// Signing in counts as a fresh TOTP verification (the fixture moved the clock 30 s on).
	if err := require(); err != nil {
		t.Errorf("right after sign-in: %v", err)
	}
	f.Clock.Advance(auth.StepUpWindow)
	wantCode(t, require(), auth.CodeStepUpRequired)
	wantCode(t, f.Auth.RequireStepUp(ctx), auth.CodeSignInRequired)

	_, err := f.Auth.StepUp(ctx, ann.Session.Token, "000000")
	wantCode(t, err, auth.CodeInvalidCode)
	sess, err := f.Auth.StepUp(ctx, ann.Session.Token, f.Code(ann.Secret))
	if err != nil || sess.TOTPVerifiedAt == nil || !sess.TOTPVerifiedAt.Equal(f.Clock.Now()) {
		t.Fatalf("StepUp = %+v, %v", sess, err)
	}
	if err := require(); err != nil {
		t.Errorf("after step-up: %v", err)
	}
	// A pending session can't step up.
	_, err = f.Auth.StepUp(ctx, pendingTOTP(t, f, "ann"), f.Code(ann.Secret))
	wantCode(t, err, auth.CodeWrongStage)
}

func TestSessionsSlideExpireAndEnd(t *testing.T) {
	f := authtest.New(t)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	token := ann.Session.Token

	f.Clock.Advance(2 * time.Hour)
	cur, err := f.Auth.Authenticate(ctx, token)
	if err != nil || !cur.Refreshed || !cur.Session.ExpiresAt.Equal(f.Clock.Now().Add(auth.SessionLifetime)) {
		t.Fatalf("refresh: %+v %v", cur, err)
	}
	if cur, _ := f.Auth.Authenticate(ctx, token); cur.Refreshed {
		t.Error("refreshed twice within the hour")
	}
	f.Clock.Advance(auth.SessionLifetime)
	_, err = f.Auth.Authenticate(ctx, token)
	wantCode(t, err, auth.CodeSignInRequired)

	// Revoke and sign out.
	second := f.SignIn("ann@example.com", ann.Secret)
	third := f.SignIn("ann@example.com", ann.Secret)
	who := auth.ActorFor(second.Session)
	list, err := f.Auth.ListSessions(ctx, who)
	if err != nil || len(list) != 2 || list[0].ID != third.Session.ID {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if err := f.Auth.RevokeSession(ctx, who, third.Session.ID); err != nil {
		t.Fatal(err)
	}
	_, err = f.Auth.Authenticate(ctx, third.Token)
	wantCode(t, err, auth.CodeSignInRequired)
	wantCode(t, f.Auth.RevokeSession(ctx, who, third.Session.ID), apperr.CodeNotFound)
	if err := f.Auth.SignOut(ctx, second.Token); err != nil {
		t.Fatal(err)
	}
	_, err = f.Auth.Authenticate(ctx, second.Token)
	wantCode(t, err, auth.CodeSignInRequired)
	if err := f.Auth.SignOut(ctx, second.Token); err != nil {
		t.Errorf("signing out twice: %v", err)
	}
	kinds := strings.Join(eventKinds(t, f, ann.User.ID), " ")
	if !strings.Contains(kinds, auth.EventSessionRevoked) || !strings.Contains(kinds, auth.EventSessionSignedOut) {
		t.Errorf("events = %s", kinds)
	}
}

func TestPendingSessionsExpireSoon(t *testing.T) {
	f := authtest.New(t)
	f.CreateAndSetUp("ann", "ann@example.com", true)
	token := pendingTOTP(t, f, "ann")
	f.Clock.Advance(15 * time.Minute)
	_, err := f.Auth.VerifyTOTP(ctx, token, "000000")
	wantCode(t, err, auth.CodeSignInRequired)
}

// Every user signs in on their own, and nobody can see or end another user's sessions.
func TestUsersAreIsolated(t *testing.T) {
	f := authtest.New(t)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	bob := f.CreateAndSetUp("bob", "bob@example.com", false)
	annActor, bobActor := auth.ActorFor(ann.Session.Session), auth.ActorFor(bob.Session.Session)
	if annActor.Kind != actor.User || annActor.ID != ann.User.ID || annActor.OwnerID != ann.User.ID || bobActor.ID != bob.User.ID {
		t.Errorf("actors = %+v %+v", annActor, bobActor)
	}
	wantCode(t, f.Auth.RevokeSession(ctx, bobActor, ann.Session.Session.ID), apperr.CodeNotFound)
	bobSessions, err := f.Auth.ListSessions(ctx, bobActor)
	if err != nil || len(bobSessions) != 1 || bobSessions[0].ID != bob.Session.Session.ID {
		t.Fatalf("bob's sessions = %+v, %v", bobSessions, err)
	}

	annSessions, err := f.Auth.ListSessions(ctx, annActor)
	if err != nil || len(annSessions) != 1 || annSessions[0].ID != ann.Session.Session.ID {
		t.Fatalf("ann's sessions = %+v, %v", annSessions, err)
	}
	wantCode(t, f.Auth.RevokeSession(ctx, annActor, bob.Session.Session.ID), apperr.CodeNotFound)
	if _, err := f.Auth.Authenticate(ctx, bob.Session.Token); err != nil {
		t.Errorf("bob's session ended by ann: %v", err)
	}
	// Bob's TOTP code doesn't work for Ann, and Ann's lock doesn't lock Bob.
	_, err = f.Auth.VerifyTOTP(ctx, pendingTOTP(t, f, "ann"), f.Code(bob.Secret))
	wantCode(t, err, auth.CodeInvalidCode)
	token := pendingTOTP(t, f, "ann")
	for range auth.MaxFailedCodes {
		_, _ = f.Auth.VerifyTOTP(ctx, token, "000000")
	}
	if _, err := f.Auth.VerifyTOTP(ctx, pendingTOTP(t, f, "bob"), f.Code(bob.Secret)); err != nil {
		t.Errorf("bob locked by ann's wrong codes: %v", err)
	}
	// Ann's recovery code doesn't work for Bob.
	_, err = f.Auth.UseRecoveryCode(ctx, pendingTOTP(t, f, "bob"), ann.RecoveryCodes[0])
	wantCode(t, err, auth.CodeInvalidCode)
	// Each one's TOTP secret is sealed with their own key.
	var annKey, bobKey []byte
	_ = f.Store.Pool.QueryRow(ctx, "SELECT wrapped_key FROM user_keys WHERE user_id = $1", ann.User.ID).Scan(&annKey)
	_ = f.Store.Pool.QueryRow(ctx, "SELECT wrapped_key FROM user_keys WHERE user_id = $1", bob.User.ID).Scan(&bobKey)
	if len(annKey) == 0 || string(annKey) == string(bobKey) {
		t.Error("users share a key")
	}
	if _, err := f.Auth.ListSessions(ctx, actor.Actor{Kind: actor.Machine, ID: ann.User.ID}); !apperr.IsKind(err, apperr.KindForbidden) {
		t.Errorf("machine listing sessions: %v", err)
	}
}

func TestResetTOTP(t *testing.T) {
	f := authtest.New(t)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	// A sign-in link asked for before the reset must not survive it.
	if err := f.Auth.RequestMagicLink(ctx, "ann@example.com", auth.Client{}); err != nil {
		t.Fatal(err)
	}
	f.Auth.Wait()
	before, _ := f.Mailer.Last("ann@example.com")
	setupLink, err := f.Auth.ResetTOTP(ctx, "ann")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(setupLink, "/auth/setup#token=") {
		t.Fatalf("reset printed %q", setupLink)
	}
	_, err = f.Auth.ConfirmLink(ctx, authtest.Token(t, authtest.LinkIn(before.Text)), auth.Client{})
	wantCode(t, err, auth.CodeSignInFailed)
	_, err = f.Auth.Authenticate(ctx, ann.Session.Token)
	wantCode(t, err, auth.CodeSignInRequired) // sessions ended
	if n := count(t, f, "SELECT count(*) FROM recovery_codes WHERE user_id = $1", ann.User.ID); n != 0 {
		t.Errorf("recovery codes left: %d", n)
	}
	pending, err := f.Auth.ConfirmLink(ctx, authtest.Token(t, setupLink), auth.Client{})
	if err != nil || pending.Session.Stage != auth.StageTOTPSetup {
		t.Fatalf("after reset: %+v %v", pending.Session, err)
	}
	if _, _, started := f.FinishSetup(pending.Token); started.Session.Stage != auth.StageActive {
		t.Error("setup after reset didn't sign in")
	}
	// Setting up TOTP again replaced the old one: the address on file is told.
	f.Auth.Wait()
	if msg, _ := f.Mailer.Last("ann@example.com"); !strings.Contains(msg.Subject, "authenticator was replaced") {
		t.Errorf("no replacement notice, last email %q", msg.Subject)
	}
	_, err = f.Auth.ResetTOTP(ctx, "nobody")
	wantCode(t, err, apperr.CodeNotFound)
	if !strings.Contains(strings.Join(eventKinds(t, f, ann.User.ID), " "), auth.EventTOTPReset) {
		t.Error("no totp_reset event")
	}
}

func TestLoginLinkExpiresAfterTenMinutes(t *testing.T) {
	f := authtest.New(t)
	f.CreateAndSetUp("ann", "ann@example.com", true)
	link, err := f.Auth.IssueLoginLink(ctx, "ann")
	if err != nil || !strings.Contains(link, "/auth/confirm#token=") {
		t.Fatalf("%q %v", link, err)
	}
	f.Clock.Advance(auth.LoginLinkLifetime)
	_, err = f.Auth.ConfirmLink(ctx, authtest.Token(t, link), auth.Client{})
	wantCode(t, err, auth.CodeSignInFailed)
}

// Deleting a user's key makes their TOTP secret unrecoverable, with an error that says so and holds no secret.
func TestDeletingTheUserKeyShredsTheirSecrets(t *testing.T) {
	f := authtest.New(t)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	token := pendingTOTP(t, f, "ann")
	if _, err := f.Store.Pool.Exec(ctx, "DELETE FROM user_keys WHERE user_id = $1", ann.User.ID); err != nil {
		t.Fatal(err)
	}
	code := f.Code(ann.Secret)
	_, err := f.Auth.VerifyTOTP(ctx, token, code)
	if !errors.Is(err, authkeys.ErrUserKeyMissing) {
		t.Fatalf("err = %v, want ErrUserKeyMissing", err)
	}
	if apperr.IsKind(err, apperr.KindUnauthorized) {
		t.Error("a missing key must not look like a wrong code")
	}
	authtest.AssertNoLeak(t, "error", fmt.Sprintf("%v %+v", err, err), ann.Secret, code, token)
}

// Tokens, TOTP secrets and recovery codes never reach the log, errors or events.
func TestSecretsDontLeak(t *testing.T) {
	f := authtest.New(t)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	link, err := f.Auth.IssueLoginLink(ctx, "ann")
	if err != nil {
		t.Fatal(err)
	}
	linkToken := authtest.Token(t, link)
	pending, err := f.Auth.ConfirmLink(ctx, linkToken, auth.Client{})
	if err != nil {
		t.Fatal(err)
	}
	var errs []string
	collect := func(err error) {
		if err != nil {
			errs = append(errs, fmt.Sprintf("%v | %+v | %#v", err, err, err))
		}
	}
	_, err = f.Auth.ConfirmLink(ctx, linkToken, auth.Client{}) // used
	collect(err)
	_, err = f.Auth.VerifyTOTP(ctx, pending.Token, ann.RecoveryCodes[1]) // a recovery code as a TOTP code
	collect(err)
	_, err = f.Auth.UseRecoveryCode(ctx, pending.Token, f.Code(ann.Secret)) // and the other way round
	collect(err)
	_, err = f.Auth.StepUp(ctx, ann.Session.Token, "123456")
	collect(err)
	_, err = f.Auth.Authenticate(ctx, ann.Session.Token+"x")
	collect(err)
	if len(errs) < 5 {
		t.Fatalf("expected five errors, got %d", len(errs))
	}

	var data []string
	rows, err := f.Store.Pool.Query(ctx, "SELECT data::text FROM events")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var d string
		_ = rows.Scan(&d)
		data = append(data, d)
	}
	rows.Close()
	j, _ := json.Marshal(ann.Session.Session) // what the API may expose about a session
	secrets := append([]string{linkToken, pending.Token, ann.Session.Token, ann.Secret}, ann.RecoveryCodes...)
	authtest.AssertNoLeak(t, "log", f.Logs.String(), secrets...)
	authtest.AssertNoLeak(t, "errors", strings.Join(errs, "\n"), secrets...)
	authtest.AssertNoLeak(t, "events", strings.Join(data, "\n"), secrets...)
	authtest.AssertNoLeak(t, "session", string(j), secrets...)
}

// A user without TOTP who asks for a sign-in link gets no link, only a notice saying to ask the admin.
func TestNoSignInLinkWithoutTOTP(t *testing.T) {
	f := authtest.New(t)
	f.CreateAndSetUp("ann", "ann@example.com", true)
	bob, err := f.Auth.CreateMember(ctx, "bob", "bob@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Auth.RequestMagicLink(ctx, "bob@example.com", auth.Client{}); err != nil {
		t.Fatal(err)
	}
	f.Auth.Wait()
	msg, ok := f.Mailer.Last("bob@example.com")
	if !ok || !strings.Contains(msg.Subject, "isn't set up yet") || !strings.Contains(msg.Text, "admin") {
		t.Fatalf("notice: %q %q", msg.Subject, msg.Text)
	}
	if strings.Contains(msg.Text, "token=") || strings.Contains(msg.Text, "https://") {
		t.Error("the notice holds a link")
	}
	if n := count(t, f, "SELECT count(*) FROM magic_links WHERE user_id = $1 AND purpose = 'sign_in'", bob.User.ID); n != 0 {
		t.Errorf("%d sign-in links stored", n)
	}
	// The setup link from create-user still works.
	if pending, err := f.Auth.ConfirmLink(ctx, authtest.Token(t, bob.SetupLink), auth.Client{}); err != nil || pending.Session.Stage != auth.StageTOTPSetup {
		t.Fatalf("setup link: %+v %v", pending.Session, err)
	}
}

// An emailed link alone never sets up a second factor: a sign-in link of a user who has no TOTP (any more) fails
// like any bad link. Setup and admin login links still can.
func TestEmailedLinkCantSetUpTOTP(t *testing.T) {
	f := authtest.New(t)
	f.CreateAndSetUp("ann", "ann@example.com", true)
	bob := f.CreateAndSetUp("bob", "bob@example.com", false)
	if err := f.Auth.RequestMagicLink(ctx, "bob@example.com", auth.Client{}); err != nil {
		t.Fatal(err)
	}
	f.Auth.Wait()
	msg, ok := f.Mailer.Last("bob@example.com")
	if !ok {
		t.Fatal("no email")
	}
	// The TOTP disappears after the link went out (RequestMagicLink no longer issues one without TOTP).
	if _, err := f.Store.Pool.Exec(ctx, "DELETE FROM users_totp WHERE user_id = $1", bob.User.ID); err != nil {
		t.Fatal(err)
	}
	sessionsBefore := count(t, f, "SELECT count(*) FROM sessions WHERE user_id = $1", bob.User.ID)
	_, err := f.Auth.ConfirmLink(ctx, authtest.Token(t, authtest.LinkIn(msg.Text)), auth.Client{})
	wantCode(t, err, auth.CodeSignInFailed)
	if n := count(t, f, "SELECT count(*) FROM sessions WHERE user_id = $1", bob.User.ID); n != sessionsBefore {
		t.Errorf("%d sessions started", n-sessionsBefore)
	}
	created := auth.Created{SetupLink: mustLoginLink(t, f, "bob")}
	// An admin login link leads to TOTP setup.
	if pending, err := f.Auth.ConfirmLink(ctx, authtest.Token(t, created.SetupLink), auth.Client{}); err != nil || pending.Session.Stage != auth.StageTOTPSetup {
		t.Fatalf("login link: %+v %v", pending.Session, err)
	}
}

func mustLoginLink(t *testing.T, f *authtest.Fixture, username string) string {
	t.Helper()
	link, err := f.Auth.IssueLoginLink(ctx, username)
	if err != nil {
		t.Fatal(err)
	}
	return link
}

// Using a recovery code and replacing TOTP each email the address on file, without any code or link. The first setup
// doesn't.
func TestSecurityNotices(t *testing.T) {
	f := authtest.New(t)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	f.Auth.Wait()
	if n := len(f.Mailer.Sent()); n != 0 {
		t.Fatalf("first setup sent %d emails", n)
	}
	token := pendingTOTP(t, f, "ann")
	if _, err := f.Auth.UseRecoveryCode(ctx, token, ann.RecoveryCodes[0]); err != nil {
		t.Fatal(err)
	}
	f.Auth.Wait()
	used, ok := f.Mailer.Last("ann@example.com")
	if !ok || !strings.Contains(used.Subject, "recovery code was used") || !strings.Contains(used.Text, "9 unused recovery codes") {
		t.Fatalf("recovery notice: %q %q", used.Subject, used.Text)
	}
	var firstSetUp time.Time
	if err := f.Store.Pool.QueryRow(ctx, "SELECT totp_first_set_up_at FROM users WHERE id = $1", ann.User.ID).Scan(&firstSetUp); err != nil {
		t.Fatal(err)
	}
	// Replacement doesn't depend on the audit log: trim all of ann's events first.
	if _, err := f.Store.Pool.Exec(ctx, "DELETE FROM events WHERE owner_id = $1", ann.User.ID); err != nil {
		t.Fatal(err)
	}
	secret, codes, _ := f.FinishSetup(token)
	f.Auth.Wait()
	replaced, _ := f.Mailer.Last("ann@example.com")
	var after time.Time
	if err := f.Store.Pool.QueryRow(ctx, "SELECT totp_first_set_up_at FROM users WHERE id = $1", ann.User.ID).Scan(&after); err != nil || !after.Equal(firstSetUp) {
		t.Errorf("first setup time moved: %v → %v (%v)", firstSetUp, after, err)
	}
	if !strings.Contains(replaced.Subject, "authenticator was replaced") {
		t.Fatalf("replacement notice: %q", replaced.Subject)
	}
	secrets := append(append([]string{ann.Secret, secret, token}, ann.RecoveryCodes...), codes...)
	for _, msg := range []mail.Message{used, replaced} {
		authtest.AssertNoLeak(t, "notice "+msg.Subject, msg.Subject+msg.Text, secrets...)
		if strings.Contains(msg.Text, "token=") || strings.Contains(msg.Text, "https://") {
			t.Errorf("notice %q holds a link", msg.Subject)
		}
	}
}

// A panic in the mail driver is caught and logged without the message; the request isn't affected.
func TestMailPanicIsContained(t *testing.T) {
	f := authtest.New(t)
	f.CreateAndSetUp("ann", "ann@example.com", true)
	f.Mailer.PanicOnSend()
	if err := f.Auth.RequestMagicLink(ctx, "ann@example.com", auth.Client{}); err != nil {
		t.Fatal(err)
	}
	f.Auth.Wait()
	logs := f.Logs.String()
	if !strings.Contains(logs, "panic while sending email") {
		t.Errorf("panic not logged:\n%s", logs)
	}
	if strings.Contains(logs, "token=") || strings.Contains(logs, "mail driver broke") {
		t.Error("the panic's message (with the link) was logged")
	}
}

// Each lockout in a row doubles the wait; a successful sign-in resets it.
func TestLockoutsEscalate(t *testing.T) {
	f := authtest.New(t)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	lockOut := func() {
		t.Helper()
		token := pendingTOTP(t, f, "ann")
		for range auth.MaxFailedCodes {
			_, _ = f.Auth.VerifyTOTP(ctx, token, "000000")
		}
		_, err := f.Auth.VerifyTOTP(ctx, token, f.Code(ann.Secret))
		wantCode(t, err, auth.CodeTOTPLocked)
	}
	lockedFor := func() time.Duration {
		t.Helper()
		var until time.Time
		if err := f.Store.Pool.QueryRow(ctx, "SELECT locked_until FROM users_totp WHERE user_id = $1", ann.User.ID).Scan(&until); err != nil {
			t.Fatal(err)
		}
		return until.Sub(f.Clock.Now())
	}
	for _, want := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour} {
		lockOut()
		if got := lockedFor(); got != want {
			t.Fatalf("locked for %s, want %s", got, want)
		}
		f.Clock.Advance(want)
		f.NextStep()
	}
	for range 4 { // 4h, 8h, 16h, then the cap
		lockOut()
		f.Clock.Advance(lockedFor())
		f.NextStep()
	}
	lockOut()
	if got := lockedFor(); got != auth.MaxLockDuration {
		t.Fatalf("locked for %s, want the cap %s", got, auth.MaxLockDuration)
	}
	f.Clock.Advance(auth.MaxLockDuration)
	f.NextStep()
	f.SignIn("ann@example.com", ann.Secret)
	f.NextStep()
	lockOut()
	if got := lockedFor(); got != auth.LockDuration {
		t.Errorf("after a sign-in, locked for %s, want %s", got, auth.LockDuration)
	}
}

// The database itself allows one owner, whatever the code does.
func TestOneOwnerInTheDatabase(t *testing.T) {
	f := authtest.New(t)
	f.CreateAndSetUp("ann", "ann@example.com", true)
	_, err := f.Store.Pool.Exec(ctx, `INSERT INTO users (id, username, email, role, created_at, updated_at)
		VALUES ($1, 'eve', 'eve@example.com', 'owner', now(), now())`, uuid.NewV7())
	if err == nil || !strings.Contains(err.Error(), "users_one_owner") {
		t.Errorf("second owner: %v", err)
	}
}
