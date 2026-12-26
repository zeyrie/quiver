package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/zeyrie/gokit/clock"
	"github.com/zeyrie/gokit/ids"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/api"
	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/auth/authtest"
	"github.com/zeyrie/quiver/internal/config"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/keyring"
	"github.com/zeyrie/quiver/internal/store/storetest"
)

type fakeDB struct{ err error }

func (f fakeDB) Ping(context.Context) error { return f.err }

type funcDB func(context.Context) error

func (f funcDB) Ping(ctx context.Context) error { return f(ctx) }

func testRoutes(db pinger) http.Handler {
	logger := slog.New(slog.DiscardHandler)
	return routes(logger, db, &ids.Sequence{}, nil, api.Deps{Logger: logger, Build: api.BuildInfo{Version: "1.0.0", Commit: "abc"}}, writeTimeout)
}

func get(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func TestHealthz(t *testing.T) {
	rec := get(t, testRoutes(fakeDB{err: errors.New("down")}), "/healthz")
	if rec.Code != http.StatusOK {
		t.Errorf("healthz = %d, want 200 even without a database", rec.Code)
	}
	if rec.Header().Get("X-Request-ID") == "" {
		t.Error("no request ID")
	}
}

func TestReadyzWithDatabase(t *testing.T) {
	s := storetest.New(t)
	if rec := get(t, testRoutes(s), "/readyz"); rec.Code != http.StatusOK {
		t.Errorf("readyz = %d %s", rec.Code, rec.Body)
	}
}

func TestReadyzWithoutDatabase(t *testing.T) {
	if rec := get(t, testRoutes(fakeDB{err: errors.New("connection refused")}), "/readyz"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("readyz = %d, want 503", rec.Code)
	}
}

func TestMetaIsServed(t *testing.T) {
	rec := get(t, testRoutes(fakeDB{}), "/api/v1/meta")
	var meta api.Meta
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, err)
	}
	if meta.Version != "1.0.0" || meta.Commit != "abc" {
		t.Errorf("meta = %+v", meta)
	}
}

func TestUnknownAPIPathsAreProblems(t *testing.T) {
	h := testRoutes(fakeDB{})
	for _, target := range []string{"/api/v1/nope", "/api/nope", "/api"} {
		rec := get(t, h, target)
		var p api.Problem
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("%s: %s: %v", target, rec.Body, err)
		}
		if rec.Code != http.StatusNotFound || p.Code != "not_found" || rec.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("%s: %d %+v", target, rec.Code, p)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/meta", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Content-Type") != "application/problem+json" {
		t.Errorf("DELETE /api/v1/meta = %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
}

// The console never answers for paths that belong to the server.
func TestReservedPathsAreNotTheConsole(t *testing.T) {
	h := testRoutes(fakeDB{})
	for _, target := range []string{"/mcp/hub", "/oauth/callback", "/catalog/abc/", "/healthz/x", "/readyz/x"} {
		rec := get(t, h, target)
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "<html") || strings.Contains(rec.Body.String(), "Quiver") {
			t.Errorf("%s: %d %q", target, rec.Code, rec.Body)
		}
	}
}

func TestPanicsAreAnsweredAndLogged(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	headers := securityHeaders{hsts: true}
	h := requestID(&ids.Sequence{})(recoverPanics(logger, headers, apiOr(api.WriteInternalError, plainError(500)))(
		headers.middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Handler", "leak")
			w.Header().Set("Set-Cookie", "session=partial")
			panic("secret detail")
		}))))
	rec := get(t, h, "/api/v1/boom")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret detail") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("X-Handler") != "" || rec.Header().Get("Set-Cookie") != "" {
		t.Errorf("handler headers survived the panic: %v", rec.Header())
	}
	if rec.Header().Get("X-Request-ID") == "" || rec.Header().Get("Content-Security-Policy") == "" ||
		rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("Strict-Transport-Security") != strictTransportSecurity {
		t.Errorf("server headers lost after the panic: %v", rec.Header())
	}
	if !strings.Contains(logs.String(), "secret detail") {
		t.Errorf("panic not logged: %s", logs.String())
	}
}

// A panic after the handler started its response logs the panic and aborts the connection instead of writing a
// second response into the first.
func TestPanicAfterWriteAborts(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	h := recoverPanics(logger, securityHeaders{}, plainError(500))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		panic("late detail")
	}))
	rec := httptest.NewRecorder()
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))
	}()
	if recovered != http.ErrAbortHandler { //nolint:errorlint // compared as net/http does
		t.Errorf("recovered %v, want http.ErrAbortHandler", recovered)
	}
	if rec.Code != http.StatusOK || rec.Body.String() != "partial" {
		t.Errorf("response = %d %q, want the handler's partial response", rec.Code, rec.Body)
	}
	if !strings.Contains(logs.String(), "late detail") {
		t.Errorf("panic not logged: %s", logs.String())
	}
}

// The write deadline middleware sets a deadline; a write after it fails.
func TestWriteDeadlineStopsLateWrites(t *testing.T) {
	errc := make(chan error, 1)
	srv := httptest.NewUnstartedServer(writeDeadline(50 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rc := http.NewResponseController(w)
		w.WriteHeader(http.StatusOK)
		_ = rc.Flush()
		time.Sleep(150 * time.Millisecond)
		_, err := w.Write([]byte("late"))
		if err == nil {
			err = rc.Flush()
		}
		errc <- err
	})))
	srv.Start()
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errc:
		if err == nil {
			t.Error("write after the deadline succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler didn't finish")
	}
	_ = resp.Body.Close()
}

// The write deadline is wired into routes(): with a short deadline, a handler that takes longer can't write its
// response.
func TestRoutesSetTheWriteDeadline(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	slow := funcDB(func(context.Context) error {
		time.Sleep(200 * time.Millisecond)
		return nil
	})
	h := routes(logger, slow, &ids.Sequence{}, nil, api.Deps{Logger: logger}, 50*time.Millisecond)
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/readyz")
	if err != nil {
		return // the connection was aborted because the response couldn't be written in time
	}
	body, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr == nil && resp.StatusCode == http.StatusOK && string(body) == "ok\n" {
		t.Fatalf("late write succeeded: is writeDeadline wired into routes()? %d %q", resp.StatusCode, body)
	}
}

// Shutdown waits at most a short time for emails still being sent and warns with only the count.
func TestShutdownMailWaitIsBoundedAndWarns(t *testing.T) {
	f := authtest.New(t)
	f.CreateAndSetUp("ann", "ann@example.com", true)
	f.Mailer.Block()
	t.Cleanup(f.Mailer.Unblock)
	if err := f.Auth.RequestMagicLink(context.Background(), "ann@example.com", auth.Client{}); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	start := time.Now()
	waitForMail(f.Auth, logger, 50*time.Millisecond)
	if d := time.Since(start); d < 40*time.Millisecond || d > 2*time.Second {
		t.Errorf("waitForMail took %v, want about 50ms", d)
	}
	if !strings.Contains(logs.String(), "emails still being sent") || !strings.Contains(logs.String(), "in_flight=1") {
		t.Errorf("no in-flight warning: %s", logs.String())
	}
	if strings.Contains(logs.String(), "ann@example.com") || strings.Contains(logs.String(), "token=") {
		t.Errorf("warning leaks the email or link: %s", logs.String())
	}
	f.Mailer.Unblock()
	if n := f.Auth.WaitTimeout(time.Second); n != 0 {
		t.Errorf("after unblocking, %d emails still in flight", n)
	}
}

// /readyz logs when readiness changes, not on every probe.
func TestReadyzLogsTransitionsOnly(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	down := true
	h := routes(logger, funcDB(func(context.Context) error {
		if down {
			return errors.New("database down")
		}
		return nil
	}), &ids.Sequence{}, nil, api.Deps{Logger: logger}, writeTimeout)

	for range 3 {
		if rec := get(t, h, "/readyz"); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("down /readyz = %d, want 503", rec.Code)
		}
	}
	if n := strings.Count(logs.String(), `msg="not ready"`); n != 1 {
		t.Errorf("%d failures logged, want 1: %s", n, logs.String())
	}

	logs.Reset()
	down = false
	for range 2 {
		if rec := get(t, h, "/readyz"); rec.Code != http.StatusOK {
			t.Fatalf("up /readyz = %d, want 200", rec.Code)
		}
	}
	if n := strings.Count(logs.String(), "msg=ready"); n != 1 || strings.Contains(logs.String(), "not ready") {
		t.Errorf("recovery not logged exactly once: %s", logs.String())
	}

	logs.Reset()
	down = true
	for range 2 {
		if rec := get(t, h, "/readyz"); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("down again /readyz = %d, want 503", rec.Code)
		}
	}
	if n := strings.Count(logs.String(), `msg="not ready"`); n != 1 {
		t.Errorf("%d failures logged after going down again, want 1: %s", n, logs.String())
	}
}

// The request log never contains query strings, which may carry tokens.
func TestRequestLogOmitsQueryStrings(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := requestID(&ids.Sequence{})(logRequests(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeText(w, http.StatusOK, "ok")
	})))
	req := httptest.NewRequest(http.MethodGet, "/healthz?token=SECRET-LEAKCHECK", nil)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if strings.Contains(logs.String(), "SECRET-LEAKCHECK") || strings.Contains(logs.String(), "token=") {
		t.Errorf("request log contains the query string: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "path=/healthz") {
		t.Errorf("request log lacks the path: %s", logs.String())
	}
}

var builtConsole = fstest.MapFS{
	"index.html":            {Data: []byte("<!doctype html><title>Quiver</title>")},
	".gitkeep":              {Data: []byte("")},
	"assets/index-abc1.js":  {Data: []byte("console.log(1)")},
	"assets/index-abc1.css": {Data: []byte("body{}")},
	"favicon.svg":           {Data: []byte("<svg/>")},
}

func TestSPA(t *testing.T) {
	h := spaHandler(builtConsole)
	tests := []struct {
		target, wantBody, wantCache string
		wantStatus                  int
	}{
		{"/", "<!doctype html><title>Quiver</title>", "no-cache", 200},
		{"/machines", "<!doctype html><title>Quiver</title>", "no-cache", 200},
		{"/skills/swiftui-specialist/versions", "<!doctype html><title>Quiver</title>", "no-cache", 200},
		{"/index.html", "<!doctype html><title>Quiver</title>", "no-cache", 200},
		{"/assets/index-abc1.js", "console.log(1)", "public, max-age=31536000, immutable", 200},
		{"/favicon.svg", "<svg/>", "no-cache", 200},
		{"/assets/missing.js", "404 page not found\n", "", 404},
		{"/assets/", "404 page not found\n", "", 404},
		{"/assets", "404 page not found\n", "", 404},
		{"/.gitkeep", "404 page not found\n", "", 404},
		{"/robots.txt", "404 page not found\n", "", 404},
	}
	for _, tt := range tests {
		rec := get(t, h, tt.target)
		if rec.Code != tt.wantStatus || rec.Body.String() != tt.wantBody || rec.Header().Get("Cache-Control") != tt.wantCache {
			t.Errorf("%s: %d %q cache %q", tt.target, rec.Code, rec.Body, rec.Header().Get("Cache-Control"))
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/machines", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d", rec.Code)
	}
}

func TestSPANotBuilt(t *testing.T) {
	rec := get(t, spaHandler(fstest.MapFS{".gitkeep": {}}), "/machines")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "not built") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// The routes fall back to the embedded console for client-side routes.
func TestRoutesFallBackToTheConsole(t *testing.T) {
	for _, target := range []string{"/machines", "/auth/sign-in", "/auth/confirm"} {
		rec := get(t, testRoutes(fakeDB{}), target)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s: %d %s", target, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
}

// Serve migrates, answers requests and stops cleanly when its context is cancelled.
func TestServeAndShutDown(t *testing.T) {
	dbURL := storetest.URL(t)
	key, err := config.ParseMasterKey("QkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkI=")
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	cfg := &config.Config{
		DatabaseURL:                dbURL,
		PublicURL:                  &url.URL{Scheme: "http", Host: "localhost:8080"},
		MasterKey:                  key,
		Dev:                        true, // magic links go to the log
		MasterKeyFile:              "/run/secrets/master.key",
		MasterKeyFileWorldReadable: true,
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, cfg, logger, ln) }()

	for _, path := range []string{"/healthz", "/readyz", "/api/v1/meta", "/machines"} {
		resp := getWithRetry(t, base+path)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s = %d %s", path, resp.StatusCode, body)
		}
	}

	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Serve didn't return after cancel")
	}
	for _, want := range []string{"development mode is on", "master key file is readable by other users"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("startup log lacks %q: %s", want, logs.String())
		}
	}
	if strings.Contains(logs.String(), "QkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkI=") {
		t.Errorf("startup log contains the master key: %s", logs.String())
	}
}

func TestServeNeedsAMasterKey(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	err = Serve(context.Background(), &config.Config{DatabaseURL: "postgres://unused"}, slog.New(slog.DiscardHandler), ln)
	if err == nil || !strings.Contains(err.Error(), "master key") {
		t.Errorf("err = %v", err)
	}
}

// getWithRetry waits for the server to finish migrating and start answering.
func getWithRetry(t *testing.T, target string) *http.Response {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			return resp
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET %s: %v", target, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Outside development, a server that can't send magic links refuses to start.
func TestServeNeedsMailOutsideDev(t *testing.T) {
	key, _ := config.ParseMasterKey("QkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkI=")
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	err = Serve(context.Background(), &config.Config{DatabaseURL: "postgres://unused", MasterKey: key}, slog.New(slog.DiscardHandler), ln)
	if err == nil || !strings.Contains(err.Error(), config.EnvOpenShipAPIKey) {
		t.Errorf("err = %v", err)
	}
}

// The console may load only its own scripts and styles; everything else in the policy is tighter.
func TestContentSecurityPolicy(t *testing.T) {
	csp := get(t, testRoutes(fakeDB{}), "/healthz").Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "script-src 'self'", "frame-ancestors 'none'", "img-src 'self' data:"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP allows inline code: %q", csp)
	}
}

// HSTS is sent on every response when the public URL is https outside development, and never otherwise. The
// routes are built as serve builds them, so this also checks the wiring.
func TestStrictTransportSecurity(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	https, _ := url.Parse("https://quiver.example.com")
	plain, _ := url.Parse("http://localhost:8080")
	cases := map[string]struct {
		publicURL *url.URL
		dev       bool
		want      string
	}{
		"https in production":      {https, false, "max-age=31536000"},
		"https in development":     {https, true, ""},
		"http in development":      {plain, true, ""},
		"http outside development": {plain, false, ""},
		"no public URL":            {nil, false, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := routes(logger, fakeDB{}, &ids.Sequence{}, nil, api.Deps{Logger: logger, PublicURL: tc.publicURL, Dev: tc.dev}, writeTimeout)
			for _, target := range []string{"/healthz", "/readyz", "/api/v1/meta", "/api/v1/nope", "/", "/skills"} {
				rec := get(t, h, target)
				values := rec.Header().Values("Strict-Transport-Security")
				if tc.want == "" && len(values) != 0 {
					t.Errorf("%s: Strict-Transport-Security %q, want none", target, values)
				}
				if tc.want != "" && (len(values) != 1 || values[0] != tc.want) {
					t.Errorf("%s (%d): Strict-Transport-Security %q, want %q", target, rec.Code, values, tc.want)
				}
			}
		})
	}
}

// A request forwarded from a private address without trusted proxies logs one warning, however many arrive.
func TestUntrustedForwardingWarnsOnce(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	send := func(h http.Handler, remote string) {
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.RemoteAddr, req.Header["X-Forwarded-For"] = remote, []string{"203.0.113.9"}
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	untrusted := routes(logger, fakeDB{}, &ids.Sequence{}, nil, api.Deps{Logger: logger}, writeTimeout)
	send(untrusted, "198.51.100.7:1000") // a public address: a client, not a proxy
	if strings.Contains(logs.String(), "QUIVER_TRUSTED_PROXIES") {
		t.Error("warned about a public address")
	}
	for range 3 {
		send(untrusted, "10.0.1.5:1000")
	}
	if n := strings.Count(logs.String(), "QUIVER_TRUSTED_PROXIES"); n != 1 {
		t.Errorf("%d warnings, want 1:\n%s", n, logs.String())
	}
	logs.Reset()
	trusted := routes(logger, fakeDB{}, &ids.Sequence{}, []netip.Prefix{netip.MustParsePrefix("10.0.1.0/24")}, api.Deps{Logger: logger}, writeTimeout)
	send(trusted, "10.0.1.5:1000")
	if strings.Contains(logs.String(), "QUIVER_TRUSTED_PROXIES") {
		t.Error("warned although proxies are trusted")
	}
}

// A server whose master key can't unwrap the stored user keys refuses to start.
func TestWrongMasterKeyIsRefused(t *testing.T) {
	st := storetest.New(t)
	right, _ := config.ParseMasterKey("QkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkI=")
	wrong, _ := config.ParseMasterKey("Q0NDQ0NDQ0NDQ0NDQ0NDQ0NDQ0NDQ0NDQ0NDQ0NDQ0M=")
	logger := slog.New(slog.DiscardHandler)
	cfg := &config.Config{PublicURL: &url.URL{Scheme: "https", Host: "quiver.example.com"}, MasterKey: right}
	svc, err := NewAuth(context.Background(), cfg, logger, st, nil)
	if err != nil {
		t.Fatal(err) // no user keys yet: any key is fine
	}
	if _, err := svc.CreateOwner(context.Background(), "ann", "ann@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewAuth(context.Background(), cfg, logger, st, nil); err != nil {
		t.Errorf("right key refused: %v", err)
	}
	cfg.MasterKey = wrong
	if _, err := NewAuth(context.Background(), cfg, logger, st, nil); !errors.Is(err, keyring.ErrWrongMasterKey) {
		t.Errorf("wrong key: %v", err)
	}
}

// Every account the server creates through NewAuth (admin create-owner and admin create-user) starts with the
// empty profile "main". NewAuth is the only path the admin commands and serve use, so this is the real wiring,
// with library.Service.CreateAccountProfile behind auth.Options.NewAccount.
func TestNewAuthGivesNewAccountsAMainProfile(t *testing.T) {
	st := storetest.New(t)
	key, _ := config.ParseMasterKey("QkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkI=")
	logger := slog.New(slog.DiscardHandler)
	cfg := &config.Config{PublicURL: &url.URL{Scheme: "https", Host: "quiver.example.com"}, MasterKey: key}
	svc, err := NewAuth(context.Background(), cfg, logger, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := svc.CreateOwner(context.Background(), "ann", "ann@example.com")
	if err != nil {
		t.Fatal(err)
	}
	member, err := svc.CreateMember(context.Background(), "bob", "bob@example.com")
	if err != nil {
		t.Fatal(err)
	}
	c := clock.NewFake(time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC))
	lib := library.New(st, events.NewRecorder(c), ids.V7{}, c)
	for _, user := range []auth.User{owner.User, member.User} {
		a := actor.Actor{Kind: actor.User, ID: user.ID, OwnerID: user.ID}
		p, err := lib.GetProfile(context.Background(), a, library.MainProfileSlug)
		if err != nil {
			t.Fatalf("%s: %v", user.Username, err)
		}
		if p.Slug != "main" || p.Name != library.MainProfileName || p.Revision != 1 || p.ParentSlug != nil ||
			strings.Join(p.Targets, ",") != "opencode,claude-code,codex,agents" {
			t.Errorf("%s's main profile = %+v", user.Username, p)
		}
		items, err := lib.GetProfileItems(context.Background(), a, library.MainProfileSlug)
		if err != nil || len(items.Items) != 0 || items.Revision != 1 {
			t.Errorf("%s's main items = %+v, %v", user.Username, items, err)
		}
	}
}
