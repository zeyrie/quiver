package main

// This test runs the real command tree against the real server API (internal/api with the real guard, domain
// services and a fresh test database). It is a test-only dependency: the quiver binary itself never imports server
// packages (AGENTS.md: the CLI talks to the server only through the public API).

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zeyrie/gokit/ids"

	"github.com/zeyrie/quiver/internal/api"
	"github.com/zeyrie/quiver/internal/auth/authtest"
	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/keychain"
	"github.com/zeyrie/quiver/internal/client/paths"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/domain/machines"
	"github.com/zeyrie/quiver/internal/events"
)

// realServer is the API on an httptest server, plus a signed-in console session to approve with.
type realServer struct {
	t       *testing.T
	f       *authtest.Fixture
	srv     *httptest.Server
	handler http.Handler
	session string // the console's session token (cookie value)
}

func newRealServer(t *testing.T) *realServer {
	t.Helper()
	f := authtest.New(t)
	rs := &realServer{t: t, f: f}
	rs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { rs.handler.ServeHTTP(w, r) }))
	t.Cleanup(rs.srv.Close)
	public, err := url.Parse(rs.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	lib := library.New(f.Store, events.NewRecorder(f.Clock), ids.V7{}, f.Clock)
	svc, err := machines.New(machines.Options{Store: f.Store, Events: events.NewRecorder(f.Clock), IDs: ids.V7{}, Clock: f.Clock, Random: rand.Reader})
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Route(api.Prefix, func(r chi.Router) {
		api.New(r, api.Deps{Logger: f.Logger, Auth: f.Auth, PublicURL: public, Dev: true, Library: lib, Machines: svc})
	})
	rs.handler = r
	// The owner finished setup in this session just now, so step-up holds for 5 minutes.
	rs.session = f.CreateAndSetUp("ann", "ann@example.com", true).Session.Token
	return rs
}

// console sends a request as the signed-in browser on the server's origin.
func (rs *realServer) console(method, path string, body any) []byte {
	rs.t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, rs.srv.URL+api.Prefix+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(&http.Cookie{Name: api.SessionCookieName, Value: rs.session}) // plain http: no __Host- prefix
	rec := httptest.NewRecorder()
	rs.handler.ServeHTTP(rec, req)
	if rec.Code/100 != 2 {
		rs.t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body)
	}
	return rec.Body.Bytes()
}

// profile builds the owner's "personal" profile: one skill with two files and one instruction fragment.
func (rs *realServer) profile() {
	rs.t.Helper()
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	var sk struct {
		Skill struct {
			ID string `json:"id"`
		} `json:"skill"`
	}
	_ = json.Unmarshal(rs.console("POST", "/skills", map[string]any{"slug": "demo", "files": []map[string]string{
		{"path": "SKILL.md", "content_base64": b64("---\nname: demo\ndescription: A demo skill\n---\n# Demo\n")},
		{"path": "scripts/run.sh", "content_base64": b64("#!/bin/sh\necho hi\n"), "mode": "0755"},
	}}), &sk)
	rs.console("POST", "/instructions", map[string]any{"slug": "rules", "title": "Rules", "body": "Be kind."})
	var frag struct {
		Instruction struct {
			ID string `json:"id"`
		} `json:"instruction"`
	}
	_ = json.Unmarshal(rs.console("GET", "/instructions/rules", nil), &frag)
	rs.console("POST", "/profiles", map[string]any{"slug": "personal", "name": "Personal"})
	rs.console("PUT", "/profiles/personal/items", map[string]any{"base_revision": 1, "items": []map[string]any{
		{"kind": "skill", "ref_id": sk.Skill.ID, "mode": "include"},
		{"kind": "instruction_fragment", "ref_id": frag.Instruction.ID, "mode": "include"},
	}})
}

var userCodeInOutput = regexp.MustCompile(`code ([B-Z]{4}-[B-Z]{4})`)

// TestEnrollAndSyncAgainstRealServer: quiver enroll → approve in the console (claim + step-up approval) →
// quiver sync --dry-run shows the plan from a real profile → sync applies it and reports → revoke → the CLI
// wipes its credentials.
func TestEnrollAndSyncAgainstRealServer(t *testing.T) {
	rs := newRealServer(t)
	rs.profile()
	sb := clienttest.New(t)
	kc := keychain.NewMemory()
	var outputs strings.Builder
	var out, errb bytes.Buffer
	approved := false
	run := func(args ...string) (string, int) {
		t.Helper()
		out.Reset()
		errb.Reset()
		a := &app{
			getenv:      sb.Getenv,
			stdout:      &out,
			stderr:      &errb,
			stdin:       strings.NewReader(""),
			isTTY:       func() bool { return false },
			keychain:    func(paths.Paths) (keychain.Store, error) { return kc, nil },
			httpClient:  rs.srv.Client(),
			openBrowser: func(context.Context, string) error { t.Error("opened a browser without a terminal"); return nil },
			hostname:    func() (string, error) { return "test-mac", nil },
			lookPath:    func(string) (string, error) { return "", exec.ErrNotFound },
			// Each wait between polls moves the server's clock; the first one approves in the console, using the
			// code the CLI printed.
			wait: func(_ context.Context, d time.Duration) error {
				rs.f.Clock.Advance(d)
				if approved {
					return nil
				}
				m := userCodeInOutput.FindStringSubmatch(out.String())
				if m == nil {
					t.Fatalf("no user code in the enroll output: %s", out.String())
				}
				var claimed struct {
					Enrollment struct {
						ID       string `json:"id"`
						Hostname string `json:"hostname"`
						Platform string `json:"platform"`
					} `json:"enrollment"`
				}
				_ = json.Unmarshal(rs.console("POST", "/enrollments/claim", map[string]string{"user_code": m[1]}), &claimed)
				if claimed.Enrollment.Hostname != "test-mac" || !strings.Contains(claimed.Enrollment.Platform, "-") {
					t.Fatalf("claimed = %+v", claimed)
				}
				rs.console("POST", "/enrollments/"+claimed.Enrollment.ID+"/approve", map[string]string{"profile": "personal"})
				approved = true
				return nil
			},
		}
		code := a.execute(context.Background(), args)
		t.Logf("$ quiver %s  (exit %d)\n%s%s", strings.Join(args, " "), code, out.String(), errb.String())
		outputs.WriteString(out.String() + errb.String())
		return out.String() + errb.String(), code
	}

	o, code := run("enroll", rs.srv.URL, "--label", "test", "--profile", "personal")
	if code != 0 || !strings.Contains(o, "Approved. This machine is enrolled as") || !strings.Contains(o, "Enrolled into ann's account on "+rs.srv.URL+".") {
		t.Fatalf("enroll: exit %d: %s", code, o)
	}
	token, err := kc.Get(keychain.AccountMachineToken)
	if err != nil || !machines.LooksLikeMachineToken(string(token)) {
		t.Fatalf("machine token not in the keychain: %v", err)
	}
	cfg, err := os.ReadFile(sb.Paths.ConfigFile())
	if err != nil || strings.Contains(string(cfg), string(token)) {
		t.Fatalf("config.toml: %v %s", err, cfg)
	}

	// The dry run shows the plan for the profile's revision and writes nothing.
	o, code = run("sync", "--dry-run")
	if code != 0 || !strings.Contains(o, "Plan for revision 2") || !strings.Contains(o, "demo") || !strings.Contains(o, "Dry run") {
		t.Fatalf("sync --dry-run: exit %d: %s", code, o)
	}
	if _, err := os.Stat(sb.Paths.SkillDir("demo")); !os.IsNotExist(err) {
		t.Fatal("the dry run wrote the skill store")
	}

	// A real sync downloads the reachable blobs, writes the skill store and reports back.
	o, code = run("sync", "--yes")
	if code != 0 {
		t.Fatalf("sync: exit %d: %s", code, o)
	}
	if b, err := os.ReadFile(filepath.Join(sb.Paths.SkillDir("demo"), "scripts", "run.sh")); err != nil || string(b) != "#!/bin/sh\necho hi\n" {
		t.Fatalf("skill file: %v %q", err, b)
	}
	var list struct {
		Machines []struct {
			ID                  string `json:"id"`
			LastAppliedRevision *int64 `json:"last_applied_revision"`
			CLIVersion          string `json:"cli_version"`
		} `json:"machines"`
	}
	_ = json.Unmarshal(rs.console("GET", "/machines", nil), &list)
	if len(list.Machines) != 1 || list.Machines[0].LastAppliedRevision == nil || *list.Machines[0].LastAppliedRevision != 2 {
		t.Fatalf("machines after sync = %+v", list)
	}

	// An import journal (S3: it belongs to this enrollment) goes with the credentials.
	sb.WriteFile(t, filepath.Join(sb.Paths.StateDir, importer.JournalFile), `{"version":1,"profiles":[{"slug":"x","id":"y"}]}`+"\n")

	// Revoked in the console (step-up still fresh): the next sync gets machine_revoked and wipes the credentials.
	rs.console("POST", "/machines/"+list.Machines[0].ID+"/revoke", map[string]string{"reason": "test"})
	o, code = run("sync", "--yes")
	if code == 0 || !strings.Contains(o, "revoked") {
		t.Fatalf("sync after revoke: exit %d: %s", code, o)
	}
	if _, err := kc.Get(keychain.AccountMachineToken); err == nil {
		t.Error("the machine token survived revocation")
	}
	if _, err := os.Stat(filepath.Join(sb.Paths.StateDir, importer.JournalFile)); !os.IsNotExist(err) {
		t.Errorf("import.json survived revocation: %v", err)
	}
	authtest.AssertNoLeak(t, "the CLI output", outputs.String(), string(token))
	authtest.AssertNoLeak(t, "the server log", rs.f.Logs.String(), string(token))
}

// TestUnenrollRevokesOnRealServer: quiver unenroll against the real server. The dry run shows the server line
// and leaves the machine active; unenroll --yes tells the server (the token stops working at once, the console
// shows it revoked with reason unenrolled, one machine.revoked event with the machine as actor), wipes the
// keychain, and the token appears in neither the CLI output nor the server log.
func TestUnenrollRevokesOnRealServer(t *testing.T) {
	rs := newRealServer(t)
	rs.profile()
	var outputs strings.Builder
	m := rs.machine(t, &outputs)
	m.sb.WriteFile(t, m.home(".claude/settings.json"), "{}\n") // Claude Code is set up
	m.enroll("personal")

	// Dry run: the revoke line, and the machine stays active on the server.
	o := m.mustRun(false, "", "unenroll", "--dry-run")
	if !strings.Contains(o, "Would revoke this machine's token on the server (or ask you to revoke it in the console when the server can't be reached).") {
		t.Fatalf("unenroll --dry-run lacks the server line: %s", o)
	}
	tok := m.machineToken(t)
	assertMachine := func(wantStatus string) {
		t.Helper()
		var list struct {
			Machines []struct {
				Status       string  `json:"status"`
				RevokeReason *string `json:"revoke_reason"`
			} `json:"machines"`
		}
		if err := json.Unmarshal(rs.console("GET", "/machines", nil), &list); err != nil || len(list.Machines) != 1 {
			t.Fatalf("machines = %+v, %v", list, err)
		}
		mc := list.Machines[0]
		if mc.Status != wantStatus {
			t.Fatalf("machine status = %q, want %q", mc.Status, wantStatus)
		}
		if wantStatus == "revoked" && (mc.RevokeReason == nil || *mc.RevokeReason != machines.ReasonUnenrolled) {
			t.Fatalf("revoke_reason = %v, want unenrolled", mc.RevokeReason)
		}
	}
	assertMachine("active")
	if n := eventsOf(t, rs, machines.EventMachineRevoked); n != 0 {
		t.Fatalf("%d machine.revoked events after --dry-run, want 0", n)
	}

	// Unenroll --yes: the server revoked the machine, the keychain is empty.
	o = m.mustRun(false, "", "unenroll", "--yes")
	if !strings.Contains(o, "This machine is no longer enrolled, and the server revoked its token.") {
		t.Fatalf("unenroll output: %s", o)
	}
	assertMachine("revoked")
	if n := eventsOf(t, rs, machines.EventMachineRevoked); n != 1 {
		t.Errorf("%d machine.revoked events, want 1", n)
	}
	var actorType, reason string
	if err := rs.f.Store.Pool.QueryRow(t.Context(), `SELECT actor_type, data->>'reason' FROM events WHERE kind = $1`, machines.EventMachineRevoked).
		Scan(&actorType, &reason); err != nil {
		t.Fatal(err)
	}
	if actorType != "machine" || reason != machines.ReasonUnenrolled {
		t.Errorf("machine.revoked event = actor %q, reason %q; want machine, unenrolled", actorType, reason)
	}
	if accts, _ := m.kc.List(); len(accts) != 0 {
		t.Fatalf("keychain items left: %v", accts)
	}
	authtest.AssertNoLeak(t, "the CLI output", outputs.String(), string(tok))
	authtest.AssertNoLeak(t, "the server log", rs.f.Logs.String(), string(tok))
}

// machineToken is the machine token currently in m's keychain (a generated fake token from the server).
func (m *realMachine) machineToken(t *testing.T) []byte {
	t.Helper()
	tok, err := m.kc.Get(keychain.AccountMachineToken)
	if err != nil {
		t.Fatalf("machine token not in the keychain: %v", err)
	}
	return tok
}
