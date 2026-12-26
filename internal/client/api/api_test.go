package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const fakeToken = "qv_dev_TESTONLYNOTAREALTOKEN"

func problem(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "title": http.StatusText(status), "code": code, "detail": detail})
}

func TestEnrollAndPoll(t *testing.T) {
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/enroll":
			if r.Header.Get("Authorization") != "" {
				t.Error("enroll sent an Authorization header")
			}
			var req EnrollRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.PublicKey == "" || req.Hostname == "" || req.Platform == "" || req.Profile != "work" {
				t.Errorf("enroll request = %+v", req)
			}
			_ = json.NewEncoder(w).Encode(EnrollResponse{DeviceCode: "dc", UserCode: "KXQM-4TRB", VerificationURI: "http://x/auth/device", Interval: 5})
		case "/api/v1/enroll/poll":
			polls++
			switch polls {
			case 1:
				w.WriteHeader(http.StatusPreconditionRequired)
			case 2:
				problem(w, http.StatusBadRequest, "slow_down", "")
			default:
				_ = json.NewEncoder(w).Encode(map[string]string{"machine_id": "m1", "token": fakeToken})
			}
		}
	}))
	defer srv.Close()
	c, err := New(srv.URL, "", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	er, err := c.Enroll(ctx, EnrollRequest{PublicKey: "pk", Platform: "darwin/arm64", Hostname: "h", Profile: "work"})
	if err != nil || er.UserCode != "KXQM-4TRB" {
		t.Fatalf("Enroll: %+v, %v", er, err)
	}
	r1, _ := c.Poll(ctx, er.DeviceCode)
	r2, _ := c.Poll(ctx, er.DeviceCode)
	r3, err := c.Poll(ctx, er.DeviceCode)
	if !r1.Pending || !r2.Pending || !r2.SlowDown || err != nil || r3.Token != fakeToken || r3.MachineID != "m1" {
		t.Fatalf("polls: %+v %+v %+v %v", r1, r2, r3, err)
	}
}

func TestPollEndStates(t *testing.T) {
	cases := map[string]struct {
		status int
		code   string
		want   error
	}{
		"expired by status": {http.StatusGone, "", ErrEnrollExpired},
		"expired by code":   {http.StatusBadRequest, "expired_token", ErrEnrollExpired},
		"denied":            {http.StatusForbidden, "access_denied", ErrEnrollDenied},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				problem(w, tc.status, tc.code, "")
			}))
			defer srv.Close()
			c, _ := New(srv.URL, "", srv.Client())
			if _, err := c.Poll(context.Background(), "dc"); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// A poll that collided with another change on the server (409 conflict_retry) just means: poll again.
func TestPollConflictRetryKeepsPolling(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusConflict, "conflict_retry", "")
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "", srv.Client())
	r, err := c.Poll(context.Background(), "dc")
	if err != nil || !r.Pending || r.SlowDown {
		t.Fatalf("poll = %+v, %v; want pending", r, err)
	}
	// Any other 409 still ends polling.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusConflict, "conflict", "")
	}))
	defer other.Close()
	c, _ = New(other.URL, "", other.Client())
	if _, err := c.Poll(context.Background(), "dc"); err == nil {
		t.Fatal("a plain 409 kept polling")
	}
}

func TestAccountName(t *testing.T) {
	for in, want := range map[Account]string{
		{}: "", {Username: "ann"}: "ann", {Username: "ann", DisplayName: "ann"}: "ann",
		{Username: "ann", DisplayName: "Ann Example"}: "Ann Example (ann)",
	} {
		if got := in.Name(); got != want {
			t.Errorf("%+v.Name() = %q, want %q", in, got, want)
		}
	}
}

func TestManifestETagAndAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fakeToken {
			problem(w, http.StatusUnauthorized, "unauthorized", "")
			return
		}
		switch r.URL.Path {
		case "/api/v1/machines/me/manifest":
			if r.Header.Get("If-None-Match") == `"7"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"7"`)
			_, _ = w.Write([]byte(`{"revision":7}`))
		case "/api/v1/blobs/abc":
			_, _ = w.Write([]byte("blob"))
		case "/api/v1/machines/me/report":
			var rep Report
			_ = json.NewDecoder(r.Body).Decode(&rep)
			if rep.AppliedRevision != 7 || rep.CLIVersion == "" {
				t.Errorf("report = %+v", rep)
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	c, _ := New(srv.URL, fakeToken, srv.Client())
	ctx := context.Background()
	m, err := c.Manifest(ctx, "")
	if err != nil || m.NotModified || m.ETag != `"7"` || string(m.Body) != `{"revision":7}` {
		t.Fatalf("Manifest: %+v, %v", m, err)
	}
	if ETagRevision(m.ETag) != 7 {
		t.Fatal("ETagRevision")
	}
	m, err = c.Manifest(ctx, `"7"`)
	if err != nil || !m.NotModified {
		t.Fatalf("Manifest with If-None-Match: %+v, %v", m, err)
	}
	if b, err := c.Blob(ctx, "abc"); err != nil || string(b) != "blob" {
		t.Fatalf("Blob: %q, %v", b, err)
	}
	if err := c.SendReport(ctx, Report{AppliedRevision: 7, CLIVersion: "dev"}); err != nil {
		t.Fatal(err)
	}

	bad, _ := New(srv.URL, "qv_dev_WRONG", srv.Client())
	_, err = bad.Manifest(ctx, "")
	if !errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrMachineRevoked) {
		t.Fatalf("wrong token: %v", err)
	}
}

func TestRevokedAndProblems(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/blobs/x" {
			problem(w, http.StatusNotFound, "not_found", "no such blob")
			return
		}
		problem(w, http.StatusUnauthorized, "machine_revoked", "This machine was revoked.")
	}))
	defer srv.Close()
	c, _ := New(srv.URL, fakeToken, srv.Client())
	_, err := c.Manifest(context.Background(), "")
	if !errors.Is(err, ErrMachineRevoked) {
		t.Fatalf("err = %v, want ErrMachineRevoked", err)
	}
	if strings.Contains(err.Error(), fakeToken) {
		t.Fatal("the error contains the token")
	}
	_, err = c.Blob(context.Background(), "x")
	var p *Problem
	if !errors.As(err, &p) || p.Code != "not_found" || p.Status != 404 || !strings.Contains(err.Error(), "no such blob") {
		t.Fatalf("problem: %v", err)
	}
}

func TestOffline(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c, _ := New(url, fakeToken, nil)
	_, err := c.Manifest(context.Background(), "")
	if !IsOffline(err) {
		t.Fatalf("err = %v, want offline", err)
	}
	if strings.Contains(err.Error(), fakeToken) {
		t.Fatal("the error contains the token")
	}
}

func TestParseServerURL(t *testing.T) {
	ok := []string{"https://quiver.example", "https://quiver.example/", "http://localhost:8080", "http://127.0.0.1:1", "http://[::1]:2"}
	bad := []string{"http://quiver.example", "ftp://x", "quiver.example", "https://u:p@x", "https://x/?a=1", ""}
	for _, s := range ok {
		if _, err := ParseServerURL(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range bad {
		if _, err := ParseServerURL(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var leaked []string
	plain := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		leaked = append(leaked, r.Header.Get("Authorization"))
	}))
	defer plain.Close()
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// https → http on the same host (127.0.0.1), different port.
		http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusFound)
	}))
	defer tls.Close()
	c, err := New(tls.URL, fakeToken, tls.Client())
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Manifest(context.Background(), "")
	var re *RedirectError
	if !errors.As(err, &re) || re.Status != http.StatusFound || IsOffline(err) {
		t.Fatalf("err = %v, want a RedirectError (not offline)", err)
	}
	if len(leaked) != 0 {
		t.Fatalf("followed the redirect and sent %v", leaked)
	}
	if strings.Contains(err.Error(), fakeToken) || !strings.Contains(err.Error(), "doesn't follow redirects") {
		t.Fatalf("error: %v", err)
	}
	// The caller's client isn't modified.
	if tls.Client().CheckRedirect != nil {
		t.Fatal("New changed the caller's http.Client")
	}
}

func TestBlobSizeLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, MaxBlobSize+1))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, fakeToken, srv.Client())
	if _, err := c.Blob(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v", err)
	}
}

func TestPollResultFlagsNotFromJSON(t *testing.T) {
	var r PollResult
	if err := json.Unmarshal([]byte(`{"Pending":true,"SlowDown":true,"machine_id":"m","token":"t"}`), &r); err != nil {
		t.Fatal(err)
	}
	if r.Pending || r.SlowDown {
		t.Fatal("Pending/SlowDown decoded from the body")
	}
}

// RevokeSelf is DELETE /api/v1/machines/me with the machine bearer: 204 → nil; 401 machine_revoked →
// ErrMachineRevoked; a closed server → offline; a 500 → an error that doesn't say revoked.
func TestRevokeSelf(t *testing.T) {
	ctx := context.Background()
	var gotMethod, gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotAuth = r.Method, r.URL.Path, r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	c, _ := New(srv.URL, fakeToken, srv.Client())
	if err := c.RevokeSelf(ctx); err != nil {
		t.Fatalf("RevokeSelf: %v", err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/api/v1/machines/me" || gotAuth != "Bearer "+fakeToken {
		t.Fatalf("request = %s %s (auth %q), want DELETE /api/v1/machines/me with the bearer", gotMethod, gotPath, gotAuth)
	}

	revoked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusUnauthorized, "machine_revoked", "This machine was revoked.")
	}))
	defer revoked.Close()
	c2, _ := New(revoked.URL, fakeToken, revoked.Client())
	err := c2.RevokeSelf(ctx)
	if !errors.Is(err, ErrMachineRevoked) {
		t.Fatalf("401 machine_revoked → %v, want ErrMachineRevoked", err)
	}
	if strings.Contains(err.Error(), fakeToken) {
		t.Fatal("the error contains the token")
	}

	// A closed server: offline (not revoked, not a problem).
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	c3, _ := New(closedURL, fakeToken, nil)
	err = c3.RevokeSelf(ctx)
	if !IsOffline(err) || errors.Is(err, ErrMachineRevoked) {
		t.Fatalf("closed server → %v, want offline and not revoked", err)
	}
	if strings.Contains(err.Error(), fakeToken) {
		t.Fatal("the offline error contains the token")
	}

	// A 500: an error, not revoked.
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusInternalServerError, "internal", "internal error")
	}))
	defer broken.Close()
	c4, _ := New(broken.URL, fakeToken, broken.Client())
	err = c4.RevokeSelf(ctx)
	var p *Problem
	if err == nil || !errors.As(err, &p) || p.Status != http.StatusInternalServerError || errors.Is(err, ErrMachineRevoked) {
		t.Fatalf("500 → %v, want the problem and not revoked", err)
	}
}
