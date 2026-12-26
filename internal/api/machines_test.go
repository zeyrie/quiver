package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/zeyrie/gokit/ids"
	"github.com/zeyrie/gokit/ratelimit"

	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/auth/authtest"
	"github.com/zeyrie/quiver/internal/content"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/domain/machines"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/manifest"
)

// machineEnv serves the whole API (sign-in, library, machines) with the real guard, as the server does.
type machineEnv struct {
	t   *testing.T
	f   *authtest.Fixture
	h   http.Handler
	lib *library.Service
	svc *machines.Service
	// secrets collects every device code, user code and token handed out, for the leak checks.
	secrets []string
	// bodies collects every answer the CLI side got.
	bodies []string
}

var roomyMachineLimits = LimitSettings{
	LinkPerIP:    roomyLimits.LinkPerIP,
	LinkPerEmail: roomyLimits.LinkPerEmail,
	CodePerIP:    roomyLimits.CodePerIP,
	EnrollPerIP:  ratelimit.Limit{Events: 1000, Per: time.Hour, Burst: 1000},
	PollPerIP:    ratelimit.Limit{Events: 1000, Per: time.Hour, Burst: 1000},
	ClaimPerIP:   ratelimit.Limit{Events: 1000, Per: time.Hour, Burst: 1000},
	ClaimPerUser: ratelimit.Limit{Events: 1000, Per: time.Hour, Burst: 1000},
}

func machineAPI(t *testing.T, limits LimitSettings) *machineEnv {
	t.Helper()
	f := authtest.New(t)
	l, err := NewLimits(limits, f.Clock)
	if err != nil {
		t.Fatal(err)
	}
	lib := library.New(f.Store, events.NewRecorder(f.Clock), ids.V7{}, f.Clock)
	svc, err := machines.New(machines.Options{Store: f.Store, Events: events.NewRecorder(f.Clock), IDs: ids.V7{}, Clock: f.Clock, Random: rand.Reader})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	New(router, Deps{Logger: f.Logger, Auth: f.Auth, PublicURL: authtest.PublicURL, Limits: l, Library: lib, Machines: svc})
	e := &machineEnv{t: t, f: f, h: router, lib: lib, svc: svc}
	t.Cleanup(e.checkNoLeaks)
	return e
}

// cli sends a request as the CLI does: no cookie, no browser headers, an optional bearer token.
func (e *machineEnv) cli(method, path, reqBody, token string, header ...string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, "https://quiver.example.com"+path, strings.NewReader(reqBody))
	if reqBody != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", "quiver/test")
	req.RemoteAddr = "198.51.100.7:4000"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	e.bodies = append(e.bodies, rec.Body.String())
	return rec
}

// signedIn sets up a user over HTTP and returns their browser and TOTP secret. Their session just passed TOTP,
// so step-up holds for 5 minutes.
func (e *machineEnv) signedIn(username, email string, owner bool) (*browser, string) {
	e.t.Helper()
	create := e.f.Auth.CreateMember
	if owner {
		create = e.f.Auth.CreateOwner
	}
	created, err := create(context.Background(), username, email)
	if err != nil {
		e.t.Fatal(err)
	}
	b := &browser{t: e.t, h: e.h}
	secret, _ := setUpOverHTTP(e.t, e.f, b, created)
	return b, secret
}

// stepUp enters a fresh TOTP code for b.
func (e *machineEnv) stepUp(b *browser, secret string) {
	e.t.Helper()
	e.f.NextStep()
	expect[StepUp](e.t, b.do("POST", "/auth/step-up", body(map[string]string{"code": e.f.Code(secret)})), 200)
}

// profile gives b's user a profile with one skill (two files) and one instruction fragment, and returns the
// skill's tree hash, a file hash and the fragment body hash.
func (e *machineEnv) profile(b *browser, slug string) (tree, file, instruction content.Hash) {
	e.t.Helper()
	files := []map[string]string{
		{"path": "SKILL.md", "content_base64": base64.StdEncoding.EncodeToString([]byte(skillMD(slug+"-skill", "for "+slug)))},
		{"path": "scripts/run.sh", "content_base64": base64.StdEncoding.EncodeToString([]byte("#!/bin/sh\necho " + slug + "\n")), "mode": "0755"},
	}
	sk := expect[struct {
		Skill struct {
			ID uuid.UUID `json:"id"`
		} `json:"skill"`
		Version struct {
			Tree string `json:"tree_sha256"`
		} `json:"version"`
	}](e.t, b.do("POST", "/skills", body(map[string]any{"slug": slug + "-skill", "files": files})), 201)
	fragBody := "Rules for " + slug + "."
	expect[struct{}](e.t, b.do("POST", "/instructions", body(map[string]any{"slug": slug + "-rules", "title": "Rules", "body": fragBody})), 201)
	frag := expect[struct {
		Instruction struct {
			ID uuid.UUID `json:"id"`
		} `json:"instruction"`
	}](e.t, b.do("GET", "/instructions/"+slug+"-rules", ""), 200)
	expect[struct{}](e.t, b.do("POST", "/profiles", body(map[string]any{"slug": slug, "name": slug})), 201)
	expect[struct{}](e.t, b.do("PUT", "/profiles/"+slug+"/items", body(map[string]any{
		"base_revision": 1,
		"items": []map[string]any{
			{"kind": "skill", "ref_id": sk.Skill.ID, "mode": "include"},
			{"kind": "instruction_fragment", "ref_id": frag.Instruction.ID, "mode": "include"},
		},
	})), 200)
	var err error
	if tree, err = content.ParsePrefixed(sk.Version.Tree); err != nil {
		e.t.Fatal(err)
	}
	return tree, content.HashBytes([]byte("#!/bin/sh\necho " + slug + "\n")), content.HashBytes([]byte(fragBody))
}

func newPublicKey(t *testing.T) string {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(key)
}

// enroll starts an enrollment as the CLI does.
func (e *machineEnv) enroll(profile string) EnrollStarted {
	e.t.Helper()
	started := expect[EnrollStarted](e.t, e.cli("POST", "/enroll", body(map[string]string{
		"public_key": newPublicKey(e.t), "platform": "darwin/arm64", "hostname": "test-mac", "label": "work laptop", "profile": profile,
	}), ""), 200)
	e.secrets = append(e.secrets, started.DeviceCode, started.UserCode, strings.ReplaceAll(started.UserCode, "-", ""))
	return started
}

func (e *machineEnv) poll(deviceCode string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.cli("POST", "/enroll/poll", body(map[string]string{"device_code": deviceCode}), "")
}

// wait is the CLI's poll interval.
func (e *machineEnv) wait() { e.f.Clock.Advance(machines.PollInterval + time.Second) }

// enrolled runs the whole flow for b on profile and returns the machine token.
func (e *machineEnv) enrolled(b *browser, profile string) MachineToken {
	e.t.Helper()
	started := e.enroll(profile)
	en := expect[enrollmentBody](e.t, b.do("POST", "/enrollments/claim", body(map[string]string{"user_code": started.UserCode})), 200).Enrollment
	expect[enrollmentBody](e.t, b.do("POST", "/enrollments/"+en.ID.String()+"/approve", body(map[string]string{"profile": profile})), 200)
	e.wait()
	tok := expect[MachineToken](e.t, e.poll(started.DeviceCode), 200)
	e.secrets = append(e.secrets, tok.Token)
	return tok
}

// checkNoLeaks fails the test if a device code, user code or machine token appears in the logs, in any event or
// in any answer other than the one that hands it out.
func (e *machineEnv) checkNoLeaks() {
	authtest.AssertNoLeak(e.t, "the log", e.f.Logs.String(), e.secrets...)
	rows, err := e.f.Store.Pool.Query(context.Background(), `SELECT data::text FROM events`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var all strings.Builder
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			e.t.Fatal(err)
		}
		all.WriteString(s)
	}
	authtest.AssertNoLeak(e.t, "the events", all.String(), e.secrets...)
	for _, b := range e.bodies {
		// Answers that hand a code or token out carry it once; no other answer carries any.
		if strings.Contains(b, `"device_code"`) || strings.Contains(b, `"token"`) || strings.Contains(b, `"user_code"`) {
			continue
		}
		authtest.AssertNoLeak(e.t, "an answer", b, e.secrets...)
	}
}

// JSON bodies of the answers.
type (
	enrollmentBody struct {
		Enrollment Enrollment `json:"enrollment"`
	}
	enrollmentsBody struct {
		Enrollments []Enrollment `json:"enrollments"`
	}
	machineBody struct {
		Machine MachineInfo `json:"machine"`
	}
	machinesBody struct {
		Machines []MachineInfo `json:"machines"`
	}
	itemsBody struct {
		Revision int64                 `json:"revision"`
		Items    []profileItemResponse `json:"items"`
	}
)

func eventCount(t *testing.T, f *authtest.Fixture, kind string) int {
	t.Helper()
	var n int
	if err := f.Store.Pool.QueryRow(context.Background(), `SELECT count(*) FROM events WHERE kind = $1`, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The whole device flow over HTTP: enroll → pending → claim → approve with step-up → the token once → the
// machine fetches its manifest with ETag and 304.
func TestDeviceFlowOverHTTP(t *testing.T) {
	e := machineAPI(t, roomyMachineLimits)
	b, secret := e.signedIn("ann", "ann@example.com", true)
	e.profile(b, "personal")

	started := e.enroll("personal")
	if started.ExpiresIn != 600 || started.Interval != 5 || len(started.UserCode) != 9 || started.UserCode[4] != '-' ||
		started.VerificationURI != "https://quiver.example.com/auth/device" ||
		started.VerificationURIComplete != "https://quiver.example.com/auth/device?code="+started.UserCode ||
		!strings.HasPrefix(e.bodies[len(e.bodies)-1], "{") {
		t.Fatalf("enroll answer = %+v", started)
	}
	e.wait()
	expectProblem(t, e.poll(started.DeviceCode), http.StatusPreconditionRequired, machines.CodeAuthorizationPending)

	// The person types the code (any case, without the dash) and sees what's asking.
	en := expect[enrollmentBody](t, b.do("POST", "/enrollments/claim",
		body(map[string]string{"user_code": strings.ToLower(strings.ReplaceAll(started.UserCode, "-", " "))})), 200).Enrollment
	if en.Status != "pending" || en.Hostname != "test-mac" || en.Platform != "darwin-arm64" || en.RequestedLabel != "work laptop" ||
		en.RequestedProfile != "personal" || en.IP == nil || *en.IP != "198.51.100.7" || len(en.Fingerprint) != 19 {
		t.Fatalf("claimed = %+v", en)
	}
	list := expect[enrollmentsBody](t, b.do("GET", "/enrollments", ""), 200).Enrollments
	if len(list) != 1 || list[0].ID != en.ID {
		t.Fatalf("pending list = %+v", list)
	}

	// Approval needs a TOTP code within 5 minutes.
	e.f.Clock.Advance(auth.StepUpWindow + time.Second)
	approve := body(map[string]string{"profile": "personal", "label": "ann-mbp"})
	expectProblem(t, b.do("POST", "/enrollments/"+en.ID.String()+"/approve", approve), http.StatusForbidden, auth.CodeStepUpRequired)
	// Still pending, and the CLI sees that (the 6 minutes waited also cover the poll interval).
	expectProblem(t, e.poll(started.DeviceCode), http.StatusPreconditionRequired, machines.CodeAuthorizationPending)
	e.stepUp(b, secret)
	approved := expect[enrollmentBody](t, b.do("POST", "/enrollments/"+en.ID.String()+"/approve", approve), 200).Enrollment
	if approved.Status != "approved" || approved.DecidedAt == nil {
		t.Fatalf("approved = %+v", approved)
	}
	// A second decision is refused.
	expectProblem(t, b.do("POST", "/enrollments/"+en.ID.String()+"/deny", ""), http.StatusConflict, "already_decided")

	// The next poll returns the token, once.
	e.wait()
	tok := expect[MachineToken](t, e.poll(started.DeviceCode), 200)
	e.secrets = append(e.secrets, tok.Token)
	if !machines.LooksLikeMachineToken(tok.Token) {
		t.Fatalf("token has the wrong shape (%d characters)", len(tok.Token))
	}
	e.wait()
	expectProblem(t, e.poll(started.DeviceCode), http.StatusBadRequest, machines.CodeInvalidGrant)
	// An unknown device code looks exactly the same.
	unknownCode := strings.Repeat("A", 52)
	expectProblem(t, e.poll(unknownCode), http.StatusBadRequest, machines.CodeInvalidGrant)

	// The machine knows itself and gets its manifest; the ETag is the revision.
	if tok.Account.Username != "ann" {
		t.Fatalf("poll account = %+v", tok.Account)
	}
	self := expect[struct {
		Machine MachineInfo    `json:"machine"`
		Account MachineAccount `json:"account"`
	}](t, e.cli("GET", "/machines/me", "", tok.Token), 200)
	if self.Account != tok.Account {
		t.Fatalf("me account = %+v", self.Account)
	}
	me := self.Machine
	if me.ID != tok.MachineID || me.Label != "ann-mbp" || me.Profile == nil || *me.Profile != "personal" || me.Status != "active" {
		t.Fatalf("me = %+v", me)
	}
	rec := e.cli("GET", "/machines/me/manifest", "", tok.Token)
	m := expect[manifest.Manifest](t, rec, 200)
	if m.Profile != "personal" || m.Revision != 2 || len(m.Skills) != 1 || rec.Header().Get("ETag") != `"2"` {
		t.Fatalf("manifest = %+v, ETag %q", m, rec.Header().Get("ETag"))
	}
	rec = e.cli("GET", "/machines/me/manifest", "", tok.Token, "If-None-Match", `"2"`)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 || rec.Header().Get("ETag") != `"2"` {
		t.Fatalf("conditional manifest = %d %q", rec.Code, rec.Body)
	}
	if rec := e.cli("GET", "/machines/me/manifest", "", tok.Token, "If-None-Match", `"1"`); rec.Code != 200 {
		t.Fatalf("stale ETag = %d", rec.Code)
	}

	// The console lists it.
	ms := expect[machinesBody](t, b.do("GET", "/machines", ""), 200).Machines
	if len(ms) != 1 || ms[0].ID != tok.MachineID || ms[0].Hostname != "test-mac" || ms[0].Fingerprint != en.Fingerprint {
		t.Fatalf("machines = %+v", ms)
	}
	for _, kind := range []string{machines.EventEnrollmentRequested, machines.EventEnrollmentClaimed, machines.EventEnrollmentApproved, machines.EventMachineEnrolled} {
		if n := eventCount(t, e.f, kind); n != 1 {
			t.Errorf("%d %s events, want 1", n, kind)
		}
	}
}

func TestEnrollPollSlowDownExpiryAndDeny(t *testing.T) {
	e := machineAPI(t, roomyMachineLimits)
	b, secret := e.signedIn("ann", "ann@example.com", true)
	e.profile(b, "personal")

	t.Run("slow down", func(t *testing.T) {
		started := e.enroll("")
		e.wait()
		expectProblem(t, e.poll(started.DeviceCode), 428, machines.CodeAuthorizationPending)
		rec := e.poll(started.DeviceCode) // at once: too fast
		expectProblem(t, rec, http.StatusTooManyRequests, machines.CodeSlowDown)
		if rec.Header().Get("Retry-After") != "10" {
			t.Errorf("Retry-After = %q, want 10", rec.Header().Get("Retry-After"))
		}
		e.f.Clock.Advance(6 * time.Second) // under the new 10 s interval: still too fast
		expectProblem(t, e.poll(started.DeviceCode), http.StatusTooManyRequests, machines.CodeSlowDown)
		e.f.Clock.Advance(16 * time.Second)
		expectProblem(t, e.poll(started.DeviceCode), 428, machines.CodeAuthorizationPending)
	})
	t.Run("expiry", func(t *testing.T) {
		started := e.enroll("")
		e.f.Clock.Advance(machines.EnrollmentLifetime)
		expectProblem(t, e.poll(started.DeviceCode), http.StatusGone, machines.CodeExpiredToken)
		expectProblem(t, e.poll(started.DeviceCode), http.StatusGone, machines.CodeExpiredToken)
		expectProblem(t, b.do("POST", "/enrollments/claim", body(map[string]string{"user_code": started.UserCode})), 404, "not_found")
		if n := eventCount(t, e.f, machines.EventEnrollmentExpired); n != 1 {
			t.Errorf("%d expired events, want 1", n)
		}
	})
	t.Run("claimed then expired", func(t *testing.T) {
		started := e.enroll("")
		en := expect[enrollmentBody](t, b.do("POST", "/enrollments/claim", body(map[string]string{"user_code": started.UserCode})), 200).Enrollment
		e.f.Clock.Advance(machines.EnrollmentLifetime)
		e.stepUp(b, secret)
		expectProblem(t, b.do("POST", "/enrollments/"+en.ID.String()+"/approve", body(map[string]string{"profile": "personal"})),
			http.StatusConflict, machines.CodeEnrollmentExpired)
		expectProblem(t, b.do("POST", "/enrollments/"+en.ID.String()+"/deny", ""), http.StatusConflict, machines.CodeEnrollmentExpired)
		if l := expect[enrollmentsBody](t, b.do("GET", "/enrollments", ""), 200).Enrollments; len(l) != 0 {
			t.Errorf("expired request still listed: %+v", l)
		}
	})
	t.Run("deny", func(t *testing.T) {
		started := e.enroll("")
		en := expect[enrollmentBody](t, b.do("POST", "/enrollments/claim", body(map[string]string{"user_code": started.UserCode})), 200).Enrollment
		denied := expect[enrollmentBody](t, b.do("POST", "/enrollments/"+en.ID.String()+"/deny", ""), 200).Enrollment
		if denied.Status != "denied" {
			t.Fatalf("denied = %+v", denied)
		}
		e.wait()
		expectProblem(t, e.poll(started.DeviceCode), http.StatusForbidden, machines.CodeAccessDenied)
	})
}

func TestApproveNeedsOneOfYourProfiles(t *testing.T) {
	e := machineAPI(t, roomyMachineLimits)
	ann, _ := e.signedIn("ann", "ann@example.com", true)
	bob, _ := e.signedIn("bob", "bob@example.com", false)
	e.profile(bob, "bobs")
	started := e.enroll("bobs")
	en := expect[enrollmentBody](t, ann.do("POST", "/enrollments/claim", body(map[string]string{"user_code": started.UserCode})), 200).Enrollment
	// Ann has no profiles; Bob's slug is unknown to her.
	expectProblem(t, ann.do("POST", "/enrollments/"+en.ID.String()+"/approve", body(map[string]string{"profile": "bobs"})), 422, "invalid")
	expectProblem(t, ann.do("POST", "/enrollments/"+en.ID.String()+"/approve", body(map[string]string{})), 422, "invalid")
}

func TestEnrollValidationAndRateLimits(t *testing.T) {
	limits := roomyMachineLimits
	limits.EnrollPerIP = ratelimit.Limit{Events: 3, Per: time.Hour, Burst: 3}
	e := machineAPI(t, limits)
	bad := []map[string]string{
		{"public_key": "not base64!", "platform": "darwin/arm64", "hostname": "h"},
		{"public_key": base64.StdEncoding.EncodeToString(make([]byte, 31)), "platform": "darwin/arm64", "hostname": "h"},
		{"public_key": base64.StdEncoding.EncodeToString(make([]byte, 32)), "platform": "darwin/arm64", "hostname": "h"},
	}
	for _, in := range bad {
		expectProblem(t, e.cli("POST", "/enroll", body(in), ""), 422, "invalid")
	}
	// The three bad requests used up the limit (they count too).
	rec := e.cli("POST", "/enroll", body(map[string]string{"public_key": newPublicKey(t), "platform": "linux/amd64", "hostname": "h"}), "")
	expectProblem(t, rec, http.StatusTooManyRequests, "rate_limited")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}

	e2 := machineAPI(t, roomyMachineLimits)
	for _, in := range []map[string]string{
		{"public_key": newPublicKey(t), "platform": "darwin arm64", "hostname": "h"},
		{"public_key": newPublicKey(t), "platform": "darwin/arm64", "hostname": ""},
		{"public_key": newPublicKey(t), "platform": "darwin/arm64", "hostname": "bad\x01host"},
		{"public_key": newPublicKey(t), "platform": "darwin/arm64", "hostname": "h", "profile": "Not A Slug"},
	} {
		expectProblem(t, e2.cli("POST", "/enroll", body(in), ""), 422, "invalid")
	}
	expectProblem(t, e2.poll("short"), http.StatusBadRequest, machines.CodeInvalidGrant)
}

// User codes are short, so entering them is rate-limited per user (and per network): guessing stops long before
// it could find one.
func TestClaimIsRateLimited(t *testing.T) {
	limits := roomyMachineLimits
	limits.ClaimPerUser = ratelimit.Limit{Events: 5, Per: 15 * time.Minute, Burst: 5}
	e := machineAPI(t, limits)
	b, _ := e.signedIn("ann", "ann@example.com", true)
	started := e.enroll("")
	for i := range 5 {
		expectProblem(t, b.do("POST", "/enrollments/claim", body(map[string]string{"user_code": fmt.Sprintf("BBBB-BBB%c", "CDFGH"[i])})), 404, "not_found")
	}
	// Even the right code is refused now.
	expectProblem(t, b.do("POST", "/enrollments/claim", body(map[string]string{"user_code": started.UserCode})), http.StatusTooManyRequests, "rate_limited")

	limits = roomyMachineLimits
	limits.ClaimPerIP = ratelimit.Limit{Events: 2, Per: 15 * time.Minute, Burst: 2}
	e2 := machineAPI(t, limits)
	ann, _ := e2.signedIn("ann", "ann@example.com", true)
	bob, _ := e2.signedIn("bob", "bob@example.com", false) // same network as Ann
	expectProblem(t, ann.do("POST", "/enrollments/claim", body(map[string]string{"user_code": "BBBB-BBBB"})), 404, "not_found")
	expectProblem(t, bob.do("POST", "/enrollments/claim", body(map[string]string{"user_code": "BBBB-BBBC"})), 404, "not_found")
	expectProblem(t, bob.do("POST", "/enrollments/claim", body(map[string]string{"user_code": "BBBB-BBBD"})), http.StatusTooManyRequests, "rate_limited")
}

// Users never see, decide or touch each other's enrollment requests or machines; everything is 404.
func TestMachineIsolation(t *testing.T) {
	e := machineAPI(t, roomyMachineLimits)
	ann, _ := e.signedIn("ann", "ann@example.com", true)
	bob, _ := e.signedIn("bob", "bob@example.com", false)
	e.profile(ann, "personal")
	e.profile(bob, "personal") // the same slug, Bob's own

	started := e.enroll("personal")
	en := expect[enrollmentBody](t, ann.do("POST", "/enrollments/claim", body(map[string]string{"user_code": started.UserCode})), 200).Enrollment
	expectProblem(t, bob.do("POST", "/enrollments/claim", body(map[string]string{"user_code": started.UserCode})), 404, "not_found")
	if l := expect[enrollmentsBody](t, bob.do("GET", "/enrollments", ""), 200).Enrollments; len(l) != 0 {
		t.Fatalf("bob sees %d enrollments", len(l))
	}
	id := en.ID.String()
	expectProblem(t, bob.do("GET", "/enrollments/"+id, ""), 404, "not_found")
	expectProblem(t, bob.do("POST", "/enrollments/"+id+"/approve", body(map[string]string{"profile": "personal"})), 404, "not_found")
	expectProblem(t, bob.do("POST", "/enrollments/"+id+"/deny", ""), 404, "not_found")

	expect[enrollmentBody](t, ann.do("POST", "/enrollments/"+id+"/approve", body(map[string]string{"profile": "personal"})), 200)
	e.wait()
	tok := expect[MachineToken](t, e.poll(started.DeviceCode), 200)
	e.secrets = append(e.secrets, tok.Token)
	mid := tok.MachineID.String()

	if l := expect[machinesBody](t, bob.do("GET", "/machines", ""), 200).Machines; len(l) != 0 {
		t.Fatalf("bob sees %d machines", len(l))
	}
	expectProblem(t, bob.do("GET", "/machines/"+mid, ""), 404, "not_found")
	expectProblem(t, bob.do("PATCH", "/machines/"+mid, body(map[string]string{"label": "mine"})), 404, "not_found")
	expectProblem(t, bob.do("POST", "/machines/"+mid+"/revoke", ""), 404, "not_found")
	// Ann's machine is on Ann's "personal", not Bob's.
	if m := expect[manifest.Manifest](t, e.cli("GET", "/machines/me/manifest", "", tok.Token), 200); len(m.Skills) != 1 || m.Skills[0].ID != "personal-skill" {
		t.Fatalf("manifest = %+v", m)
	}
	// Ann can't move it to a profile she doesn't have.
	expectProblem(t, ann.do("PATCH", "/machines/"+mid, body(map[string]string{"profile": "nope"})), 422, "invalid")
}

func TestMachineAuthentication(t *testing.T) {
	e := machineAPI(t, roomyMachineLimits)
	b, secret := e.signedIn("ann", "ann@example.com", true)
	e.profile(b, "personal")
	tok := e.enrolled(b, "personal")

	// Valid.
	expect[machineBody](t, e.cli("GET", "/machines/me", "", tok.Token), 200)
	// Not a machine token at all: 401 unauthorized (the CLI keeps its files). An unknown access token is 401
	// token_expired, never machine_revoked.
	for _, bad := range []string{"garbage", strings.ToLower(tok.Token), tok.Token + "A"} {
		expectProblem(t, e.cli("GET", "/machines/me", "", bad), 401, "unauthorized")
	}
	expectProblem(t, e.cli("GET", "/machines/me", "", "qv_pat_"+strings.Repeat("A", 52)), 401, machines.CodeTokenExpired)
	// Another scheme isn't a credential: a machine endpoint still needs a bearer token...
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("a:b"))
	expectProblem(t, e.cli("GET", "/machines/me", "", "", "Authorization", basic), 401, "unauthorized")
	expectProblem(t, e.cli("GET", "/machines/me", "", "", "Authorization", "Bearer"), 401, "unauthorized")
	// ...and a console request behind a proxy that adds Basic auth still works with its session cookie.
	if l := expect[machinesBody](t, b.do("GET", "/machines", "", "Authorization", basic), 200).Machines; len(l) != 1 {
		t.Fatalf("machines with a Basic header = %+v", l)
	}
	expect[enrollmentsBody](t, b.do("GET", "/enrollments", "", "Authorization", "basic "+base64.StdEncoding.EncodeToString([]byte("x:y"))), 200)
	// Without a session, Basic alone is the usual sign-in answer.
	expectProblem(t, e.cli("GET", "/machines", "", "", "Authorization", basic), 401, auth.CodeSignInRequired)
	// The Bearer scheme is case-insensitive.
	expect[machineBody](t, e.cli("GET", "/machines/me", "", "", "Authorization", "bearer "+tok.Token), 200)
	// Shaped like a machine token but unknown: the same answer as revoked.
	unknown := machines.TokenPrefix + strings.Repeat("B", 52)
	expectProblem(t, e.cli("GET", "/machines/me", "", unknown), 401, machines.CodeMachineRevoked)

	// Machines may only use machine endpoints.
	for _, r := range []struct{ method, path, body string }{
		{"GET", "/skills", ""}, {"GET", "/profiles", ""}, {"GET", "/profiles/personal/manifest", ""}, {"GET", "/machines", ""},
		{"GET", "/machines/" + tok.MachineID.String(), ""}, {"POST", "/profiles", body(map[string]string{"slug": "x", "name": "x"})},
		{"GET", "/me", ""}, {"GET", "/sessions", ""}, {"GET", "/enrollments", ""},
		{"PUT", "/blobs/" + strings.Repeat("ab", 32), "x"}, {"POST", "/machines/" + tok.MachineID.String() + "/revoke", ""},
	} {
		expectProblem(t, e.cli(r.method, r.path, r.body, tok.Token), 403, "forbidden")
	}
	// A session can't use machine endpoints.
	expectProblem(t, b.do("GET", "/machines/me", ""), 401, "unauthorized")
	expectProblem(t, b.do("GET", "/machines/me/manifest", ""), 401, "unauthorized")
	// With both, the bearer token decides: a machine token on a user endpoint is refused even with a cookie.
	expectProblem(t, b.do("GET", "/machines", "", "Authorization", "Bearer "+tok.Token), 403, "forbidden")
	// Cookie CSRF protection still holds for the console; bearer requests carry no browser headers.
	expectProblem(t, b.do("POST", "/enrollments/claim", body(map[string]string{"user_code": "BBBB-BBBB"}), "Sec-Fetch-Site", "cross-site"), 403, CodeCrossOrigin)
	if rec := e.cli("POST", "/machines/me/report", body(map[string]any{"applied_revision": 1, "cli_version": "dev", "doctor": map[string]any{}}), tok.Token); rec.Code != 204 {
		t.Fatalf("report = %d %s", rec.Code, rec.Body)
	}

	// Revoking needs step-up; afterwards the token is machine_revoked everywhere.
	e.f.Clock.Advance(auth.StepUpWindow + time.Second)
	expectProblem(t, b.do("POST", "/machines/"+tok.MachineID.String()+"/revoke", body(map[string]string{"reason": "lost"})), 403, auth.CodeStepUpRequired)
	expect[machineBody](t, e.cli("GET", "/machines/me", "", tok.Token), 200)
	e.stepUp(b, secret)
	revoked := expect[machineBody](t, b.do("POST", "/machines/"+tok.MachineID.String()+"/revoke", body(map[string]string{"reason": "lost"})), 200).Machine
	if revoked.Status != "revoked" || revoked.RevokeReason == nil || *revoked.RevokeReason != "user" || revoked.RevokeNote != "lost" || revoked.RevokedAt == nil {
		t.Fatalf("revoked = %+v", revoked)
	}
	// Twice changes nothing.
	expect[machineBody](t, b.do("POST", "/machines/"+tok.MachineID.String()+"/revoke", ""), 200)
	if n := eventCount(t, e.f, machines.EventMachineRevoked); n != 1 {
		t.Errorf("%d revoked events, want 1", n)
	}
	for _, r := range []struct{ method, path string }{
		{"GET", "/machines/me"}, {"GET", "/machines/me/manifest"}, {"POST", "/machines/me/report"}, {"GET", "/blobs/" + strings.Repeat("ab", 32)}, {"GET", "/skills"},
	} {
		expectProblem(t, e.cli(r.method, r.path, "", tok.Token), 401, machines.CodeMachineRevoked)
	}
}

// A machine revokes itself (DELETE /machines/me, quiver unenroll): 204 and empty body, its token stops working
// at once (401 machine_revoked everywhere), the console shows it revoked with reason unenrolled, only a
// machine token may call it, and another machine's token revokes only itself.
func TestMachineRevokesItself(t *testing.T) {
	e := machineAPI(t, roomyMachineLimits)
	b, secret := e.signedIn("ann", "ann@example.com", true)
	e.profile(b, "personal")
	tok := e.enrolled(b, "personal")
	other := e.enrolled(b, "personal")

	// Only a signed-in user's browser session can't use it: a machine endpoint needs a bearer token.
	expectProblem(t, b.do("DELETE", "/machines/me", ""), 401, "unauthorized")
	// An import grant's token (qv_pat_) is refused before the handler: machines-vs-tokens are checked by access.
	_, grantTok := e.grantToken(b, secret, tok.Token, "imported")
	expectProblem(t, e.cli("DELETE", "/machines/me", "", grantTok), 403, "forbidden")
	if n := eventCount(t, e.f, machines.EventMachineRevoked); n != 0 {
		t.Fatalf("%d machine.revoked events after refused self-revokes, want 0", n)
	}

	// The machine revokes itself: 204 with an empty body.
	rec := e.cli("DELETE", "/machines/me", "", tok.Token)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("DELETE /machines/me = %d %q, want 204 with an empty body", rec.Code, rec.Body.String())
	}
	// Its token is machine_revoked from now on, on every machine endpoint and on a second DELETE.
	expectProblem(t, e.cli("GET", "/machines/me", "", tok.Token), 401, machines.CodeMachineRevoked)
	expectProblem(t, e.cli("DELETE", "/machines/me", "", tok.Token), 401, machines.CodeMachineRevoked)
	// The console sees it revoked, with reason unenrolled and no note.
	machinesNow := expect[machinesBody](t, b.do("GET", "/machines", ""), 200).Machines
	byID := map[uuid.UUID]MachineInfo{}
	for _, m := range machinesNow {
		byID[m.ID] = m
	}
	revoked := byID[tok.MachineID]
	if revoked.Status != "revoked" || revoked.RevokeReason == nil || *revoked.RevokeReason != machines.ReasonUnenrolled ||
		revoked.RevokeNote != "" || revoked.RevokedAt == nil {
		t.Fatalf("self-revoked machine = %+v, want status revoked, revoke_reason unenrolled, no note, revoked_at set", revoked)
	}
	// The event: one machine.revoked, reason unenrolled, with the machine as its actor.
	if n := eventCount(t, e.f, machines.EventMachineRevoked); n != 1 {
		t.Errorf("%d machine.revoked events, want 1", n)
	}
	var actorType, reason string
	if err := e.f.Store.Pool.QueryRow(context.Background(),
		`SELECT actor_type, data->>'reason' FROM events WHERE kind = $1 AND subject_id = $2`, machines.EventMachineRevoked, tok.MachineID).
		Scan(&actorType, &reason); err != nil {
		t.Fatal(err)
	}
	if actorType != "machine" || reason != machines.ReasonUnenrolled {
		t.Errorf("machine.revoked event = actor %q, reason %q; want machine, unenrolled", actorType, reason)
	}

	// The other machine is untouched, and its own self-revoke touches only itself.
	if m := byID[other.MachineID]; m.Status != "active" {
		t.Fatalf("the other machine = %+v, want active", m)
	}
	if rec := e.cli("DELETE", "/machines/me", "", other.Token); rec.Code != http.StatusNoContent {
		t.Fatalf("other machine's DELETE /machines/me = %d %s", rec.Code, rec.Body)
	}
	expectProblem(t, e.cli("GET", "/machines/me", "", other.Token), 401, machines.CodeMachineRevoked)
	if n := eventCount(t, e.f, machines.EventMachineRevoked); n != 2 {
		t.Errorf("%d machine.revoked events after both self-revokes, want 2", n)
	}
}

// A machine fetches only blobs its manifest reaches. Anything else, its owner's or another user's, is the same
// 404, also for conditional requests.
func TestMachineBlobReachability(t *testing.T) {
	e := machineAPI(t, roomyMachineLimits)
	ann, _ := e.signedIn("ann", "ann@example.com", true)
	bob, _ := e.signedIn("bob", "bob@example.com", false)
	tree, file, instruction := e.profile(ann, "personal")
	_, bobFile, _ := e.profile(bob, "bobs")
	tok := e.enrolled(ann, "personal")

	// Ann has a blob that no profile uses.
	loose := []byte("not in any manifest")
	looseHash := content.HashBytes(loose)
	if rec := ann.do("PUT", "/blobs/"+looseHash.String(), string(loose), "Content-Type", "application/octet-stream"); rec.Code != 204 {
		t.Fatalf("put = %d %s", rec.Code, rec.Body)
	}
	for _, h := range []content.Hash{tree, file, instruction} {
		rec := e.cli("GET", "/blobs/"+h.String(), "", tok.Token)
		if rec.Code != 200 || content.HashBytes(rec.Body.Bytes()) != h {
			t.Fatalf("reachable blob %s = %d", h, rec.Code)
		}
		if rec := e.cli("GET", "/blobs/"+h.String(), "", tok.Token, "If-None-Match", `"`+h.String()+`"`); rec.Code != 304 {
			t.Fatalf("conditional reachable blob = %d", rec.Code)
		}
	}
	problemOf := func(rec *httptest.ResponseRecorder) string {
		p := expect[Problem](t, rec, 404)
		p.RequestID = ""
		b, _ := json.Marshal(p)
		return string(b)
	}
	unreachable := problemOf(e.cli("GET", "/blobs/"+looseHash.String(), "", tok.Token))
	otherUsers := problemOf(e.cli("GET", "/blobs/"+bobFile.String(), "", tok.Token))
	missing := problemOf(e.cli("GET", "/blobs/"+strings.Repeat("cd", 32), "", tok.Token))
	conditional := problemOf(e.cli("GET", "/blobs/"+looseHash.String(), "", tok.Token, "If-None-Match", "*"))
	if unreachable != otherUsers || unreachable != missing || unreachable != conditional || !strings.Contains(unreachable, `"not_found"`) {
		t.Fatalf("404s differ: %+v / %+v / %+v / %+v", unreachable, otherUsers, missing, conditional)
	}
	// Ann herself still gets her loose blob.
	if rec := ann.do("GET", "/blobs/"+looseHash.String(), ""); rec.Code != 200 {
		t.Fatalf("owner get = %d", rec.Code)
	}

	// When the profile stops including the skill, its files stop being reachable (the revision moved).
	items := expect[itemsBody](t, ann.do("GET", "/profiles/personal/items", ""), 200)
	var keep []map[string]any
	for _, it := range items.Items {
		if it.Kind == "instruction_fragment" {
			keep = append(keep, map[string]any{"kind": it.Kind, "ref_id": it.RefID, "mode": it.Mode})
		}
	}
	expect[struct{}](t, ann.do("PUT", "/profiles/personal/items", body(map[string]any{"base_revision": items.Revision, "items": keep})), 200)
	expectProblem(t, e.cli("GET", "/blobs/"+file.String(), "", tok.Token), 404, "not_found")
	expectProblem(t, e.cli("GET", "/blobs/"+tree.String(), "", tok.Token), 404, "not_found")
	if rec := e.cli("GET", "/blobs/"+instruction.String(), "", tok.Token); rec.Code != 200 {
		t.Fatalf("instruction after change = %d", rec.Code)
	}
}

func TestMachineReport(t *testing.T) {
	e := machineAPI(t, roomyMachineLimits)
	b, _ := e.signedIn("ann", "ann@example.com", true)
	e.profile(b, "personal")
	tok := e.enrolled(b, "personal")

	item := map[string]string{"target": "claude-code", "kind": "file", "path": "~/.claude/CLAUDE.md", "message": "edited \x1b[31mlocally\u202e\nsee diff"}
	rep := map[string]any{
		"applied_revision": 2, "cli_version": "1.2.3",
		"doctor":       map[string]any{"drift": []any{item}, "conflicts": nil, "skipped": []any{}, "errors": nil},
		"local_skills": []string{"mine"},
	}
	if rec := e.cli("POST", "/machines/me/report", body(rep), tok.Token); rec.Code != 204 {
		t.Fatalf("report = %d %s", rec.Code, rec.Body)
	}
	m := expect[machineBody](t, b.do("GET", "/machines/"+tok.MachineID.String(), ""), 200).Machine
	if m.LastAppliedRevision == nil || *m.LastAppliedRevision != 2 || m.CLIVersion != "1.2.3" || m.LastReportAt == nil ||
		m.Doctor == nil || len(m.Doctor.Drift) != 1 || m.Doctor.Drift[0].Path != "~/.claude/CLAUDE.md" || len(m.LocalSkills) != 1 ||
		m.Doctor.Drift[0].Message != "edited [31mlocally\nsee diff" {
		t.Fatalf("machine after report = %+v", m)
	}
	var data string
	if err := e.f.Store.Pool.QueryRow(context.Background(), `SELECT data::text FROM events WHERE kind = $1`, machines.EventMachineReported).Scan(&data); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(data, "CLAUDE.md") || !strings.Contains(data, `"drift": 1`) {
		t.Errorf("report event holds more than counts: %s", data)
	}
	// The plain-text secret count is optional: absent leaves it null.
	if m.Doctor.PlainTextSecrets != nil {
		t.Errorf("doctor.plain_text_secrets = %d, want null when absent", *m.Doctor.PlainTextSecrets)
	}

	// A count round-trips to GET /machines/{id}, also when it is zero.
	for _, n := range []int{2, 0} {
		rep := map[string]any{
			"applied_revision": 2, "cli_version": "1.2.3",
			"doctor": map[string]any{"drift": []any{item}, "plain_text_secrets": n},
		}
		if rec := e.cli("POST", "/machines/me/report", body(rep), tok.Token); rec.Code != 204 {
			t.Fatalf("report with plain_text_secrets %d = %d %s", n, rec.Code, rec.Body)
		}
		m = expect[machineBody](t, b.do("GET", "/machines/"+tok.MachineID.String(), ""), 200).Machine
		if m.Doctor == nil || m.Doctor.PlainTextSecrets == nil || *m.Doctor.PlainTextSecrets != n {
			t.Fatalf("doctor.plain_text_secrets after reporting %d = %+v", n, m.Doctor)
		}
	}
	if err := e.f.Store.Pool.QueryRow(context.Background(), `SELECT data::text FROM events WHERE kind = $1 ORDER BY id DESC LIMIT 1`, machines.EventMachineReported).Scan(&data); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(data, `"plain_text_secrets": 0`) {
		t.Errorf("report event payload = %s, want the plain_text_secrets count", data)
	}

	// Bounds.
	expectProblem(t, e.cli("POST", "/machines/me/report", body(map[string]any{"applied_revision": 1, "cli_version": "x", "doctor": map[string]any{"plain_text_secrets": -1}}), tok.Token), 422, "invalid")
	expectProblem(t, e.cli("POST", "/machines/me/report", body(map[string]any{"applied_revision": 1, "cli_version": "x", "doctor": map[string]any{"plain_text_secrets": 1000001}}), tok.Token), 422, "invalid")
	many := make([]any, machines.MaxReportItems+1)
	for i := range many {
		many[i] = item
	}
	expectProblem(t, e.cli("POST", "/machines/me/report", body(map[string]any{"applied_revision": 1, "cli_version": "x", "doctor": map[string]any{"errors": many}}), tok.Token), 422, "invalid")
	expectProblem(t, e.cli("POST", "/machines/me/report", body(map[string]any{"applied_revision": -1, "cli_version": "x", "doctor": map[string]any{}}), tok.Token), 422, "invalid")
	long := map[string]string{"target": "t", "kind": "k", "path": strings.Repeat("p", 2000)}
	expectProblem(t, e.cli("POST", "/machines/me/report", body(map[string]any{"applied_revision": 1, "cli_version": "x", "doctor": map[string]any{"drift": []any{long}}}), tok.Token), 422, "invalid")
	huge := `{"applied_revision":1,"cli_version":"` + strings.Repeat("x", maxReportBodyBytes) + `"}`
	if rec := e.cli("POST", "/machines/me/report", huge, tok.Token); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("huge report = %d", rec.Code)
	}
}

func TestMachineRenameMoveAndProfileInUse(t *testing.T) {
	e := machineAPI(t, roomyMachineLimits)
	b, secret := e.signedIn("ann", "ann@example.com", true)
	personalTree, personalFile, personalRules := e.profile(b, "personal")
	workTree, workFile, workRules := e.profile(b, "work")
	tok := e.enrolled(b, "personal")
	mid := tok.MachineID.String()
	blobStatus := func(h content.Hash) int { return e.cli("GET", "/blobs/"+h.String(), "", tok.Token).Code }
	for _, h := range []content.Hash{personalTree, personalFile, personalRules} {
		if c := blobStatus(h); c != 200 {
			t.Fatalf("personal blob before the move = %d", c)
		}
	}
	for _, h := range []content.Hash{workTree, workFile, workRules} {
		if c := blobStatus(h); c != 404 {
			t.Fatalf("work blob before the move = %d", c)
		}
	}

	renamed := expect[machineBody](t, b.do("PATCH", "/machines/"+mid, body(map[string]string{"label": "renamed"})), 200).Machine
	if renamed.Label != "renamed" {
		t.Fatalf("renamed = %+v", renamed)
	}
	expectProblem(t, b.do("PATCH", "/machines/"+mid, body(map[string]string{"label": ""})), 422, "invalid")
	moved := expect[machineBody](t, b.do("PATCH", "/machines/"+mid, body(map[string]string{"profile": "work"})), 200).Machine
	if moved.Profile == nil || *moved.Profile != "work" {
		t.Fatalf("moved = %+v", moved)
	}
	if m := expect[manifest.Manifest](t, e.cli("GET", "/machines/me/manifest", "", tok.Token), 200); m.Profile != "work" {
		t.Fatalf("manifest after move = %+v", m)
	}
	// Blob access follows the profile: the old one's blobs are gone, the new one's reachable.
	for _, h := range []content.Hash{personalTree, personalFile, personalRules} {
		if c := blobStatus(h); c != 404 {
			t.Errorf("personal blob after the move = %d", c)
		}
	}
	for _, h := range []content.Hash{workTree, workFile, workRules} {
		if c := blobStatus(h); c != 200 {
			t.Errorf("work blob after the move = %d", c)
		}
	}
	if eventCount(t, e.f, machines.EventMachineRenamed) != 1 || eventCount(t, e.f, machines.EventMachineProfile) != 1 {
		t.Error("rename and move events missing")
	}
	// A profile machines are on can't be deleted; the other one can.
	expectProblem(t, b.do("DELETE", "/profiles/work", ""), 409, machines.CodeProfileInUse)
	if rec := b.do("DELETE", "/profiles/personal", ""); rec.Code != 204 {
		t.Fatalf("delete unused profile = %d %s", rec.Code, rec.Body)
	}
	e.stepUp(b, secret)
	expect[machineBody](t, b.do("POST", "/machines/"+mid+"/revoke", ""), 200)
	if rec := b.do("DELETE", "/profiles/work", ""); rec.Code != 204 {
		t.Fatalf("delete after revoke = %d %s", rec.Code, rec.Body)
	}
	m := expect[machineBody](t, b.do("GET", "/machines/"+mid, ""), 200).Machine
	if m.Profile != nil || m.Status != "revoked" {
		t.Fatalf("revoked machine after its profile went = %+v", m)
	}
	expectProblem(t, b.do("PATCH", "/machines/"+mid, body(map[string]string{"profile": "work"})), 422, "invalid")
}

// The OpenAPI document declares who may call each machine operation.
func TestMachineOperationsDeclareAccess(t *testing.T) {
	hapi := New(chi.NewRouter(), Deps{})
	want := map[string]Access{
		"enroll": AccessPublic, "enroll-poll": AccessPublic, "claim-enrollment": AccessUser, "list-enrollments": AccessUser,
		"get-enrollment": AccessUser, "approve-enrollment": AccessUser, "deny-enrollment": AccessUser, "list-machines": AccessUser,
		"get-machine": AccessUser, "update-machine": AccessUserOrToken, "revoke-machine": AccessUser, "get-machine-self": AccessMachine,
		"get-machine-manifest": AccessMachine, "report-machine-sync": AccessMachine, "revoke-machine-self": AccessMachine, "get-blob": AccessUserOrMachine,
	}
	for _, item := range hapi.OpenAPI().Paths {
		for _, op := range []*huma.Operation{item.Get, item.Post, item.Put, item.Patch, item.Delete} {
			if op == nil {
				continue
			}
			if a, ok := want[op.OperationID]; ok {
				if accessOf(op) != a {
					t.Errorf("%s: access %q, want %q", op.OperationID, accessOf(op), a)
				}
				delete(want, op.OperationID)
			}
		}
	}
	if len(want) > 0 {
		t.Errorf("operations not found: %v", want)
	}
	raw, _ := json.Marshal(hapi.OpenAPI().Components.SecuritySchemes)
	if !strings.Contains(string(raw), `"bearer"`) {
		t.Errorf("no bearer security scheme: %s", raw)
	}
}
