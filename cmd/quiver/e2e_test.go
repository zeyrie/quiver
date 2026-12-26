package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/apply/applytest"
	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/fakeserver"
	"github.com/zeyrie/quiver/internal/client/keychain"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/paths"
	"github.com/zeyrie/quiver/internal/client/targets"
	"github.com/zeyrie/quiver/internal/client/targets/store"
)

// cli runs the real command tree in a sandbox: temp HOME with quiver's directories inside it, a memory
// keychain, a fake server and the fake target next to the skill store.
type cli struct {
	t       *testing.T
	sb      *clienttest.Sandbox
	srv     *fakeserver.Server
	kc      *keychain.Memory
	tty     bool
	stdin   string
	opened  []string
	outputs strings.Builder // everything printed, to check no token leaks
	// allTargets uses the real registry (store + the four agent adapters) instead of the fake target.
	allTargets bool
	// getenv is the CLI's environment; nil = the sandbox's (os.Getenv shows the process environment, which
	// the sandbox has set too).
	getenv func(string) string
	// fileKeychain uses the production keychain choice (keychain.Default with the sandbox's
	// QUIVER_KEYCHAIN=file) instead of the memory keychain.
	fileKeychain bool
}

func newCLI(t *testing.T) *cli { return newCLILayout(t, clienttest.LayoutDefault) }

func newCLILayout(t *testing.T, layout clienttest.Layout) *cli {
	sb := clienttest.NewLayout(t, layout)
	return &cli{t: t, sb: sb, srv: fakeserver.New(t), kc: keychain.NewMemory()}
}

func (c *cli) run(args ...string) (string, string, int) {
	c.t.Helper()
	var out, errb bytes.Buffer
	getenv := c.getenv
	if getenv == nil {
		getenv = c.sb.Getenv
	}
	a := &app{
		getenv:      getenv,
		stdout:      &out,
		stderr:      &errb,
		stdin:       strings.NewReader(c.stdin),
		isTTY:       func() bool { return c.tty },
		keychain:    func(paths.Paths) (keychain.Store, error) { return c.kc, nil },
		httpClient:  c.srv.Client(),
		targets:     []apply.Target{store.New(), applytest.Fake{}},
		openBrowser: func(_ context.Context, u string) error { c.opened = append(c.opened, u); return nil },
		hostname:    func() (string, error) { return "test-mac", nil },
		wait:        func(context.Context, time.Duration) error { return nil },
		lookPath:    func(string) (string, error) { return "", exec.ErrNotFound },
	}
	if c.allTargets {
		a.targets = targets.All()
	}
	if c.fileKeychain {
		if os.Getenv("QUIVER_KEYCHAIN") != "file" {
			c.t.Fatal("fileKeychain needs the sandbox's QUIVER_KEYCHAIN=file")
		}
		a.keychain = func(p paths.Paths) (keychain.Store, error) { return keychain.Default(p.Keyring()) }
	}
	code := a.execute(context.Background(), args)
	c.t.Logf("$ quiver %s  (exit %d)\n%s%s", strings.Join(args, " "), code, out.String(), errb.String())
	c.outputs.WriteString(out.String() + errb.String())
	return out.String(), errb.String(), code
}

func (c *cli) mustRun(args ...string) string {
	c.t.Helper()
	out, errOut, code := c.run(args...)
	if code != 0 {
		c.t.Fatalf("quiver %v exited %d: %s", args, code, errOut)
	}
	return out
}

func (c *cli) home(rel string) string { return filepath.Join(c.sb.Paths.Home, rel) }

// profile publishes a manifest with one skill, instructions and an MCP server, for the fake target.
func (c *cli) profile(rev int64, instructions string) {
	tree := c.srv.AddTree(map[string]string{"SKILL.md": "---\nname: demo\ndescription: d\n---\nBody\n", "scripts/run.sh": "#!/bin/sh\n"})
	c.srv.SetManifest(manifest.Manifest{
		Revision: rev,
		Profile:  "personal",
		Targets:  []string{applytest.FakeName},
		Skills:   []manifest.Skill{{ID: "demo", Origin: "own", Version: 1, Tree: tree}},
		Instructions: map[string][]string{
			applytest.FakeName:        {c.srv.AddBlob([]byte(instructions))},
			manifest.TargetOpenCode:   {c.srv.AddBlob([]byte(instructions))},
			manifest.TargetClaudeCode: {c.srv.AddBlob([]byte(instructions))},
			manifest.TargetCodex:      {c.srv.AddBlob([]byte(instructions))},
			manifest.TargetAgents:     {c.srv.AddBlob([]byte(instructions))},
		},
		MCP: []manifest.MCPServer{{Name: "hub", Mode: "direct-remote", URL: "https://hub.example/mcp"}},
	})
}

func (c *cli) enroll() {
	c.t.Helper()
	c.srv.ApproveAfterPolls = 2
	c.mustRun("enroll", c.srv.URL, "--label", "test")
}

// TestEndToEnd is the manual run from the issue, automated: enroll → dry run → sync → local drift →
// conflict with backup → status, plus ETag reuse and the report.
func TestEndToEnd(t *testing.T) {
	c := newCLI(t)
	c.profile(1, "Be kind.\n")

	// Enroll: the code is shown, the token lands in the keychain, config.toml has no token.
	c.srv.ApproveAfterPolls = 3
	out := c.mustRun("enroll", c.srv.URL, "--label", "test", "--profile", "personal")
	if !strings.Contains(out, "KXQM-4TRB") || !strings.Contains(out, "enrolled as m-test-1") ||
		!strings.Contains(out, "Enrolled into Ann Example (ann)'s account on "+c.srv.URL+".") {
		t.Fatalf("enroll output: %s", out)
	}
	if tok, err := c.kc.Get(keychain.AccountMachineToken); err != nil || string(tok) != c.srv.Token {
		t.Fatalf("machine token not in the keychain: %v", err)
	}
	if _, err := c.kc.Get(keychain.AccountMachineKey); err != nil {
		t.Fatal("machine key not in the keychain")
	}
	if accts, _ := c.kc.List(); len(accts) != 2 {
		t.Fatalf("keychain accounts = %v, want machine-key and machine-token only", accts)
	}
	cfg := c.sb.ReadFile(t, c.sb.Paths.ConfigFile())
	if strings.Contains(cfg, c.srv.Token) || !strings.Contains(cfg, "m-test-1") || !strings.Contains(cfg, `account = "ann"`) {
		t.Fatalf("config.toml: %s", cfg)
	}
	if e := c.srv.Enrollments(); len(e) != 1 || e[0].Hostname != "test-mac" || e[0].Profile != "personal" || e[0].Label != "test" {
		t.Fatalf("enrollment request: %+v", e)
	}
	if len(c.opened) != 0 {
		t.Fatal("opened a browser without a terminal")
	}

	// Dry run: the plan is printed and nothing is written.
	out = c.mustRun("sync", "--dry-run")
	for _, want := range []string{"Plan for revision 1", "create   skill demo", "settings.txt", "AGENTS.md (managed block)", "config.json → mcp.hub", "Dry run"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run output is missing %q", want)
		}
	}
	if _, err := os.Stat(c.home(".fake")); !os.IsNotExist(err) {
		t.Fatal("dry run wrote files")
	}

	// Without a terminal and without --yes, sync refuses to guess.
	if _, errOut, code := c.run("sync"); code == 0 || !strings.Contains(errOut, "--yes") {
		t.Fatalf("sync without --yes outside a terminal: exit %d, %s", code, errOut)
	}

	// Sync: files, symlink, directory, managed block and config key are written and recorded.
	out = c.mustRun("sync", "--yes")
	if !strings.Contains(out, "Applied") || !strings.Contains(out, "Reported revision 1") {
		t.Fatalf("sync output: %s", out)
	}
	if got := c.sb.ReadFile(t, c.home(".fake/settings.txt")); got != "profile=personal\n" {
		t.Fatalf("settings.txt = %q", got)
	}
	link, err := os.Readlink(c.home(".fake/skills/demo"))
	if err != nil || link != c.sb.Paths.SkillDir("demo") {
		t.Fatalf("skill symlink: %q, %v", link, err)
	}
	if got := c.sb.ReadFile(t, c.home(".fake/skills/demo/SKILL.md")); !strings.Contains(got, "name: demo") {
		t.Fatalf("SKILL.md through the symlink: %q", got)
	}
	if fi, _ := os.Stat(c.sb.Paths.SkillDir("demo")); fi.Mode().Perm() != 0o555 {
		t.Fatalf("store dir mode = %v", fi.Mode().Perm())
	}
	if got := c.sb.ReadFile(t, c.home(".fake/AGENTS.md")); !strings.Contains(got, applytest.Begin+"\nBe kind.\n"+applytest.End) {
		t.Fatalf("AGENTS.md = %q", got)
	}
	if got := c.sb.ReadFile(t, c.home(".fake/config.json")); !strings.Contains(got, "hub.example") {
		t.Fatalf("config.json = %q", got)
	}
	st, err := apply.LoadState(c.sb.Paths.StateFile())
	if err != nil || st.AppliedRevision != 1 || len(st.Items) < 6 {
		t.Fatalf("state.json: rev %d, %d items, %v", st.AppliedRevision, len(st.Items), err)
	}
	if reps := c.srv.Reports(); len(reps) != 1 || reps[0].AppliedRevision != 1 {
		t.Fatalf("reports: %+v", reps)
	}

	// Unchanged profile: the manifest is revalidated with its ETag (304), and nothing changes.
	out = c.mustRun("sync", "--yes")
	if !strings.Contains(out, "same as last time") || !strings.Contains(out, "Nothing to change") {
		t.Fatalf("second sync: %s", out)
	}
	if inm := c.srv.IfNoneMatch(); inm[len(inm)-1] != `"1"` {
		t.Fatalf("If-None-Match = %v", inm)
	}

	// Edit the managed block by hand: local drift is reported and the edit is kept.
	agents := c.home(".fake/AGENTS.md")
	edited := strings.Replace(c.sb.ReadFile(t, agents), "Be kind.", "Be kind. And brief.", 1)
	c.sb.WriteFile(t, agents, "# my own notes\n"+edited)
	out = c.mustRun("sync", "--yes")
	if !strings.Contains(out, "local drift") || !strings.Contains(out, "AGENTS.md") {
		t.Fatalf("drift not reported: %s", out)
	}
	if !strings.Contains(c.sb.ReadFile(t, agents), "And brief.") {
		t.Fatal("the local edit was overwritten")
	}
	if reps := c.srv.Reports(); len(reps[len(reps)-1].Doctor.Drift) != 1 {
		t.Fatalf("drift not in the report: %+v", reps[len(reps)-1])
	}

	// Status shows the drift.
	out = c.mustRun("status")
	for _, want := range []string{"m-test-1", "Account:  Ann Example (ann)", "revision 1", "drift", "AGENTS.md"} {
		if !strings.Contains(out, want) {
			t.Errorf("status is missing %q:\n%s", want, out)
		}
	}

	// The profile changes the same block: conflict. The local version is backed up, the new one applied,
	// and the user's text outside the block survives.
	c.profile(2, "Be kind and precise.\n")
	out = c.mustRun("diff")
	if !strings.Contains(out, "-Be kind. And brief.") || !strings.Contains(out, "+Be kind and precise.") {
		t.Fatalf("diff: %s", out)
	}
	out = c.mustRun("sync", "--yes")
	if !strings.Contains(out, "conflicts") || !strings.Contains(out, "Backed up") {
		t.Fatalf("conflict not reported: %s", out)
	}
	got := c.sb.ReadFile(t, agents)
	if !strings.Contains(got, "Be kind and precise.") || !strings.HasPrefix(got, "# my own notes\n") {
		t.Fatalf("AGENTS.md after conflict: %q", got)
	}
	backups, _ := filepath.Glob(filepath.Join(c.sb.Paths.Backups(), "*", "home", ".fake", "AGENTS.md"))
	if len(backups) != 1 || !strings.Contains(c.sb.ReadFile(t, backups[0]), "And brief.") {
		t.Fatalf("backup of the local edit: %v", backups)
	}

	out = c.mustRun("status", "--json")
	var status map[string]any
	if err := json.Unmarshal([]byte(out), &status); err != nil || status["applied_revision"].(float64) != 2 || status["account"] != "ann" {
		t.Fatalf("status --json: %v %s", err, out)
	}

	if strings.Contains(c.outputs.String(), c.srv.Token) {
		t.Fatal("the machine token appeared in the CLI's output")
	}
}

func TestOfflineUsesCachedManifest(t *testing.T) {
	c := newCLI(t)
	c.profile(1, "x\n")
	c.enroll()
	c.mustRun("sync", "--yes")
	if err := os.Remove(c.home(".fake/settings.txt")); err != nil {
		t.Fatal(err)
	}
	c.srv.Close()
	out, errOut, code := c.run("sync", "--yes")
	if code != 0 || !strings.Contains(errOut, "can't be reached") || !strings.Contains(out, "cached") {
		t.Fatalf("offline sync: exit %d\n%s\n%s", code, out, errOut)
	}
	if got := c.sb.ReadFile(t, c.home(".fake/settings.txt")); got != "profile=personal\n" {
		t.Fatal("offline sync didn't restore the deleted file from the cached manifest")
	}
}

func TestRevokedMachineIsWiped(t *testing.T) {
	c := newCLI(t)
	c.profile(1, "x\n")
	c.enroll()
	c.mustRun("sync", "--yes")
	secret := filepath.Join(c.sb.Paths.Secrets(), "api-key")
	c.sb.WriteFile(t, secret, "fake-secret-value")
	if err := c.kc.Set(keychain.SecretAccount("api-key"), []byte("fake-secret-value")); err != nil {
		t.Fatal(err)
	}

	c.srv.Revoke()
	_, errOut, code := c.run("sync", "--yes")
	if code == 0 || !strings.Contains(errOut, "revoked") {
		t.Fatalf("revoked sync: exit %d, %s", code, errOut)
	}
	if accts, _ := c.kc.List(); len(accts) != 0 {
		t.Fatalf("keychain items left after revocation: %v", accts)
	}
	if _, err := os.Stat(c.sb.Paths.Secrets()); !os.IsNotExist(err) {
		t.Fatal("secrets directory left after revocation")
	}
	if strings.Contains(errOut, "fake-secret-value") {
		t.Fatal("secret value in the output")
	}
	// The machine now counts as not enrolled.
	if _, errOut, code := c.run("sync", "--yes"); code == 0 || !strings.Contains(errOut, "isn't enrolled") {
		t.Fatalf("after revocation: exit %d, %s", code, errOut)
	}
}

func TestEnrollExpires(t *testing.T) {
	c := newCLI(t)
	c.srv.ExpireAfterPolls = 3
	_, errOut, code := c.run("enroll", c.srv.URL)
	if code == 0 || !strings.Contains(errOut, "expired") {
		t.Fatalf("exit %d, %s", code, errOut)
	}
	if accts, _ := c.kc.List(); len(accts) != 0 {
		t.Fatalf("keychain items left after a failed enrollment: %v", accts)
	}
	if _, err := os.Stat(c.sb.Paths.ConfigFile()); !os.IsNotExist(err) {
		t.Fatal("config.toml written for a failed enrollment")
	}

	// The CLI's own deadline (expires_in) ends polling when the server never answers.
	c2 := newCLI(t)
	c2.srv.ExpiresIn = 3 // three 1-second polls
	if _, errOut, code := c2.run("enroll", c2.srv.URL); code == 0 || !strings.Contains(errOut, "expired") {
		t.Fatalf("deadline: exit %d, %s", code, errOut)
	}
}

func TestEnrollOpensBrowserInATerminal(t *testing.T) {
	c := newCLI(t)
	c.tty = true
	c.enroll()
	if len(c.opened) != 1 || !strings.HasPrefix(c.opened[0], c.srv.URL+"/auth/device?code=KXQM-4TRB") {
		t.Fatalf("opened = %v", c.opened)
	}
	if _, errOut, code := c.run("enroll", c.srv.URL); code == 0 || !strings.Contains(errOut, "already enrolled") {
		t.Fatalf("second enroll: exit %d, %s", code, errOut)
	}

	c2 := newCLI(t)
	c2.tty = true
	c2.srv.ApproveAfterPolls = 1
	c2.mustRun("enroll", c2.srv.URL, "--no-browser")
	if len(c2.opened) != 0 {
		t.Fatal("--no-browser opened a browser")
	}
}

func TestInteractiveConfirmation(t *testing.T) {
	c := newCLI(t)
	c.profile(1, "x\n")
	c.enroll()
	c.tty = true
	c.stdin = "n\n"
	out := c.mustRun("sync")
	if !strings.Contains(out, "Nothing was changed") {
		t.Fatalf("declined sync: %s", out)
	}
	if _, err := os.Stat(c.home(".fake")); !os.IsNotExist(err) {
		t.Fatal("declined sync wrote files")
	}

	// An existing unmanaged file is only replaced after a second, explicit yes.
	c.sb.WriteFile(t, c.home(".fake/settings.txt"), "mine\n")
	c.stdin = "y\nn\n"
	c.mustRun("sync")
	if got := c.sb.ReadFile(t, c.home(".fake/settings.txt")); got != "mine\n" {
		t.Fatalf("unmanaged file replaced without confirmation: %q", got)
	}
	c.stdin = "y\n"
	out = c.mustRun("sync", "--adopt")
	if got := c.sb.ReadFile(t, c.home(".fake/settings.txt")); got != "profile=personal\n" || !strings.Contains(out, "Backed up") {
		t.Fatalf("adopt: %q\n%s", got, out)
	}
}

func TestUnenroll(t *testing.T) {
	c := newCLI(t)
	c.profile(1, "x\n")
	c.enroll()
	c.sb.WriteFile(t, c.home(".fake/AGENTS.md"), "# mine\n")
	c.mustRun("sync", "--yes")

	out, _, code := c.run("unenroll", "--dry-run")
	if code != 0 || !strings.Contains(out, "Would back up and remove") ||
		!strings.Contains(out, "Would revoke this machine's token on the server (or ask you to revoke it in the console when the server can't be reached).") {
		t.Fatalf("dry run: exit %d: %s", code, out)
	}
	if c.srv.SelfRevokes() != 0 {
		t.Fatalf("--dry-run revoked the machine on the server (%d calls)", c.srv.SelfRevokes())
	}
	// --dry-run changes nothing: state.json, sync.lock, config.toml and quiver's directories are still there.
	for _, kept := range []string{c.sb.Paths.StateFile(), c.sb.Paths.Lock(), c.sb.Paths.ConfigFile(), c.sb.Paths.ConfigDir,
		c.sb.Paths.Skills(), c.sb.Paths.Rendered(), c.sb.Paths.Work(), c.sb.Paths.Secrets()} {
		if _, err := os.Lstat(kept); err != nil {
			t.Errorf("--dry-run removed %s: %v", kept, err)
		}
	}
	out = c.mustRun("unenroll", "--yes")
	if !strings.Contains(out, "This machine is no longer enrolled, and the server revoked its token.") {
		t.Fatalf("unenroll output: %s", out)
	}
	if c.srv.SelfRevokes() != 1 {
		t.Fatalf("self revokes = %d, want 1", c.srv.SelfRevokes())
	}
	if _, err := os.Stat(c.home(".fake/settings.txt")); !os.IsNotExist(err) {
		t.Fatal("managed file left after unenroll")
	}
	if _, err := os.Lstat(c.home(".fake/skills/demo")); !os.IsNotExist(err) {
		t.Fatal("skill symlink left after unenroll")
	}
	if _, err := os.Stat(c.sb.Paths.SkillDir("demo")); !os.IsNotExist(err) {
		t.Fatal("skill store left after unenroll")
	}
	if got := c.sb.ReadFile(t, c.home(".fake/AGENTS.md")); got != "# mine\n" {
		t.Fatalf("the user's file wasn't restored around the block: %q", got)
	}
	// Tidy after unenroll: the empty directories quiver made are gone (config, skills, rendered, secrets, work),
	// and so are the empty state.json and sync.lock. The backups directory holds the unenroll's backups, so the
	// state directory stays; the cache holds the downloaded blobs, so it stays too.
	for _, gone := range []string{c.sb.Paths.ConfigDir, c.sb.Paths.Skills(), c.sb.Paths.Rendered(), c.sb.Paths.Work(), c.sb.Paths.Secrets(),
		c.sb.Paths.StateFile(), c.sb.Paths.Lock()} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Errorf("%s left after unenroll", gone)
		}
	}
	if entries, err := os.ReadDir(c.sb.Paths.Backups()); err != nil || len(entries) == 0 {
		t.Errorf("backups after unenroll = %v, %v; want the unenroll's backups kept", entries, err)
	}
	if entries, err := os.ReadDir(c.sb.Paths.BlobStore()); err != nil || len(entries) == 0 {
		t.Errorf("blob cache after unenroll = %v, %v; want the cached blobs kept", entries, err)
	}
	if _, err := os.Stat(c.sb.Paths.StateDir); err != nil {
		t.Errorf("state directory removed, but backups are in it: %v", err)
	}
	if accts, _ := c.kc.List(); len(accts) != 0 {
		t.Fatalf("keychain items left: %v", accts)
	}
	if _, err := os.Stat(c.sb.Paths.ConfigFile()); !os.IsNotExist(err) {
		t.Fatal("config.toml left")
	}

	// --keep-files leaves what quiver wrote.
	c2 := newCLI(t)
	c2.profile(1, "x\n")
	c2.enroll()
	c2.mustRun("sync", "--yes")
	c2.mustRun("unenroll", "--yes", "--keep-files")
	if _, err := os.Stat(c2.home(".fake/settings.txt")); err != nil {
		t.Fatal("--keep-files removed files")
	}
	if accts, _ := c2.kc.List(); len(accts) != 0 {
		t.Fatalf("keychain items left: %v", accts)
	}
	// With --keep-files the state lists items, so it stays (tidy leaves it). The empty config directory goes.
	if st, err := apply.LoadState(c2.sb.Paths.StateFile()); err != nil || len(st.Items) == 0 {
		t.Errorf("state.json after --keep-files = %+v, %v; want it kept with its items", st, err)
	}
	if _, err := os.Lstat(c2.sb.Paths.ConfigDir); !os.IsNotExist(err) {
		t.Errorf("the empty config directory stayed after --keep-files")
	}
}

// TestUnenrollNotEnrolled: a machine that was never enrolled: unenroll --yes exits 0, says there was nothing
// to revoke on the server (no console message), and calls nothing on the server.
func TestUnenrollNotEnrolled(t *testing.T) {
	c := newCLI(t)
	out, _, code := c.run("unenroll", "--yes")
	if code != 0 {
		t.Fatalf("unenroll on a machine that was never enrolled: exit %d: %s", code, out)
	}
	if !strings.Contains(out, "This machine isn't enrolled; there was nothing to revoke on the server.") {
		t.Errorf("unenroll output lacks the not-enrolled line:\n%s", out)
	}
	if strings.Contains(out, "Revoke it in the console") || strings.Contains(out, "couldn't be told") {
		t.Errorf("unenroll on a never-enrolled machine asks to revoke it in the console:\n%s", out)
	}
	if c.srv.SelfRevokes() != 0 {
		t.Fatalf("self revokes = %d, want 0 (never enrolled)", c.srv.SelfRevokes())
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(c.mustRun("--json", "unenroll", "--yes")), &res); err != nil {
		t.Fatalf("unenroll --yes --json: %v", err)
	}
	if res["not_enrolled"] != true || res["server_revoked"] != false {
		t.Errorf("unenroll --json on a never-enrolled machine = %v, want not_enrolled true, server_revoked false", res)
	}
	if _, ok := res["server_revoke_error"]; ok {
		t.Errorf("unenroll --json has server_revoke_error on a never-enrolled machine: %v", res)
	}
}

// TestUnenrollDryRunNotEnrolled: a dry run on a machine that isn't enrolled doesn't offer to revoke a token on
// the server (there is none): no server line, and revoke_on_server is false.
func TestUnenrollDryRunNotEnrolled(t *testing.T) {
	c := newCLI(t)
	out, _, code := c.run("unenroll", "--dry-run")
	if code != 0 {
		t.Fatalf("unenroll --dry-run on a never-enrolled machine: exit %d: %s", code, out)
	}
	if strings.Contains(out, "Would revoke this machine's token on the server") {
		t.Errorf("the dry run offers to revoke a token on the server for a machine that was never enrolled:\n%s", out)
	}
	if !strings.Contains(out, "Dry run: nothing was changed.") {
		t.Errorf("dry run output:\n%s", out)
	}
	var dry map[string]any
	if err := json.Unmarshal([]byte(c.mustRun("--json", "unenroll", "--dry-run")), &dry); err != nil {
		t.Fatalf("unenroll --dry-run --json: %v", err)
	}
	if v, ok := dry["revoke_on_server"]; !ok || v != false {
		t.Errorf("unenroll --dry-run --json on a never-enrolled machine = %v, want revoke_on_server false", dry)
	}
}

// TestUnenrollJSON: unenroll --yes --json says the server revoked the token; --dry-run --json says it would.
func TestUnenrollJSON(t *testing.T) {
	c := newCLI(t)
	c.profile(1, "x\n")
	c.enroll()
	c.mustRun("sync", "--yes")
	var dry map[string]any
	if err := json.Unmarshal([]byte(c.mustRun("--json", "unenroll", "--dry-run")), &dry); err != nil || dry["revoke_on_server"] != true {
		t.Fatalf("unenroll --dry-run --json: %v %v", err, dry)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(c.mustRun("--json", "unenroll", "--yes")), &res); err != nil {
		t.Fatalf("unenroll --yes --json isn't JSON: %v", err)
	}
	if res["unenrolled"] != true || res["server_revoked"] != true || res["server_already_revoked"] != false {
		t.Errorf("unenroll --json = %v, want unenrolled, server_revoked true, server_already_revoked false", res)
	}
	if _, ok := res["server_revoke_error"]; ok {
		t.Errorf("unenroll --json has server_revoke_error when the server was told: %v", res)
	}
}

// TestUnenrollOffline: the server can't be reached: the local unenroll still works (exit 0), credentials go,
// and the output says to revoke the machine in the console too.
func TestUnenrollOffline(t *testing.T) {
	c := newCLI(t)
	c.profile(1, "x\n")
	c.enroll()
	c.mustRun("sync", "--yes")
	c.srv.Close()
	out, _, code := c.run("unenroll", "--yes")
	if code != 0 || !strings.Contains(out, "couldn't be told") || !strings.Contains(out, "Revoke it in the console too") {
		t.Fatalf("offline unenroll: exit %d: %s", code, out)
	}
	if accts, _ := c.kc.List(); len(accts) != 0 {
		t.Fatalf("keychain items left: %v", accts)
	}
	if _, err := os.Stat(c.sb.Paths.ConfigFile()); !os.IsNotExist(err) {
		t.Fatal("config.toml left")
	}
	if strings.Contains(c.outputs.String(), c.srv.Token) {
		t.Fatal("the machine token appeared in the output")
	}
	// In JSON: server_revoked false, server_revoke_error present.
	c2 := newCLI(t)
	c2.profile(1, "x\n")
	c2.enroll()
	c2.mustRun("sync", "--yes")
	c2.srv.Close()
	var res map[string]any
	if err := json.Unmarshal([]byte(c2.mustRun("--json", "unenroll", "--yes")), &res); err != nil {
		t.Fatalf("offline unenroll --json: %v", err)
	}
	if res["server_revoked"] != false || res["server_revoke_error"] == nil || !strings.Contains(res["server_revoke_error"].(string), "can't reach the server") {
		t.Errorf("offline unenroll --json = %v, want server_revoked false and a server_revoke_error", res)
	}
	if strings.Contains(c2.outputs.String(), c2.srv.Token) {
		t.Fatal("the machine token appeared in the output")
	}
}

// TestUnenrollServerError: the server answers 500 to the self-revoke: same fallback (exit 0, the console line).
func TestUnenrollServerError(t *testing.T) {
	c := newCLI(t)
	c.profile(1, "x\n")
	c.enroll()
	c.mustRun("sync", "--yes")
	c.srv.FailSelfRevoke = true
	out, _, code := c.run("unenroll", "--yes")
	if code != 0 || !strings.Contains(out, "couldn't be told") || !strings.Contains(out, "Revoke it in the console too") {
		t.Fatalf("unenroll with a failing server: exit %d: %s", code, out)
	}
	if c.srv.SelfRevokes() != 0 {
		t.Fatalf("self revokes = %d, want 0 (the server failed it)", c.srv.SelfRevokes())
	}
	if accts, _ := c.kc.List(); len(accts) != 0 {
		t.Fatalf("keychain items left: %v", accts)
	}
	if _, err := os.Stat(c.sb.Paths.ConfigFile()); !os.IsNotExist(err) {
		t.Fatal("config.toml left")
	}
}

// TestUnenrollAlreadyRevoked: the machine was revoked in the console already: unenroll says so and exits 0
// without the revoked-machine wipe's error.
func TestUnenrollAlreadyRevoked(t *testing.T) {
	c := newCLI(t)
	c.profile(1, "x\n")
	c.enroll()
	c.mustRun("sync", "--yes")
	c.srv.Revoke()
	out, _, code := c.run("unenroll", "--yes")
	if code != 0 || !strings.Contains(out, "had already revoked its token") {
		t.Fatalf("unenroll of a revoked machine: exit %d: %s", code, out)
	}
	if accts, _ := c.kc.List(); len(accts) != 0 {
		t.Fatalf("keychain items left: %v", accts)
	}
	if _, err := os.Stat(c.sb.Paths.ConfigFile()); !os.IsNotExist(err) {
		t.Fatal("config.toml left")
	}
	if strings.Contains(c.outputs.String(), c.srv.Token) {
		t.Fatal("the machine token appeared in the output")
	}
}

func TestJSONOutput(t *testing.T) {
	c := newCLI(t)
	c.profile(1, "x\n")
	c.srv.ApproveAfterPolls = 1
	out := c.mustRun("--json", "enroll", c.srv.URL)
	dec := json.NewDecoder(strings.NewReader(out))
	var code, done map[string]any
	if err := dec.Decode(&code); err != nil || code["user_code"] != "KXQM-4TRB" {
		t.Fatalf("enroll --json code: %v %s", err, out)
	}
	if err := dec.Decode(&done); err != nil || done["enrolled"] != true {
		t.Fatalf("enroll --json result: %v %s", err, out)
	}
	out = c.mustRun("sync", "--dry-run", "--json")
	var plan struct {
		Revision int64            `json:"revision"`
		Changes  []map[string]any `json:"changes"`
	}
	if err := json.Unmarshal([]byte(out), &plan); err != nil || plan.Revision != 1 || len(plan.Changes) == 0 {
		t.Fatalf("sync --dry-run --json: %v %s", err, out)
	}
	out = c.mustRun("sync", "--yes", "--json")
	var res map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil || res["applied_revision"].(float64) != 1 || res["reported"] != true {
		t.Fatalf("sync --json: %v %s", err, out)
	}
}

func TestAdoptOnlyOutsideATerminalMentionsAdopt(t *testing.T) {
	c := newCLI(t)
	c.profile(1, "x\n")
	c.enroll()
	c.mustRun("sync", "--yes")
	// Forget everything quiver wrote, so every existing file is unmanaged: only adopt changes remain.
	if err := os.Remove(c.sb.Paths.StateFile()); err != nil {
		t.Fatal(err)
	}
	c.sb.WriteFile(t, c.home(".fake/settings.txt"), "mine\n")
	_, errOut, code := c.run("sync")
	if code == 0 || !strings.Contains(errOut, "--adopt") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	out := c.mustRun("sync", "--yes")
	if !strings.Contains(out, "Left 1 existing items alone") || c.sb.ReadFile(t, c.home(".fake/settings.txt")) != "mine\n" {
		t.Fatalf("--yes without --adopt: %s", out)
	}
	c.mustRun("sync", "--adopt", "--yes")
	if got := c.sb.ReadFile(t, c.home(".fake/settings.txt")); got != "profile=personal\n" {
		t.Fatalf("--adopt: %q", got)
	}
}

func TestSameOrigin(t *testing.T) {
	if !sameOrigin("https://Quiver.Example", "HTTPS://quiver.example/auth/device?code=X") {
		t.Fatal("case should not matter")
	}
	if sameOrigin("https://quiver.example", "https://evil.example/auth") || sameOrigin("https://quiver.example", "http://quiver.example/") {
		t.Fatal("different origin accepted")
	}
}

// TestSyncWritesAllAgentTargets is the QVR-9 end-to-end check: a sync against the fake server writes into
// all four agent targets (and the skill store) in the sandbox: OpenCode's config and rendered file, Claude
// Code's rule file, Codex's AGENTS.md block and the shared ~/.agents/skills links, keeping what the user
// already had there.
func TestSyncWritesAllAgentTargets(t *testing.T) {
	c := newCLI(t)
	c.allTargets = true
	// The tools look installed in the sandbox: their directories exist here.
	c.sb.WriteFile(t, c.home(".config/opencode/opencode.json"), "// my config\n{\n  \"theme\": \"dark\" // keep\n}\n")
	if err := os.MkdirAll(c.home(".claude/rules"), 0o750); err != nil {
		t.Fatal(err)
	}
	c.sb.WriteFile(t, c.home(".claude/rules/mine.md"), "# my rule\n")
	c.sb.WriteFile(t, c.home(".codex/AGENTS.md"), "# my codex notes\n")
	c.sb.WriteFile(t, c.home(".agents/skills/other-tool/SKILL.md"), "theirs\n")

	tree := c.srv.AddTree(map[string]string{"SKILL.md": "---\nname: demo\ndescription: d\n---\nBody\n"})
	instr := func(s ...string) []string {
		out := make([]string, 0, len(s))
		for _, b := range s {
			out = append(out, c.srv.AddBlob([]byte(b)))
		}
		return out
	}
	c.srv.SetManifest(manifest.Manifest{
		Revision: 1,
		Profile:  "personal",
		Targets:  []string{manifest.TargetOpenCode, manifest.TargetClaudeCode, manifest.TargetCodex},
		Skills:   []manifest.Skill{{ID: "demo", Origin: "own", Version: 1, Tree: tree}},
		Instructions: map[string][]string{
			manifest.TargetOpenCode:   instr("Be kind.\n"),
			manifest.TargetClaudeCode: instr("Be kind.\n", "Be brief.\n"),
			manifest.TargetCodex:      instr("Be kind.\n"),
			manifest.TargetAgents:     instr("Be kind.\n"),
		},
	})
	c.srv.ApproveAfterPolls = 1
	c.mustRun("enroll", c.srv.URL, "--label", "test")

	out := c.mustRun("sync", "--yes", "--adopt")
	if !strings.Contains(out, "Reported revision 1") {
		t.Fatalf("sync: %s", out)
	}

	// OpenCode: rendered file and the instructions entry added to the user's config, comments kept.
	if got := c.sb.ReadFile(t, filepath.Join(c.sb.Paths.Rendered(), "opencode.md")); !strings.Contains(got, "Be kind.") {
		t.Fatalf("opencode rendered: %q", got)
	}
	oc := c.sb.ReadFile(t, c.home(".config/opencode/opencode.json"))
	if !strings.Contains(oc, "// my config") || !strings.Contains(oc, "// keep") || !strings.Contains(oc, `"theme": "dark"`) || !strings.Contains(oc, "rendered/opencode.md") {
		t.Fatalf("opencode config:\n%s", oc)
	}
	// Claude Code: the rule file and the skill link.
	if got := c.sb.ReadFile(t, c.home(".claude/rules/quiver.md")); !strings.Contains(got, "Be kind.") || !strings.Contains(got, "Be brief.") {
		t.Fatalf("claude rules: %q", got)
	}
	if got := c.sb.ReadFile(t, c.home(".claude/rules/mine.md")); got != "# my rule\n" {
		t.Fatal("user's rule file changed")
	}
	if link, err := os.Readlink(c.home(".claude/skills/demo")); err != nil || link != c.sb.Paths.SkillDir("demo") {
		t.Fatalf("claude skill link: %q %v", link, err)
	}
	// Codex: the managed block after the user's text.
	cx := c.sb.ReadFile(t, c.home(".codex/AGENTS.md"))
	if !strings.HasPrefix(cx, "# my codex notes\n") || !strings.Contains(cx, "<!-- quiver:begin -->\n<!-- Managed by quiver (profile: personal, revision 1)") || !strings.Contains(cx, "Be kind.\n<!-- quiver:end -->") {
		t.Fatalf("codex AGENTS.md:\n%s", cx)
	}
	// ~/.agents: the shared skill link, the other tool's skill untouched, and nothing for instructions.
	if link, err := os.Readlink(c.home(".agents/skills/demo")); err != nil || link != c.sb.Paths.SkillDir("demo") {
		t.Fatalf("agents skill link: %q %v", link, err)
	}
	if got := c.sb.ReadFile(t, c.home(".agents/skills/other-tool/SKILL.md")); got != "theirs\n" {
		t.Fatal("another tool's skill changed")
	}

	// A second sync is clean.
	out = c.mustRun("sync", "--yes")
	if !strings.Contains(out, "Nothing to change") {
		t.Fatalf("second sync:\n%s", out)
	}

	// Status shows which targets run and why.
	out = c.mustRun("status")
	for _, want := range []string{"Targets:", "on   opencode", "on   claude-code", "on   codex", "on   agents", "on   store"} {
		if !strings.Contains(out, want) {
			t.Errorf("status is missing %q:\n%s", want, out)
		}
	}

	// The profile drops instructions for Codex and the skill: everything quiver wrote for them goes, the
	// user's text in AGENTS.md stays.
	c.srv.SetManifest(manifest.Manifest{
		Revision: 2,
		Profile:  "personal",
		Targets:  []string{manifest.TargetOpenCode, manifest.TargetClaudeCode, manifest.TargetCodex},
		Instructions: map[string][]string{
			manifest.TargetOpenCode:   instr("Be kind.\n"),
			manifest.TargetClaudeCode: instr("Be kind.\n", "Be brief.\n"),
		},
	})
	out = c.mustRun("sync", "--yes")
	if !strings.Contains(out, "Applied") {
		t.Fatalf("removal sync:\n%s", out)
	}
	if got := c.sb.ReadFile(t, c.home(".codex/AGENTS.md")); got != "# my codex notes\n" {
		t.Fatalf("AGENTS.md after removal: %q", got)
	}
	if _, err := os.Lstat(c.home(".agents/skills/demo")); !os.IsNotExist(err) {
		t.Fatal("agents skill link kept after the skill left the profile")
	}
	if _, err := os.Lstat(c.home(".claude/skills/demo")); !os.IsNotExist(err) {
		t.Fatal("claude skill link kept after the skill left the profile")
	}
	if _, err := os.Stat(c.sb.Paths.SkillDir("demo")); !os.IsNotExist(err) {
		t.Fatal("skill store kept after the skill left the profile")
	}
	if strings.Contains(c.outputs.String(), c.srv.Token) {
		t.Fatal("the machine token appeared in the CLI's output")
	}
}
