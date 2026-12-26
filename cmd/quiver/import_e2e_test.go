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

	"github.com/zeyrie/quiver/internal/auth/authtest"
	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/jsonc"
	"github.com/zeyrie/quiver/internal/client/keychain"
	"github.com/zeyrie/quiver/internal/client/paths"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// realMachine is one machine (its own fake home and keychain) running the real command tree against rs.
type realMachine struct {
	t       *testing.T
	rs      *realServer
	sb      *clienttest.Sandbox
	kc      *keychain.Memory
	outputs *strings.Builder
	// approve runs on the first wait of a command with the user code it printed (enrollment or grant).
	approve func(code string)
	// grantProfile is the profile an import grant must name.
	grantProfile string
	// afterRetireRename and afterRetireLeave are the engine's crash hooks for the next commands.
	afterRetireRename, afterRetireLeave func(aside string)
}

func (rs *realServer) machine(t *testing.T, outputs *strings.Builder) *realMachine {
	return &realMachine{t: t, rs: rs, sb: clienttest.New(t), kc: keychain.NewMemory(), outputs: outputs, grantProfile: "test-mac"}
}

func (m *realMachine) home(rel string) string { return filepath.Join(m.sb.Paths.Home, rel) }

func (m *realMachine) run(tty bool, stdin string, args ...string) (string, int) {
	m.t.Helper()
	var out, errb bytes.Buffer
	approved := false
	a := &app{
		getenv: m.sb.Getenv, stdout: &out, stderr: &errb, stdin: strings.NewReader(stdin),
		isTTY:       func() bool { return tty },
		keychain:    func(paths.Paths) (keychain.Store, error) { return m.kc, nil },
		httpClient:  m.rs.srv.Client(),
		openBrowser: func(context.Context, string) error { return nil },
		hostname:    func() (string, error) { return "test-mac", nil },
		lookPath:    func(string) (string, error) { return "", exec.ErrNotFound },

		afterRetireRename: m.afterRetireRename,
		afterRetireLeave:  m.afterRetireLeave,
		wait: func(_ context.Context, d time.Duration) error {
			m.rs.f.Clock.Advance(d)
			if approved || m.approve == nil {
				return nil
			}
			all := userCodeInOutput.FindAllStringSubmatch(out.String(), -1)
			if len(all) == 0 {
				m.t.Fatalf("no user code in the output: %s", out.String())
			}
			m.approve(all[len(all)-1][1])
			approved = true
			return nil
		},
	}
	code := a.execute(context.Background(), args)
	m.t.Logf("$ quiver %s  (exit %d)\n%s%s", strings.Join(args, " "), code, out.String(), errb.String())
	m.outputs.WriteString(out.String() + errb.String())
	return out.String() + errb.String(), code
}

func (m *realMachine) mustRun(tty bool, stdin string, args ...string) string {
	m.t.Helper()
	o, code := m.run(tty, stdin, args...)
	if code != 0 {
		m.t.Fatalf("quiver %s: exit %d: %s", strings.Join(args, " "), code, o)
	}
	return o
}

// enroll enrolls the machine into profile, approving in the console.
func (m *realMachine) enroll(profile string) {
	m.t.Helper()
	m.approve = func(code string) {
		var claimed struct {
			Enrollment struct {
				ID string `json:"id"`
			} `json:"enrollment"`
		}
		_ = json.Unmarshal(m.rs.console("POST", "/enrollments/claim", map[string]string{"user_code": code}), &claimed)
		m.rs.console("POST", "/enrollments/"+claimed.Enrollment.ID+"/approve", map[string]string{"profile": profile})
	}
	m.mustRun(false, "", "enroll", m.rs.srv.URL, "--label", "test", "--profile", profile)
	m.approve = m.approveGrant
}

// approveGrant approves an import grant in the console after checking what it asks for.
func (m *realMachine) approveGrant(code string) {
	var found struct {
		Grant struct {
			Profile string `json:"profile"`
			Purpose string `json:"purpose"`
		} `json:"grant"`
	}
	_ = json.Unmarshal(m.rs.console("POST", "/grants/find", map[string]string{"user_code": code}), &found)
	if found.Grant.Purpose != "import" || found.Grant.Profile != m.grantProfile {
		m.t.Fatalf("grant = %+v", found.Grant)
	}
	m.rs.console("POST", "/grants/approve", map[string]string{"user_code": code})
}

const (
	fakeMCPSecret = "sk-FAKE-e2e-0123456789-NOT-REAL"
	claudeMD      = "Always answer in English.\n\n# Style\n\nBe terse.\n\n# Claude tools\n\nPrefer the dedicated tools.\n\n# Git\n\nSmall commits."
	codexMD       = "Always answer in English.\n\n# Style\n\nBe terse.\n\n# Codex sandbox\n\nAsk before network access.\n\n# Git\n\nSmall commits.\n"
	opencodeJSON  = `{
  // the user's own config
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "notes": {"type": "local", "command": ["notes-mcp"], "environment": {"NOTES_TOKEN": "` + fakeMCPSecret + `"}},
    "docs": {"type": "remote", "url": "https://docs.example/mcp"},
    "refs": {"type": "local", "command": ["refs-mcp"], "environment": {"REFS_TOKEN": "${REFS_TOKEN}"}},
  },
}
`
)

// fixture fills machine A's home: skills in several directories (identical copies, a conflict, an
// installer-style link, a reserved directory), instructions that share and differ, MCP servers with a fake secret.
func (m *realMachine) fixture() {
	w := func(rel, s string) { m.sb.WriteFile(m.t, m.home(rel), s) }
	alpha := "---\nname: alpha\ndescription: Alpha\n---\nAlpha body\n"
	w(".agents/skills/alpha/SKILL.md", alpha)
	w(".claude/skills/alpha/SKILL.md", alpha)
	w(".agents/skills/beta/SKILL.md", "---\nname: beta\ndescription: Beta\n---\nOld beta\n")
	w(".config/opencode/skills/beta/SKILL.md", "---\nname: beta\ndescription: Beta\n---\nNew beta\n")
	w(".codex/skills/gamma/SKILL.md", "---\nname: gamma\ndescription: Gamma\n---\nGamma\n")
	w(".codex/skills/gamma/scripts/run.sh", "#!/bin/sh\necho gamma\n")
	if err := os.Chmod(m.home(".codex/skills/gamma/scripts/run.sh"), 0o755); err != nil {
		m.t.Fatal(err)
	}
	w(".some-installer/skills/ext/SKILL.md", "---\nname: ext\ndescription: Ext\n---\nExt\n")
	if err := os.Symlink(m.home(".some-installer/skills/ext"), m.home(".claude/skills/ext")); err != nil {
		m.t.Fatal(err)
	}
	w(".claude/skills/synced/SKILL.md", "reserved\n")
	w(".claude/CLAUDE.md", claudeMD)
	w(".codex/AGENTS.md", codexMD)
	w(".config/opencode/opencode.json", opencodeJSON)
	w(".claude.json", `{"numStartups": 3, "mcpServers": {"tracker": {"type": "http", "url": "https://tracker.example/mcp"}}}`+"\n")
}

// rendered is what a tool reads after the switch-over: quiver's header line, a blank line, then the original
// file exactly (plus the final newline the renderer adds), per the documented byte-identity rule.
func renderedFor(t *testing.T, got []byte, original string, profile ...string) {
	t.Helper()
	p := "test-mac"
	if len(profile) > 0 {
		p = profile[0]
	}
	header, rest, ok := bytes.Cut(got, []byte("\n"))
	if !ok || !bytes.HasPrefix(header, []byte("<!-- Managed by quiver (profile: "+p+", revision ")) {
		t.Fatalf("no quiver header: %q", got)
	}
	if want := append([]byte("\n"), importer.Rendered([]byte(original))...); !bytes.Equal(rest, want) {
		t.Fatalf("below the header:\n got %q\nwant %q", rest, want)
	}
}

func eventsOf(t *testing.T, rs *realServer, kind string) int {
	t.Helper()
	var n int
	if err := rs.f.Store.Pool.QueryRow(t.Context(), `SELECT count(*) FROM events WHERE kind = $1`, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestImportAgainstRealServer: a machine with existing skills and instructions imports them (dry run, the
// non-interactive refusal, the interactive run with a conflict, a decline, an idempotent re-run), sync switches
// it over, and a second machine enrolled into the new profile ends up with the same files.
func TestImportAgainstRealServer(t *testing.T) {
	rs := newRealServer(t)
	rs.profile() // the owner's existing "personal" profile, to enroll into
	var outputs strings.Builder
	a := rs.machine(t, &outputs)
	a.fixture()
	claudeJSONBefore := a.sb.ReadFile(t, a.home(".claude.json"))
	a.enroll("personal")

	// Dry run: everything found, nothing uploaded, no grant asked for.
	o := a.mustRun(false, "", "import", "--dry-run")
	for _, want := range []string{
		"merged    alpha", "conflict  beta", "new       gamma", "installer ext", "reserved",
		"found 4 MCP servers, 1 with plain-text secrets (by quiver doctor's rule); they'll be imported once the vault exists",
		"Profile: test-mac (new", "retire   ~/.codex/AGENTS.md", "retire   ~/.config/opencode/skills/beta", "link     ~/.agents/skills/alpha",
		"Dry run: nothing was uploaded",
	} {
		if !strings.Contains(o, want) {
			t.Errorf("dry run lacks %q", want)
		}
	}
	if strings.Contains(o, "with inline secrets") {
		t.Errorf("dry run still says inline secrets:\n%s", o)
	}
	rawDry := a.mustRun(false, "", "import", "--dry-run", "--json")
	if strings.Contains(rawDry, "with_inline_secrets") {
		t.Errorf("dry run JSON still has with_inline_secrets:\n%s", rawDry)
	}
	var dry struct {
		Import struct {
			Skills []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"skills"`
			MCP struct {
				Servers int `json:"servers"`
				Secrets int `json:"with_plain_text_secrets"`
			} `json:"mcp"`
		} `json:"import"`
	}
	if err := json.Unmarshal([]byte(rawDry), &dry); err != nil {
		t.Fatal(err)
	}
	// The server with the fake secret counts; the one whose env holds only ${REFS_TOKEN} and the one with no
	// env don't (the old key-name rule counted the ${…} reference too).
	if len(dry.Import.Skills) != 3 || dry.Import.Skills[1].Status != "conflict" || dry.Import.MCP.Servers != 4 || dry.Import.MCP.Secrets != 1 {
		t.Fatalf("dry run JSON = %+v", dry.Import)
	}

	// Without a terminal, a conflict needs --prefer: refused before any grant is asked for.
	if o, code := a.run(false, "", "import", "--yes"); code == 0 || !strings.Contains(o, "beta") || !strings.Contains(o, "--prefer") {
		t.Fatalf("import --yes with a conflict: exit %d: %s", code, o)
	}
	if n := eventsOf(t, rs, "grant.requested"); n != 0 {
		t.Fatalf("%d grants requested by a refused import", n)
	}

	// Interactively: the suggested profile name, the second (OpenCode's) beta, then no to the switch-over.
	o = a.mustRun(true, "\n2\nn\n", "import")
	for _, want := range []string{"Skill beta has 2 different versions", "-Old beta", "+New beta", "Approved.",
		"Uploaded: 3 new skills, 0 new versions, 0 already in your library; 5 new fragments", "Profile test-mac (new)",
		"retire (now managed by quiver)", "Nothing on this machine was changed"} {
		if !strings.Contains(o, want) {
			t.Errorf("import lacks %q", want)
		}
	}
	if got := a.sb.ReadFile(t, a.home(".claude/CLAUDE.md")); got != claudeMD {
		t.Fatal("a declined switch-over changed CLAUDE.md")
	}
	var skills struct {
		Skills []struct {
			Slug string `json:"slug"`
		} `json:"skills"`
	}
	_ = json.Unmarshal(rs.console("GET", "/skills", nil), &skills)
	var frags struct {
		Instructions []struct {
			Slug    string   `json:"slug"`
			Targets []string `json:"targets"`
		} `json:"instructions"`
	}
	_ = json.Unmarshal(rs.console("GET", "/instructions", nil), &frags)
	// demo and rules are the personal profile's; 3 skills and 5 fragments were imported.
	if len(skills.Skills) != 4 || len(frags.Instructions) != 6 {
		t.Fatalf("library: %d skills, %d fragments", len(skills.Skills), len(frags.Instructions))
	}

	// Running it again uploads nothing new and reuses the profile it created.
	o = a.mustRun(false, "", "import", "--yes", "--prefer", "opencode", "--no-sync")
	if !strings.Contains(o, "Uploaded: 0 new skills, 0 new versions, 3 already in your library; 0 new fragments, 5 already there") ||
		!strings.Contains(o, "Profile test-mac (existing)") {
		t.Fatalf("re-run: %s", o)
	}
	_ = json.Unmarshal(rs.console("GET", "/skills", nil), &skills)
	_ = json.Unmarshal(rs.console("GET", "/instructions", nil), &frags)
	if len(skills.Skills) != 4 || len(frags.Instructions) != 6 {
		t.Fatalf("re-run duplicated: %d skills, %d fragments", len(skills.Skills), len(frags.Instructions))
	}
	if n := eventsOf(t, rs, "grant.issued") - eventsOf(t, rs, "grant.revoked"); n != 0 {
		t.Fatalf("%d grant tokens left unrevoked", n)
	}

	// Then doctor's secret scan, by the same value rule, reports plain-text secrets under exactly that one
	// server: its findings' key paths name one MCP server (mcp.notes…), never the reference-only one
	// (mcp.refs…). (After the JSON dry run: that run is a failed import without --yes and exits 1.)
	secretServers := func() map[string]bool {
		docOut, docCode := a.run(false, "", "doctor", "--json", "--no-report")
		if docCode != 0 && docCode != 1 {
			t.Fatalf("doctor --json --no-report: exit %d\n%s", docCode, docOut)
		}
		doc := parseDoctor(t, docOut)
		servers := map[string]bool{}
		for _, f := range doc.check("secrets").findings("plain_text_secret") {
			if !strings.HasPrefix(f.KeyPath, "mcp.") {
				t.Errorf("secret finding outside MCP: %+v", f)
				continue
			}
			rest := strings.TrimPrefix(f.KeyPath, "mcp.")
			name, _, _ := strings.Cut(rest, ".")
			servers[name] = true
		}
		return servers
	}
	if servers := secretServers(); len(servers) != 1 || !servers["notes"] {
		t.Errorf("doctor found plain-text secrets under %v, want only the notes server", servers)
	}

	// sync shows the pending switch-over, and does it only with the adopt confirmation.
	o = a.mustRun(false, "", "sync", "--dry-run")
	if !strings.Contains(o, "retire (now managed by quiver)") || !strings.Contains(o, "~/.claude/CLAUDE.md (instructions)") {
		t.Fatalf("sync --dry-run: %s", o)
	}
	// --yes alone confirms the writes but not the replacing: the switch-over waits, with a warning.
	if o := a.mustRun(false, "", "sync", "--yes"); !strings.Contains(o, "quiver sync --adopt") {
		t.Fatalf("sync --yes: %s", o)
	}
	if got := a.sb.ReadFile(t, a.home(".claude/CLAUDE.md")); got != claudeMD {
		t.Fatal("sync without the adopt confirmation retired CLAUDE.md")
	}
	o = a.mustRun(false, "", "sync", "--yes", "--adopt")
	if !strings.Contains(o, "retired  instructions (~/.codex/AGENTS.md)") {
		t.Fatalf("sync --adopt: %s", o)
	}
	a.checkSwitchedOver(claudeJSONBefore)
	// After the switch-over the synced opencode.json now points at quiver's rendered instructions, and doctor's
	// scan (over now four agent config files) still finds plain-text secrets under only the notes server: the
	// reference-only refs server never counts.
	if servers := secretServers(); len(servers) != 1 || !servers["notes"] {
		t.Errorf("after the switch-over doctor found plain-text secrets under %v, want only the notes server", servers)
	}

	// The pending switch-over is done; import finds nothing more.
	if j, err := journalOf(a); err != nil || j.Pending != nil || len(j.Profiles) != 1 || j.MachineID == "" || j.Server == "" {
		t.Fatalf("journal = %+v, %v", j, err)
	}
	if o := a.mustRun(false, "", "import", "--dry-run"); !strings.Contains(o, "Skills: none to import") || !strings.Contains(o, "Instructions: none to import") {
		t.Fatalf("import after the switch-over: %s", o)
	}
	if o := a.mustRun(false, "", "sync", "--yes"); !strings.Contains(o, "Nothing to do") && !strings.Contains(o, "up to date") {
		t.Logf("second sync: %s", o) // informational
	}

	// A second machine enrolled into the new profile gets the same instructions and skills.
	b := rs.machine(t, &outputs)
	b.sb.WriteFile(t, b.home(".claude/settings.json"), "{}\n") // Claude Code, OpenCode and Codex are set up
	b.sb.WriteFile(t, b.home(".config/opencode/opencode.json"), "{}\n")
	b.sb.WriteFile(t, b.home(".codex/config.toml"), "")
	b.enroll("test-mac")
	b.mustRun(false, "", "sync", "--yes")
	for _, rel := range []string{".claude/rules/quiver.md", ".codex/AGENTS.md"} {
		if got, want := b.sb.ReadFile(t, b.home(rel)), a.sb.ReadFile(t, a.home(rel)); got != want {
			t.Errorf("%s differs on the second machine:\n got %q\nwant %q", rel, got, want)
		}
	}
	if got, want := b.sb.ReadFile(t, filepath.Join(b.sb.Paths.Rendered(), "opencode.md")), a.sb.ReadFile(t, filepath.Join(a.sb.Paths.Rendered(), "opencode.md")); got != want {
		t.Errorf("rendered opencode.md differs on the second machine")
	}
	for _, id := range []string{"alpha", "beta", "gamma"} {
		if link, err := os.Readlink(b.home(".agents/skills/" + id)); err != nil || link != b.sb.Paths.SkillDir(id) {
			t.Errorf("second machine's %s: %q %v", id, link, err)
		}
	}
	if got := b.sb.ReadFile(t, filepath.Join(b.sb.Paths.SkillDir("beta"), "SKILL.md")); !strings.Contains(got, "New beta") {
		t.Errorf("second machine's beta = %q", got)
	}

	// A third machine imports without questions (--yes) and switches over in the same run.
	c := rs.machine(t, &outputs)
	c.grantProfile = "laptop"
	c.sb.WriteFile(t, c.home(".claude/CLAUDE.md"), "# Laptop\n\nOnly here.\n")
	c.sb.WriteFile(t, c.home(".claude/skills/delta/SKILL.md"), "---\nname: delta\ndescription: Delta\n---\nDelta\n")
	c.enroll("personal")
	o = c.mustRun(false, "", "import", "--yes", "--profile", "laptop")
	if !strings.Contains(o, "retired  instructions (~/.claude/CLAUDE.md)") || !strings.Contains(o, "Profile laptop (new)") {
		t.Fatalf("import --yes: %s", o)
	}
	renderedFor(t, []byte(c.sb.ReadFile(t, c.home(".claude/rules/quiver.md"))), "# Laptop\n\nOnly here.\n", "laptop")
	if link, err := os.Readlink(c.home(".claude/skills/delta")); err != nil || link != c.sb.Paths.SkillDir("delta") {
		t.Errorf("delta: %q %v", link, err)
	}
	if j, err := journalOf(c); err != nil || j.Pending != nil {
		t.Errorf("journal after import --yes = %+v, %v", j, err)
	}

	// The grant tokens stayed in memory: never printed, logged or written anywhere on the machines.
	for _, m := range []*realMachine{a, b, c} {
		_ = filepath.WalkDir(m.sb.Root, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if data, _ := os.ReadFile(p); bytes.Contains(data, []byte("qv_pat_")) || (bytes.Contains(data, []byte(fakeMCPSecret)) && !strings.HasSuffix(p, ".json")) {
					t.Errorf("%s holds a grant token or the MCP secret", p)
				}
			}
			return nil
		})
	}
	for name, text := range map[string]string{"the CLI output": outputs.String(), "the server log": rs.f.Logs.String()} {
		if strings.Contains(text, "qv_pat_") {
			t.Errorf("%s holds a grant token", name)
		}
	}
	authtest.AssertNoLeak(t, "the CLI output", outputs.String(), fakeMCPSecret)
	authtest.AssertNoLeak(t, "the server log", rs.f.Logs.String(), fakeMCPSecret)
	authtest.AssertNoLeak(t, "the journal", a.sb.ReadFile(t, filepath.Join(a.sb.Paths.StateDir, importer.JournalFile)), fakeMCPSecret)
}

// checkSwitchedOver checks machine A after the switch-over.
func (m *realMachine) checkSwitchedOver(claudeJSONBefore string) {
	t := m.t
	t.Helper()
	// Each tool reads what it read before, under quiver's header: Claude Code its user-level rules file
	// (CLAUDE.md is retired, so nothing is read twice), OpenCode the rendered file its config points at.
	renderedFor(t, []byte(m.sb.ReadFile(t, m.home(".claude/rules/quiver.md"))), claudeMD)
	if _, err := os.Lstat(m.home(".claude/CLAUDE.md")); !os.IsNotExist(err) {
		t.Errorf("CLAUDE.md wasn't retired: %v", err)
	}
	renderedFor(t, []byte(m.sb.ReadFile(t, filepath.Join(m.sb.Paths.Rendered(), "opencode.md"))), claudeMD) // OpenCode read CLAUDE.md
	codex := m.sb.ReadFile(t, m.home(".codex/AGENTS.md"))
	body := strings.TrimSuffix(strings.TrimPrefix(codex, targetkit.CodexBlockBegin+"\n"), targetkit.CodexBlockEnd+"\n")
	if body == codex {
		t.Fatalf("Codex's AGENTS.md isn't quiver's block: %q", codex)
	}
	renderedFor(t, []byte(body), codexMD)
	// With CLAUDE.md gone OpenCode has nothing to fall back to, so no placeholder; its config points at the
	// rendered file.
	if _, err := os.Lstat(m.home(".config/opencode/AGENTS.md")); !os.IsNotExist(err) {
		t.Errorf("OpenCode AGENTS.md: %v", err)
	}
	cfg := []byte(m.sb.ReadFile(t, m.home(".config/opencode/opencode.json")))
	if !bytes.Contains(cfg, []byte(filepath.Join(m.sb.Paths.Rendered(), "opencode.md"))) || !bytes.Contains(cfg, []byte("// the user's own config")) {
		t.Errorf("opencode.json = %s", cfg)
	}

	// MCP config untouched: OpenCode's mcp section byte-for-byte, ~/.claude.json entirely.
	ed := jsonc.Editor{}
	before, _, err1 := ed.Get([]byte(opencodeJSON), "mcp")
	after, _, err2 := ed.Get(cfg, "mcp")
	if err1 != nil || err2 != nil || !bytes.Equal(before, after) {
		t.Errorf("OpenCode's mcp section changed: %v %v\n%s\n%s", err1, err2, before, after)
	}
	if got := m.sb.ReadFile(t, m.home(".claude.json")); got != claudeJSONBefore {
		t.Errorf("~/.claude.json changed: %s", got)
	}

	// Skills are links to the store; copies in directories quiver doesn't link into are gone; the rest stays.
	for _, rel := range []string{".agents/skills/alpha", ".claude/skills/alpha", ".agents/skills/beta", ".claude/skills/beta", ".agents/skills/gamma"} {
		id := filepath.Base(rel)
		if link, err := os.Readlink(m.home(rel)); err != nil || link != m.sb.Paths.SkillDir(id) {
			t.Errorf("%s: %q %v", rel, link, err)
		}
	}
	for _, rel := range []string{".config/opencode/skills/beta", ".codex/skills/gamma"} {
		if _, err := os.Lstat(m.home(rel)); !os.IsNotExist(err) {
			t.Errorf("%s wasn't retired: %v", rel, err)
		}
	}
	if link, err := os.Readlink(m.home(".claude/skills/ext")); err != nil || link != m.home(".some-installer/skills/ext") {
		t.Errorf("installer link touched: %q %v", link, err)
	}
	if got := m.sb.ReadFile(t, m.home(".claude/skills/synced/SKILL.md")); got != "reserved\n" {
		t.Errorf("reserved skill touched")
	}
	if got := m.sb.ReadFile(t, filepath.Join(m.sb.Paths.SkillDir("beta"), "SKILL.md")); !strings.Contains(got, "New beta") {
		t.Errorf("beta in the store = %q, want the chosen (OpenCode's) version", got)
	}
	if fi, err := os.Stat(filepath.Join(m.sb.Paths.SkillDir("gamma"), "scripts", "run.sh")); err != nil || fi.Mode()&0o100 == 0 {
		t.Errorf("gamma's script lost its executable bit: %v", err)
	}

	// The originals are in the switch-over's backup directory, the newest. (The sync --yes before it backed up
	// Codex's AGENTS.md as it appended quiver's block, so the switch-over's copy has the block after the original.)
	backups, _ := filepath.Glob(filepath.Join(m.sb.Paths.Backups(), "*"))
	if len(backups) != 2 {
		t.Fatalf("backup directories: %v", backups)
	}
	latest := backups[len(backups)-1]
	if got, err := os.ReadFile(filepath.Join(latest, "home", ".codex/AGENTS.md")); err != nil || !strings.HasPrefix(string(got), codexMD+"\n"+targetkit.CodexBlockBegin+"\n") {
		t.Errorf("backup of Codex's AGENTS.md: %v %q", err, got)
	}
	for rel, want := range map[string]string{
		".claude/CLAUDE.md":                     claudeMD,
		".config/opencode/skills/beta/SKILL.md": "---\nname: beta\ndescription: Beta\n---\nNew beta\n",
		".agents/skills/beta/SKILL.md":          "---\nname: beta\ndescription: Beta\n---\nOld beta\n",
		".codex/skills/gamma/scripts/run.sh":    "#!/bin/sh\necho gamma\n",
		".claude/skills/alpha/SKILL.md":         "---\nname: alpha\ndescription: Alpha\n---\nAlpha body\n",
	} {
		if got, err := os.ReadFile(filepath.Join(latest, "home", rel)); err != nil || string(got) != want {
			t.Errorf("backup of %s: %v %q", rel, err, got)
		}
	}
}

// journalOf reads a machine's import.json as written (whatever enrollment it's bound to).
func journalOf(m *realMachine) (*importer.Journal, error) {
	data, err := os.ReadFile(filepath.Join(m.sb.Paths.StateDir, importer.JournalFile))
	if err != nil {
		return nil, err
	}
	var j importer.Journal
	return &j, json.Unmarshal(data, &j)
}
