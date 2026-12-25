package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/zeyrie/gokit/ratelimit"

	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/auth/authtest"
)

const cookieName = "__Host-quiver_session" // the server is https

// authAPI serves the API with a real sign-in service, plus an operation that needs step-up.
func authAPI(t *testing.T, limits LimitSettings) (*authtest.Fixture, http.Handler) {
	t.Helper()
	f := authtest.New(t)
	l, err := NewLimits(limits, f.Clock)
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api := New(router, Deps{Logger: f.Logger, Auth: f.Auth, PublicURL: authtest.PublicURL, Limits: l})
	huma.Register(api, withAccess(huma.Operation{OperationID: "sensitive", Method: http.MethodPost, Path: "/sensitive"}, AccessUser),
		func(ctx context.Context, _ *struct{}) (*struct{}, error) {
			if err := requireStepUp(ctx, f.Auth); err != nil {
				return nil, fail(ctx, f.Logger, err)
			}
			return nil, nil
		})
	return f, router
}

var roomyLimits = LimitSettings{
	LinkPerIP:    ratelimit.Limit{Events: 1000, Per: time.Hour, Burst: 1000},
	LinkPerEmail: ratelimit.Limit{Events: 1000, Per: time.Hour, Burst: 1000},
	CodePerIP:    ratelimit.Limit{Events: 1000, Per: time.Hour, Burst: 1000},
}

// browser keeps the session cookie between requests, as a browser on the console's origin does.
type browser struct {
	t      *testing.T
	h      http.Handler
	cookie *http.Cookie
	// bodies collects every answer, to check that none leaks a secret it shouldn't.
	bodies []string
}

func (b *browser) do(method, path, body string, header ...string) *httptest.ResponseRecorder {
	b.t.Helper()
	req := httptest.NewRequest(method, "https://quiver.example.com"+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("User-Agent", "test-browser")
	req.RemoteAddr = "192.0.2.10:1234"
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	if b.cookie != nil {
		req.AddCookie(b.cookie)
	}
	rec := httptest.NewRecorder()
	b.h.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.Name != cookieName {
			continue
		}
		if c.MaxAge < 0 || c.Value == "" {
			b.cookie = nil
		} else {
			b.cookie = c
		}
	}
	b.bodies = append(b.bodies, rec.Body.String())
	return rec
}

func expect[T any](t *testing.T, rec *httptest.ResponseRecorder, status int) T {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d: %s", rec.Code, status, rec.Body)
	}
	var v T
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatalf("decode %s: %v", rec.Body, err)
		}
	}
	return v
}

func expectProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	p := expect[Problem](t, rec, status)
	if p.Code != code || rec.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("problem = %+v (%s), want code %s", p, rec.Header().Get("Content-Type"), code)
	}
}

func body(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// setUpOverHTTP goes through a new user's setup link in a browser, and returns their TOTP secret and recovery codes.
func setUpOverHTTP(t *testing.T, f *authtest.Fixture, b *browser, created auth.Created) (string, []string) {
	t.Helper()
	state := expect[SignInState](t, b.do("POST", "/auth/magic-link/confirm", body(map[string]string{"token": authtest.Token(t, created.SetupLink)})), 200)
	if state.Stage != "totp_setup" || b.cookie == nil {
		t.Fatalf("after setup link: %+v, cookie %v", state, b.cookie)
	}
	enrollment := expect[TOTPEnrollment](t, b.do("POST", "/auth/totp/setup", ""), 200)
	if !strings.HasPrefix(enrollment.URI, "otpauth://totp/Quiver:") || !strings.HasPrefix(enrollment.QRCode, "data:image/png;base64,") {
		t.Errorf("enrollment = %+v", enrollment)
	}
	pendingCookie := b.cookie.Value
	done := expect[SetupCompleted](t, b.do("POST", "/auth/totp/setup/confirm", body(map[string]string{"code": f.Code(enrollment.Secret)})), 200)
	if done.Stage != "active" || len(done.RecoveryCodes) != 10 || b.cookie == nil || b.cookie.Value == pendingCookie {
		t.Fatalf("setup confirm: %+v", done)
	}
	f.NextStep()
	return enrollment.Secret, done.RecoveryCodes
}

func TestSignInOverHTTP(t *testing.T) {
	f, h := authAPI(t, roomyLimits)
	created, err := f.Auth.CreateOwner(context.Background(), "ann", "ann@example.com")
	if err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, h: h}
	expect[SignInState](t, b.do("GET", "/auth/state", ""), 200)
	secret, codes := setUpOverHTTP(t, f, b, created)
	setupCookie := b.cookie.Value

	// A new browser signs in with a magic link and a TOTP code.
	b2 := &browser{t: t, h: h}
	if rec := b2.do("POST", "/auth/magic-link", body(map[string]string{"email": "ann@example.com"})); rec.Code != http.StatusAccepted {
		t.Fatalf("magic link = %d %s", rec.Code, rec.Body)
	}
	f.Auth.Wait()
	msg, _ := f.Mailer.Last("ann@example.com")
	linkToken := authtest.Token(t, authtest.LinkIn(msg.Text))
	state := expect[SignInState](t, b2.do("POST", "/auth/magic-link/confirm", body(map[string]string{"token": linkToken})), 200)
	if state.Stage != "totp" {
		t.Fatalf("stage = %s", state.Stage)
	}
	c := b2.cookie
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
		t.Errorf("cookie = %+v", c)
	}
	// Pending: not signed in yet.
	expectProblem(t, b2.do("GET", "/me", ""), 401, auth.CodeSignInIncomplete)
	if s := expect[SignInState](t, b2.do("GET", "/auth/state", ""), 200); s.Stage != "totp" {
		t.Errorf("state = %+v", s)
	}
	expectProblem(t, b2.do("POST", "/auth/totp", body(map[string]string{"code": "000000"})), 401, auth.CodeInvalidCode)
	expect[SignInState](t, b2.do("POST", "/auth/totp", body(map[string]string{"code": f.Code(secret)})), 200)
	f.NextStep()

	me := expect[Me](t, b2.do("GET", "/me", ""), 200)
	if me.Username != "ann" || me.Email != "ann@example.com" || me.Role != "owner" || me.Session.ID == (me.ID) || !me.Session.Current {
		t.Errorf("me = %+v", me)
	}
	if b2.cookie.Expires.Before(f.Clock.Now().Add(29 * 24 * time.Hour)) {
		t.Errorf("cookie expires %v, want about 30 days", b2.cookie.Expires)
	}
	list := expect[SessionList](t, b2.do("GET", "/sessions", ""), 200)
	if len(list.Sessions) != 2 || !list.Sessions[0].Current || list.Sessions[0].UserAgent != "test-browser" || list.Sessions[0].IP != "192.0.2.10" {
		t.Errorf("sessions = %+v", list)
	}

	// Step-up: fresh right after sign-in, needed again after 5 minutes.
	if rec := b2.do("POST", "/sensitive", ""); rec.Code != http.StatusNoContent {
		t.Errorf("sensitive right after sign-in = %d %s", rec.Code, rec.Body)
	}
	f.Clock.Advance(auth.StepUpWindow + time.Second)
	expectProblem(t, b2.do("POST", "/sensitive", ""), 403, auth.CodeStepUpRequired)
	stepUp := expect[StepUp](t, b2.do("POST", "/auth/step-up", body(map[string]string{"code": f.Code(secret)})), 200)
	if !stepUp.ValidUntil.Equal(f.Clock.Now().Add(auth.StepUpWindow)) {
		t.Errorf("step-up = %+v", stepUp)
	}
	if rec := b2.do("POST", "/sensitive", ""); rec.Code != http.StatusNoContent {
		t.Errorf("sensitive after step-up = %d %s", rec.Code, rec.Body)
	}

	// Revoke the first browser's session, then sign out.
	var other SessionInfo
	for _, s := range list.Sessions {
		if !s.Current {
			other = s
		}
	}
	if rec := b2.do("DELETE", "/sessions/"+other.ID.String(), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body)
	}
	expectProblem(t, b.do("GET", "/me", ""), 401, auth.CodeSignInRequired)
	if b.cookie != nil {
		t.Error("a revoked session's cookie isn't cleared")
	}
	if rec := b2.do("POST", "/auth/sign-out", ""); rec.Code != http.StatusNoContent || b2.cookie != nil {
		t.Fatalf("sign-out = %d, cookie %v", rec.Code, b2.cookie)
	}
	expectProblem(t, b2.do("GET", "/me", ""), 401, auth.CodeSignInRequired)

	// Responses never carried a token or code they weren't meant to (setup answers carry the secret and codes by design).
	secrets := append([]string{linkToken, setupCookie}, codes...)
	authtest.AssertNoLeak(t, "responses", strings.Join(b2.bodies, "\n"), append(secrets, secret)...)
	authtest.AssertNoLeak(t, "log", f.Logs.String(), append(secrets, secret, c.Value)...)
}

func TestRecoveryCodeOverHTTP(t *testing.T) {
	f, h := authAPI(t, roomyLimits)
	created, _ := f.Auth.CreateOwner(context.Background(), "ann", "ann@example.com")
	b := &browser{t: t, h: h}
	_, codes := setUpOverHTTP(t, f, b, created)
	link, _ := f.Auth.IssueLoginLink(context.Background(), "ann")
	b2 := &browser{t: t, h: h}
	expect[SignInState](t, b2.do("POST", "/auth/magic-link/confirm", body(map[string]string{"token": authtest.Token(t, link)})), 200)
	state := expect[SignInState](t, b2.do("POST", "/auth/recovery-code", body(map[string]string{"code": codes[0]})), 200)
	if state.Stage != "totp_setup" {
		t.Fatalf("stage = %s", state.Stage)
	}
	expectProblem(t, b2.do("GET", "/me", ""), 401, auth.CodeSignInIncomplete)
	enrollment := expect[TOTPEnrollment](t, b2.do("POST", "/auth/totp/setup", ""), 200)
	expect[SetupCompleted](t, b2.do("POST", "/auth/totp/setup/confirm", body(map[string]string{"code": f.Code(enrollment.Secret)})), 200)
	expect[Me](t, b2.do("GET", "/me", ""), 200)
}

func TestSignInStepsNeedASession(t *testing.T) {
	_, h := authAPI(t, roomyLimits)
	b := &browser{t: t, h: h}
	for _, path := range []string{"/auth/totp", "/auth/recovery-code", "/auth/totp/setup/confirm"} {
		expectProblem(t, b.do("POST", path, body(map[string]string{"code": "123456"})), 401, auth.CodeSignInRequired)
	}
	expectProblem(t, b.do("GET", "/me", ""), 401, auth.CodeSignInRequired)
	expectProblem(t, b.do("GET", "/sessions", ""), 401, auth.CodeSignInRequired)
	expectProblem(t, b.do("POST", "/auth/step-up", body(map[string]string{"code": "123456"})), 401, auth.CodeSignInRequired)
	b.cookie = &http.Cookie{Name: cookieName, Value: "FORGED"}
	expectProblem(t, b.do("GET", "/me", ""), 401, auth.CodeSignInRequired)
	if b.cookie != nil {
		t.Error("an invalid cookie isn't cleared")
	}
	if s := expect[SignInState](t, b.do("GET", "/auth/state", ""), 200); s.Stage != "none" {
		t.Errorf("state = %+v", s)
	}
	if rec := b.do("GET", "/meta", ""); rec.Code != http.StatusOK {
		t.Errorf("meta = %d", rec.Code)
	}
}

// Known and unknown addresses get the same answer.
func TestMagicLinkAnswerIsTheSameForEveryone(t *testing.T) {
	f, h := authAPI(t, roomyLimits)
	f.CreateAndSetUp("ann", "ann@example.com", true)
	if _, err := f.Auth.CreateMember(context.Background(), "bob", "bob@example.com"); err != nil { // no TOTP yet
		t.Fatal(err)
	}
	b := &browser{t: t, h: h}
	known := b.do("POST", "/auth/magic-link", body(map[string]string{"email": "ann@example.com"}))
	for _, email := range []string{"nobody@example.com", "bob@example.com"} {
		other := b.do("POST", "/auth/magic-link", body(map[string]string{"email": email}))
		if known.Code != http.StatusAccepted || other.Code != known.Code || other.Body.String() != known.Body.String() ||
			len(other.Header()) != len(known.Header()) {
			t.Errorf("known %d %q %v\n%s %d %q %v", known.Code, known.Body, known.Header(), email, other.Code, other.Body, other.Header())
		}
	}
	expectProblem(t, b.do("POST", "/auth/magic-link", body(map[string]string{"email": "nope"})), 422, "invalid")
}

func TestCrossOriginRequestsAreRefused(t *testing.T) {
	f, h := authAPI(t, roomyLimits)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	b := &browser{t: t, h: h, cookie: &http.Cookie{Name: cookieName, Value: ann.Session.Token}}
	for _, header := range [][]string{
		{"Sec-Fetch-Site", "cross-site"},
		{"Sec-Fetch-Site", "", "Origin", "https://evil.example"},
	} {
		expectProblem(t, b.do("POST", "/auth/magic-link", body(map[string]string{"email": "ann@example.com"}), header...), 403, CodeCrossOrigin)
		expectProblem(t, b.do("POST", "/auth/sign-out", "", header...), 403, CodeCrossOrigin)
		expectProblem(t, b.do("DELETE", "/sessions/"+ann.Session.Session.ID.String(), "", header...), 403, CodeCrossOrigin)
	}
	f.Auth.Wait()
	if len(f.Mailer.Sent()) != 0 {
		t.Error("a cross-origin request sent mail")
	}
	// Sign-in steps too: another site can't confirm a link or enter a code in a visitor's browser.
	link, err := f.Auth.IssueLoginLink(context.Background(), "ann")
	if err != nil {
		t.Fatal(err)
	}
	other := &browser{t: t, h: h}
	confirm := body(map[string]string{"token": authtest.Token(t, link)})
	expectProblem(t, other.do("POST", "/auth/magic-link/confirm", confirm, "Sec-Fetch-Site", "cross-site"), 403, CodeCrossOrigin)
	expectProblem(t, other.do("POST", "/auth/magic-link/confirm", confirm, "Sec-Fetch-Site", "", "Origin", "https://evil.example"), 403, CodeCrossOrigin)
	expect[map[string]any](t, other.do("POST", "/auth/magic-link/confirm", confirm), 200) // the link wasn't used up
	code := body(map[string]string{"code": f.Code(ann.Secret)})
	expectProblem(t, other.do("POST", "/auth/totp", code, "Sec-Fetch-Site", "cross-site"), 403, CodeCrossOrigin)
	expectProblem(t, other.do("POST", "/auth/totp", code, "Sec-Fetch-Site", "", "Origin", "https://evil.example"), 403, CodeCrossOrigin)
	expect[map[string]any](t, other.do("POST", "/auth/totp", code), 200) // the code wasn't used up either
	// Reading is fine, and the session survived.
	if rec := b.do("GET", "/me", "", "Sec-Fetch-Site", "cross-site"); rec.Code != http.StatusOK {
		t.Errorf("GET /me = %d", rec.Code)
	}
	// The public origin itself is trusted.
	if rec := b.do("POST", "/sensitive", "", "Sec-Fetch-Site", "", "Origin", "https://quiver.example.com"); rec.Code == http.StatusForbidden &&
		strings.Contains(rec.Body.String(), CodeCrossOrigin) {
		t.Errorf("same origin refused: %s", rec.Body)
	}
}

func TestSignInIsRateLimited(t *testing.T) {
	limits := roomyLimits
	limits.LinkPerEmail = ratelimit.Limit{Events: 1, Per: time.Hour, Burst: 2}
	limits.CodePerIP = ratelimit.Limit{Events: 1, Per: time.Hour, Burst: 3}
	f, h := authAPI(t, limits)
	b := &browser{t: t, h: h}
	ask := func(email string) *httptest.ResponseRecorder {
		return b.do("POST", "/auth/magic-link", body(map[string]string{"email": email}))
	}
	ask("ann@example.com")
	ask("ANN@example.com")
	rec := ask("ann@example.com")
	expectProblem(t, rec, 429, "rate_limited")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	// Another address has its own limit.
	if rec := ask("bob@example.com"); rec.Code != http.StatusAccepted {
		t.Errorf("other address = %d", rec.Code)
	}
	for range 3 {
		b.do("POST", "/auth/magic-link/confirm", body(map[string]string{"token": "WRONG"}))
	}
	expectProblem(t, b.do("POST", "/auth/magic-link/confirm", body(map[string]string{"token": "WRONG"})), 429, "rate_limited")
	f.Clock.Advance(time.Hour)
	expectProblem(t, b.do("POST", "/auth/magic-link/confirm", body(map[string]string{"token": "WRONG"})), 401, auth.CodeSignInFailed)
}

// Without trusted proxies, X-Forwarded-For is ignored: a client can't spoof its way out of the per-network limit.
func TestSpoofedForwardedForIsIgnored(t *testing.T) {
	limits := roomyLimits
	limits.LinkPerIP = ratelimit.Limit{Events: 1, Per: time.Hour, Burst: 2}
	_, h := authAPI(t, limits)
	b := &browser{t: t, h: h}
	for i, ip := range []string{"203.0.113.1", "203.0.113.2"} {
		rec := b.do("POST", "/auth/magic-link", body(map[string]string{"email": "ann@example.com"}), "X-Forwarded-For", ip)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("request %d = %d", i, rec.Code)
		}
	}
	rec := b.do("POST", "/auth/magic-link", body(map[string]string{"email": "bob@example.com"}), "X-Forwarded-For", "203.0.113.3")
	expectProblem(t, rec, 429, "rate_limited")
}

// Two users signed in at once only ever see and end their own sessions.
func TestSessionsAreIsolatedOverHTTP(t *testing.T) {
	f, h := authAPI(t, roomyLimits)
	ann := f.CreateAndSetUp("ann", "ann@example.com", true)
	bob := f.CreateAndSetUp("bob", "bob@example.com", false)
	annB := &browser{t: t, h: h, cookie: &http.Cookie{Name: cookieName, Value: ann.Session.Token}}
	bobB := &browser{t: t, h: h, cookie: &http.Cookie{Name: cookieName, Value: bob.Session.Token}}

	if me := expect[Me](t, bobB.do("GET", "/me", ""), 200); me.Username != "bob" || me.Role != "member" {
		t.Errorf("bob = %+v", me)
	}
	list := expect[SessionList](t, bobB.do("GET", "/sessions", ""), 200)
	if len(list.Sessions) != 1 || list.Sessions[0].ID != bob.Session.Session.ID {
		t.Errorf("bob's sessions = %+v", list)
	}
	expectProblem(t, bobB.do("DELETE", "/sessions/"+ann.Session.Session.ID.String(), ""), 404, "not_found")
	expect[Me](t, annB.do("GET", "/me", ""), 200)
}
