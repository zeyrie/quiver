package main

import (
	"crypto/rand"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/doctor"
	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/manifest"
)

// doctorDoc is the JSON document `quiver doctor --json` prints.
type doctorDoc struct {
	Version         int           `json:"version"`
	Status          string        `json:"status"`
	ExitCode        int           `json:"exit_code"`
	Source          string        `json:"source"`
	Profile         string        `json:"profile"`
	Revision        int64         `json:"revision"`
	AppliedRevision int64         `json:"applied_revision"`
	Checks          []doctorCheck `json:"checks"`
	Fixed           []doctorFixed `json:"fixed"`
	FixErrors       []string      `json:"fix_errors"`
	Reported        bool          `json:"reported"`
	ReportError     string        `json:"report_error"`
	Error           string        `json:"error"`
}

type doctorCheck struct {
	Name     string          `json:"name"`
	Status   string          `json:"status"`
	Summary  string          `json:"summary"`
	Findings []doctorFinding `json:"findings"`
}

type doctorFinding struct {
	Status   string `json:"status"`
	Kind     string `json:"kind"`
	Target   string `json:"target"`
	ItemKind string `json:"item_kind"`
	Path     string `json:"path"`
	KeyPath  string `json:"key_path"`
	Message  string `json:"message"`
	Fix      string `json:"fix"`
	Fixable  bool   `json:"fixable"`
}

type doctorFixed struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

func parseDoctor(t *testing.T, out string) doctorDoc {
	t.Helper()
	var doc doctorDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("doctor --json output isn't JSON: %v\n%s", err, out)
	}
	return doc
}

func (d doctorDoc) check(name string) doctorCheck {
	for _, c := range d.Checks {
		if c.Name == name {
			return c
		}
	}
	return doctorCheck{}
}

func (c doctorCheck) findings(kind string) []doctorFinding {
	var out []doctorFinding
	for _, f := range c.Findings {
		if kind == "" || f.Kind == kind {
			out = append(out, f)
		}
	}
	return out
}

// doctorRand returns n random base62 characters (generated fake secrets, never literals).
func doctorRand(n int) string {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	var b strings.Builder
	maxN := big.NewInt(int64(len(alphabet)))
	for range n {
		v, err := rand.Int(rand.Reader, maxN)
		if err != nil {
			panic(err)
		}
		b.WriteByte(alphabet[v.Int64()])
	}
	return b.String()
}

// doctorAllTargets sets up a CLI with the real agent targets and a profile writing to all of them, enrolls
// and syncs (adopting the user's existing files), with one unmanaged skill other-tool in ~/.agents/skills.
func doctorAllTargets(t *testing.T) *cli {
	t.Helper()
	c := newCLI(t)
	c.allTargets = true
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
		Revision: 1, Profile: "personal",
		Targets: []string{manifest.TargetOpenCode, manifest.TargetClaudeCode, manifest.TargetCodex},
		Skills:  []manifest.Skill{{ID: "demo", Origin: "own", Version: 1, Tree: tree}},
		Instructions: map[string][]string{
			manifest.TargetOpenCode: instr("Be kind.\n"), manifest.TargetClaudeCode: instr("Be kind.\n"),
			manifest.TargetCodex: instr("Be kind.\n"), manifest.TargetAgents: instr("Be kind.\n"),
		},
	})
	c.srv.ApproveAfterPolls = 1
	c.mustRun("enroll", c.srv.URL, "--label", "test")
	c.mustRun("sync", "--yes", "--adopt")
	return c
}

func fileBytesMode(t *testing.T, path string) ([]byte, os.FileMode) {
	t.Helper()
	b, err := os.ReadFile(path) // #nosec G304 -- test file
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return b, fi.Mode().Perm()
}

// TestDoctorUnmanagedSkillOrigins: doctor tells an unmanaged skill quiver import can take (a copy) from ones
// left alone: a link into another tool's directory (installer), and the user's own .git checkout. Every
// finding is info; only the copy gets the import fix and the summary counts the two groups separately.
func TestDoctorUnmanagedSkillOrigins(t *testing.T) {
	c := newCLI(t)
	c.allTargets = true
	c.sb.WriteFile(t, c.home(".config/opencode/opencode.json"), "{\n  \"theme\": \"dark\"\n}\n")
	if err := os.MkdirAll(c.home(".claude/rules"), 0o750); err != nil {
		t.Fatal(err)
	}
	c.sb.WriteFile(t, c.home(".codex/AGENTS.md"), "# my codex notes\n")
	// A copy in ~/.agents/skills: the only one quiver import can take.
	c.sb.WriteFile(t, c.home(".agents/skills/other-tool/SKILL.md"), "theirs\n")
	// An installer-style link: ~/.some-installer/skills/ext linked from ~/.claude/skills/ext.
	c.sb.WriteFile(t, c.home(".some-installer/skills/ext/SKILL.md"), "---\nname: ext\ndescription: Ext\n---\nExt\n")
	if err := os.MkdirAll(c.home(".claude/skills"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(c.home(".some-installer/skills/ext"), c.home(".claude/skills/ext")); err != nil {
		t.Fatal(err)
	}
	// The user's own checkout: a directory with a .git directory.
	c.sb.WriteFile(t, c.home(".agents/skills/mine/SKILL.md"), "---\nname: mine\ndescription: Mine\n---\nMine\n")
	if err := os.MkdirAll(c.home(".agents/skills/mine/.git"), 0o750); err != nil {
		t.Fatal(err)
	}
	tree := c.srv.AddTree(map[string]string{"SKILL.md": "---\nname: demo\ndescription: d\n---\nBody\n"})
	instr := func(s ...string) []string {
		out := make([]string, 0, len(s))
		for _, b := range s {
			out = append(out, c.srv.AddBlob([]byte(b)))
		}
		return out
	}
	c.srv.SetManifest(manifest.Manifest{
		Revision: 1, Profile: "personal",
		Targets: []string{manifest.TargetOpenCode, manifest.TargetClaudeCode, manifest.TargetCodex},
		Skills:  []manifest.Skill{{ID: "demo", Origin: "own", Version: 1, Tree: tree}},
		Instructions: map[string][]string{
			manifest.TargetOpenCode: instr("Be kind.\n"), manifest.TargetClaudeCode: instr("Be kind.\n"),
			manifest.TargetCodex: instr("Be kind.\n"), manifest.TargetAgents: instr("Be kind.\n"),
		},
	})
	c.srv.ApproveAfterPolls = 1
	c.mustRun("enroll", c.srv.URL, "--label", "test")
	c.mustRun("sync", "--yes", "--adopt")

	out, errOut, code := c.run("doctor", "--json")
	if code != 0 {
		t.Fatalf("doctor --json: exit %d\n%s%s", code, out, errOut)
	}
	doc := parseDoctor(t, out)
	u := doc.check("unmanaged_skills")
	if u.Status != "ok" {
		t.Errorf("unmanaged_skills status = %q, want ok", u.Status)
	}
	// Every finding is info; the copy has the import fix, the installer link and the .git checkout are left
	// alone and say so.
	fixes := map[string]string{}
	msgs := map[string]string{}
	for _, f := range u.findings("local_skill") {
		if f.Status != "info" {
			t.Errorf("local_skill = %+v, want info", f)
		}
		fixes[f.Message] = f.Fix
		msgs[f.Message] = f.Message
	}
	found := map[string]bool{}
	for msg, fix := range fixes {
		switch {
		case strings.Contains(msg, "~/.agents/skills/other-tool"):
			found["copy"] = true
			if fix != "quiver import" {
				t.Errorf("the copy's fix = %q, want quiver import (message %q)", fix, msg)
			}
		case strings.Contains(msg, "~/.claude/skills/ext"):
			found["installer"] = true
			if fix != "" || !strings.Contains(msg, "left alone") {
				t.Errorf("the installer link's finding = fix %q, message %q; want no fix and left alone", fix, msg)
			}
		case strings.Contains(msg, "~/.agents/skills/mine"):
			found["checkout"] = true
			if fix != "" || !strings.Contains(msg, "left alone") {
				t.Errorf("the .git checkout's finding = fix %q, message %q; want no fix and left alone", fix, msg)
			}
		}
	}
	if !found["copy"] || !found["installer"] || !found["checkout"] {
		t.Fatalf("local_skill findings = %v (found %v), want the copy, the installer link and the .git checkout", msgs, found)
	}
	if len(u.findings("local_skill")) != 3 {
		t.Errorf("local_skill findings = %d, want 3: %v", len(u.findings("local_skill")), msgs)
	}
	if want := "1 unmanaged skill quiver import can take; 2 unmanaged skills left alone (another tool's or your own)"; u.Summary != want {
		t.Errorf("unmanaged_skills summary = %q, want %q", u.Summary, want)
	}
}

// TestDoctorEndToEnd: a clean doctor exits 0 and reports; problems are found with their kinds, paths and fixes;
// --fix repairs only what quiver safely can (a missing link, a loose state.json) and leaves everything else
// byte-for-byte alone; the report carries the summary, never a secret or a secret's key path.
func TestDoctorEndToEnd(t *testing.T) {
	c := newCLI(t)
	c.allTargets = true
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
		Revision: 1, Profile: "personal",
		Targets: []string{manifest.TargetOpenCode, manifest.TargetClaudeCode, manifest.TargetCodex},
		Skills:  []manifest.Skill{{ID: "demo", Origin: "own", Version: 1, Tree: tree}},
		Instructions: map[string][]string{
			manifest.TargetOpenCode: instr("Be kind.\n"), manifest.TargetClaudeCode: instr("Be kind.\n"),
			manifest.TargetCodex: instr("Be kind.\n"), manifest.TargetAgents: instr("Be kind.\n"),
		},
	})
	c.srv.ApproveAfterPolls = 1
	c.mustRun("enroll", c.srv.URL, "--label", "test")
	c.mustRun("sync", "--yes", "--adopt")

	// Clean: exit 0, status ok (only info/warn allowed), report with empty lists and plain_text_secrets 0.
	out, errOut, code := c.run("doctor", "--json")
	if code != 0 {
		t.Fatalf("clean doctor --json: exit %d\n%s%s", code, out, errOut)
	}
	doc := parseDoctor(t, out)
	if doc.Version != 1 || doc.Status != "ok" || doc.ExitCode != 0 || doc.Profile != "personal" || doc.Revision != 1 || doc.AppliedRevision != 1 || !doc.Reported {
		t.Fatalf("clean doctor = %+v", doc)
	}
	if len(doc.Fixed) != 0 || doc.Fixed == nil || len(doc.FixErrors) != 0 || doc.FixErrors == nil {
		t.Errorf("fixed/fix_errors = %v %v, want [] []", doc.Fixed, doc.FixErrors)
	}
	wantChecks := []string{"server", "managed", "duplicate_skills", "unmanaged_skills", "codex_override", "import", "permissions", "secrets", "lock"}
	if len(doc.Checks) != len(wantChecks) {
		t.Fatalf("checks = %d, want %d", len(doc.Checks), len(wantChecks))
	}
	for i, name := range wantChecks {
		if doc.Checks[i].Name != name {
			t.Errorf("check %d = %s, want %s", i, doc.Checks[i].Name, name)
		}
		if doc.Checks[i].Findings == nil {
			t.Errorf("check %s findings is null, want []", name)
		}
	}
	if doc.check("managed").Status != "ok" || !strings.Contains(doc.check("managed").Summary, "items match the manifest") {
		t.Errorf("managed = %+v", doc.check("managed"))
	}
	reports := c.srv.Reports()
	last := reports[len(reports)-1]
	if last.Doctor.PlainTextSecrets == nil || *last.Doctor.PlainTextSecrets != 0 {
		t.Errorf("clean report plain_text_secrets = %v, want 0", last.Doctor.PlainTextSecrets)
	}
	if len(last.Doctor.Drift)+len(last.Doctor.Conflicts)+len(last.Doctor.Skipped)+len(last.Doctor.Errors) != 0 {
		t.Errorf("clean report lists = %+v", last.Doctor)
	}
	if strings.Join(last.LocalSkills, ",") != "other-tool" {
		t.Errorf("clean report local_skills = %v, want [other-tool]", last.LocalSkills)
	}

	// Introduce every kind of problem.
	rules := c.home(".claude/rules/quiver.md")
	stateBefore, _ := fileBytesMode(t, c.sb.Paths.StateFile())
	stBefore, err := os.ReadFile(c.sb.Paths.StateFile()) // #nosec G304 -- test file
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rules, []byte("my local edit\n"), 0o644); err != nil { // #nosec G306 -- drift edit
		t.Fatal(err)
	}
	// Remove Claude Code's link (the agents link stays so Codex has the ID in both of its directories).
	if err := os.Remove(c.home(".claude/skills/demo")); err != nil {
		t.Fatal(err)
	}
	// Codex duplicate: ~/.codex/skills/demo has the store content; OpenCode different content in its own dir.
	c.sb.WriteFile(t, c.home(".codex/skills/demo/SKILL.md"), "---\nname: demo\ndescription: d\n---\nBody\n")
	c.sb.WriteFile(t, c.home(".config/opencode/skills/demo/SKILL.md"), "---\nname: demo\ndescription: d\n---\nDifferent\n")
	c.sb.WriteFile(t, c.home(".codex/AGENTS.override.md"), "override\n")
	secretOC := "sk-" + doctorRand(40)
	secretCodex := "Bearer " + doctorRand(32)
	ocPath := c.home(".config/opencode/opencode.json")
	// Add a secret to the synced OpenCode config (keeping quiver's instructions entry and the user's comments).
	ocOrig := c.sb.ReadFile(t, ocPath)
	ocContent := strings.Replace(ocOrig, `"theme": "dark"`, `"theme": "dark", "mcp": {"notes": {"type": "local", "environment": {"NOTES_TOKEN": "`+secretOC+`"}}}`, 1)
	if ocContent == ocOrig {
		t.Fatalf("opencode.json wasn't rewritten:\n%s", ocOrig)
	}
	c.sb.WriteFile(t, ocPath, ocContent)
	codexPath := c.home(".codex/config.toml")
	codexContent := "[mcp_servers.x]\nurl = \"https://x.example/mcp\"\nhttp_headers = { Authorization = \"" + secretCodex + "\" }\n"
	c.sb.WriteFile(t, codexPath, codexContent)
	if err := os.Chmod(c.sb.Paths.StateFile(), 0o644); err != nil {
		t.Fatal(err)
	}
	c.sb.WriteFile(t, c.home(".agents/skills/other-tool/SKILL.md"), "theirs\n")

	out, errOut, code = c.run("doctor", "--json")
	if code != 1 {
		t.Fatalf("doctor --json with problems: exit %d\n%s%s", code, out, errOut)
	}
	doc = parseDoctor(t, out)
	if doc.Status != "problem" || doc.ExitCode != 1 {
		t.Errorf("status %s exit_code %d, want problem 1", doc.Status, doc.ExitCode)
	}
	// server: ok with the CLI version info line.
	if s := doc.check("server"); s.Status != "ok" || len(s.findings("cli_version_unchecked")) != 1 || s.findings("")[0].Status != "info" {
		t.Errorf("server = %+v", s)
	}
	// managed: drift on the rules file, missing link fixable.
	m := doc.check("managed")
	drift := m.findings("drift")
	if len(drift) != 1 || drift[0].Status != "problem" || drift[0].Path != "~/.claude/rules/quiver.md" || drift[0].Target != "claude-code" ||
		drift[0].ItemKind != "file" || drift[0].Message != "local edit kept" || drift[0].Fixable ||
		!strings.Contains(drift[0].Fix, "rm ~/.claude/rules/quiver.md (or rm -r for a directory), then quiver doctor --fix") {
		t.Errorf("drift = %+v", drift)
	}
	missing := m.findings("missing")
	if len(missing) != 1 || missing[0].Path != "~/.claude/skills/demo" || missing[0].ItemKind != "symlink" || !missing[0].Fixable || missing[0].Fix != "quiver doctor --fix" || missing[0].Message != "deleted outside quiver" {
		t.Errorf("missing = %+v", missing)
	}
	// duplicate_skills: codex duplicate_id and opencode different_content.
	d := doc.check("duplicate_skills")
	dup := d.findings("duplicate_id")
	if len(dup) != 1 || dup[0].Status != "problem" || dup[0].Target != "codex" || !strings.Contains(dup[0].Message, "Codex lists skill demo twice") ||
		!strings.Contains(dup[0].Fix, "rm -r ~/.codex/skills/demo") {
		t.Errorf("duplicate_id = %+v", dup)
	}
	dc := d.findings("different_content")
	if len(dc) != 1 || dc[0].Status != "problem" || dc[0].Target != "opencode" || !strings.Contains(dc[0].Message, "OpenCode reads skill demo from") || !strings.Contains(dc[0].Fix, "keep one copy") {
		t.Errorf("different_content = %+v", dc)
	}
	// unmanaged_skills: other-tool info.
	u := doc.check("unmanaged_skills")
	ls := u.findings("local_skill")
	otherLocal := false
	for _, f := range ls {
		if f.Status != "info" || f.Fix != "quiver import" {
			t.Errorf("local_skill = %+v", f)
		}
		if strings.Contains(f.Message, "~/.agents/skills/other-tool") {
			otherLocal = true
		}
	}
	if u.Status != "ok" || !otherLocal {
		t.Errorf("local_skill = %+v (check %s), want other-tool as info", ls, u.Status)
	}
	// codex_override: warn.
	ov := doc.check("codex_override").findings("codex_override")
	if len(ov) != 1 || ov[0].Status != "warn" || ov[0].Path != "~/.codex/AGENTS.override.md" || !strings.Contains(ov[0].Message, "so it ignores quiver's instructions block there") {
		t.Errorf("codex_override = %+v", ov)
	}
	// permissions: state.json 0644, fixable.
	pm := doc.check("permissions").findings("permissions")
	if len(pm) != 1 || pm[0].Path != "~/.local/state/quiver/state.json" || pm[0].Message != "is 0644; quiver keeps it 0600" || !pm[0].Fixable {
		t.Errorf("permissions = %+v", pm)
	}
	// secrets: both files, with key paths.
	sec := doc.check("secrets").findings("plain_text_secret")
	if len(sec) != 2 {
		t.Fatalf("plain_text_secret = %+v, want 2", sec)
	}
	secByPath := map[string]doctorFinding{}
	for _, f := range sec {
		secByPath[f.Path] = f
	}
	if f := secByPath["~/.config/opencode/opencode.json"]; f.KeyPath != "mcp.notes.environment.NOTES_TOKEN" || f.Message != "looks like an API key" || f.Status != "problem" || !strings.Contains(f.Fix, "rotate it") {
		t.Errorf("opencode secret = %+v", f)
	}
	if f := secByPath["~/.codex/config.toml"]; f.KeyPath != "mcp_servers.x.http_headers.Authorization" || f.Message != "bearer token in a header value" {
		t.Errorf("codex secret = %+v", f)
	}

	// Human output: markers, kinds and the fixable count.
	out, _, code = c.run("doctor")
	if code != 1 {
		t.Fatalf("human doctor: exit %d\n%s", code, out)
	}
	for _, want := range []string{
		"Doctor: profile personal, revision 1", "server", "ok", "managed", "problem", "drift", "missing",
		"duplicate_skills", "duplicate_id", "different_content", "codex_override", "permissions", "secrets",
		"plain_text_secret", "mcp.notes.environment.NOTES_TOKEN", "lock", "no sync is running", "problems,", "warning.",
		"Run quiver doctor --fix to repair what quiver can (2 items).", "Reported to the server.",
		"fix: to discard your edit: rm ~/.claude/rules/quiver.md",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("human doctor output is missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, secretOC) || strings.Contains(out, secretCodex) {
		t.Errorf("a secret value appeared in the human output:\n%s", out)
	}

	// --fix: repairs the missing link and the state.json mode; everything else stays byte-for-byte.
	codexBefore, codexMode := fileBytesMode(t, codexPath)
	ocBefore, ocMode := fileBytesMode(t, ocPath)
	overrideBefore, overrideMode := fileBytesMode(t, c.home(".codex/AGENTS.override.md"))
	dupCodexBefore, dupCodexMode := fileBytesMode(t, c.home(".codex/skills/demo/SKILL.md"))
	dupOCBefore, dupOCMode := fileBytesMode(t, c.home(".config/opencode/skills/demo/SKILL.md"))
	rulesBefore, rulesMode := fileBytesMode(t, rules)

	out, errOut, code = c.run("doctor", "--fix", "--json")
	if code != 1 {
		t.Fatalf("doctor --fix --json: exit %d\n%s%s", code, out, errOut)
	}
	doc = parseDoctor(t, out)
	if doc.Status != "problem" || doc.ExitCode != 1 {
		t.Errorf("after --fix: status %s exit %d, want problem 1", doc.Status, doc.ExitCode)
	}
	if len(doc.Fixed) != 2 {
		t.Errorf("fixed = %+v, want recreated link and tightened state.json", doc.Fixed)
	}
	fixedMsg := map[string]string{}
	for _, f := range doc.Fixed {
		fixedMsg[f.Path] = f.Message
	}
	if fixedMsg["~/.claude/skills/demo"] != "recreated" || fixedMsg["~/.local/state/quiver/state.json"] != "tightened to 0600" {
		t.Errorf("fixed = %+v", doc.Fixed)
	}
	// The link is back to the store dir; state.json is 0600; its bookkeeping is unchanged.
	if link, err := os.Readlink(c.home(".claude/skills/demo")); err != nil || link != c.sb.Paths.SkillDir("demo") {
		t.Errorf("claude skill link after --fix: %q %v", link, err)
	}
	if _, mode := fileBytesMode(t, c.sb.Paths.StateFile()); mode != 0o600 {
		t.Errorf("state.json mode after --fix = %04o, want 0600", mode)
	}
	stAfter, err := os.ReadFile(c.sb.Paths.StateFile()) // #nosec G304 -- test file
	if err != nil {
		t.Fatal(err)
	}
	var st1, st2 struct {
		AppliedRevision int64 `json:"applied_revision"`
		Syncs           int   `json:"syncs"`
	}
	if err := json.Unmarshal(stBefore, &st1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(stAfter, &st2); err != nil {
		t.Fatal(err)
	}
	if st1.AppliedRevision != st2.AppliedRevision || st1.Syncs != st2.Syncs {
		t.Errorf("state.json bookkeeping changed: %+v -> %+v", st1, st2)
	}
	_ = stateBefore
	// Untouched: drift edit, the configs, the override, both duplicate copies.
	for _, chk := range []struct {
		path string
		want []byte
		mode os.FileMode
	}{
		{rules, rulesBefore, rulesMode}, {ocPath, ocBefore, ocMode}, {codexPath, codexBefore, codexMode},
		{c.home(".codex/AGENTS.override.md"), overrideBefore, overrideMode},
		{c.home(".codex/skills/demo/SKILL.md"), dupCodexBefore, dupCodexMode},
		{c.home(".config/opencode/skills/demo/SKILL.md"), dupOCBefore, dupOCMode},
	} {
		got, mode := fileBytesMode(t, chk.path)
		if string(got) != string(chk.want) || mode != chk.mode {
			t.Errorf("%s changed by --fix (mode %04o -> %04o)", chk.path, chk.mode, mode)
		}
	}
	// After --fix: drift, duplicates, override and secrets remain.
	if len(doc.check("managed").findings("drift")) != 1 || len(doc.check("managed").findings("missing")) != 0 {
		t.Errorf("managed after --fix = %+v", doc.check("managed"))
	}
	if len(doc.check("permissions").findings("")) != 0 {
		t.Errorf("permissions after --fix = %+v", doc.check("permissions"))
	}
	// The last report: drift = the rules file; errors include duplicate_id and different_content; 2 secrets;
	// local_skills has other-tool; no secret value and no secret key path in it.
	reports = c.srv.Reports()
	last = reports[len(reports)-1]
	if len(last.Doctor.Drift) != 1 || last.Doctor.Drift[0].Path != "~/.claude/rules/quiver.md" || last.Doctor.Drift[0].Kind != "file" || last.Doctor.Drift[0].Target != "claude-code" {
		t.Errorf("report drift = %+v", last.Doctor.Drift)
	}
	errKinds := map[string]bool{}
	for _, e := range last.Doctor.Errors {
		errKinds[e.Kind] = true
	}
	if !errKinds["duplicate_id"] || !errKinds["different_content"] {
		t.Errorf("report errors = %+v, want duplicate_id and different_content", last.Doctor.Errors)
	}
	if last.Doctor.PlainTextSecrets == nil || *last.Doctor.PlainTextSecrets != 2 {
		t.Errorf("report plain_text_secrets = %v, want 2", last.Doctor.PlainTextSecrets)
	}
	foundLocal := false
	for _, id := range last.LocalSkills {
		if id == "other-tool" {
			foundLocal = true
		}
	}
	if !foundLocal {
		t.Errorf("report local_skills = %v, want other-tool", last.LocalSkills)
	}
	encoded, err := json.Marshal(reports)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{secretOC, secretCodex, "NOTES_TOKEN", "http_headers", "mcp.notes"} {
		if strings.Contains(string(encoded), bad) {
			t.Errorf("the report contains %q:\n%s", bad, encoded)
		}
	}
	if strings.Contains(c.outputs.String(), secretOC) || strings.Contains(c.outputs.String(), secretCodex) {
		t.Errorf("a secret value appeared in the CLI's output")
	}
}

// TestDoctorOffline: with the server down, doctor checks against the cached manifest (warn, source cache, not
// reported); with no cached manifest it exits 2 with {"error": …}.
func TestDoctorOffline(t *testing.T) {
	c := doctorAllTargets(t)
	c.srv.Close()
	out, _, code := c.run("doctor", "--json")
	if code != 0 && code != 1 {
		t.Fatalf("offline doctor: exit %d\n%s", code, out)
	}
	doc := parseDoctor(t, out)
	if doc.Source != "cache" || doc.Reported {
		t.Errorf("offline doctor: source %q reported %v, want cache false", doc.Source, doc.Reported)
	}
	srv := doc.check("server")
	if srv.Status != "warn" || len(srv.Findings) != 2 || srv.Findings[0].Status != "warn" || !strings.Contains(srv.Findings[0].Message, "can't reach the server") ||
		!strings.Contains(srv.Findings[0].Message, "nothing reported") || srv.Findings[1].Kind != "cli_version_unchecked" || srv.Findings[1].Status != "info" {
		t.Errorf("offline server check = %+v", srv)
	}
	human, _, code := c.run("doctor")
	if code != 0 && code != 1 {
		t.Fatalf("offline human doctor: exit %d\n%s", code, human)
	}
	if !strings.Contains(human, "Not reported: offline.") {
		t.Errorf("offline human output missing the not-reported line:\n%s", human)
	}
	// No cached manifest: exit 2 with the error shape.
	if err := os.Remove(c.sb.Paths.Manifest()); err != nil {
		t.Fatal(err)
	}
	out, _, code = c.run("doctor", "--json")
	if code != 2 {
		t.Fatalf("offline doctor without cache: exit %d, want 2\n%s", code, out)
	}
	doc = parseDoctor(t, out)
	if doc.Error == "" || !strings.Contains(doc.Error, "no cached manifest") {
		t.Errorf("error = %q, want the no-cached-manifest message", doc.Error)
	}
}

// TestDoctorNotEnrolled: exit 2 with the error shape in JSON and on stderr.
func TestDoctorNotEnrolled(t *testing.T) {
	c := newCLI(t)
	out, _, code := c.run("doctor", "--json")
	if code != 2 || !strings.Contains(out, `"error"`) || !strings.Contains(out, "isn't enrolled") {
		t.Fatalf("not enrolled doctor --json: exit %d\n%s", code, out)
	}
	_, errOut, code := c.run("doctor")
	if code != 2 || !strings.Contains(errOut, "Error:") || !strings.Contains(errOut, "isn't enrolled") {
		t.Fatalf("not enrolled doctor: exit %d, stderr %q", code, errOut)
	}
}

// TestDoctorRevoked: a revoked machine is wiped and doctor exits 2.
func TestDoctorRevoked(t *testing.T) {
	c := doctorAllTargets(t)
	secret := filepath.Join(c.sb.Paths.Secrets(), "api-key")
	c.sb.WriteFile(t, secret, "fake-secret-value")
	if err := c.kc.Set("secret/api-key", []byte("fake-secret-value")); err != nil {
		t.Fatal(err)
	}
	c.srv.Revoke()
	out, _, code := c.run("doctor", "--json")
	if code != 2 {
		t.Fatalf("revoked doctor: exit %d, want 2\n%s", code, out)
	}
	doc := parseDoctor(t, out)
	if !strings.Contains(doc.Error, "revoked") {
		t.Errorf("error = %q, want the revoked message", doc.Error)
	}
	if accts, _ := c.kc.List(); len(accts) != 0 {
		t.Fatalf("keychain items left after revocation: %v", accts)
	}
	if _, err := os.Stat(c.sb.Paths.Secrets()); !os.IsNotExist(err) {
		t.Fatal("secrets directory left after revocation")
	}
	// Files quiver wrote for the agent tools stay.
	if _, err := os.Lstat(c.home(".claude/rules/quiver.md")); err != nil {
		t.Errorf("a managed file was removed by the revocation wipe: %v", err)
	}
}

// TestDoctorNoReport: --no-report sends nothing to the server.
func TestDoctorNoReport(t *testing.T) {
	c := doctorAllTargets(t)
	before := len(c.srv.Reports())
	out, _, code := c.run("doctor", "--no-report", "--json")
	if code != 0 {
		t.Fatalf("doctor --no-report: exit %d\n%s", code, out)
	}
	doc := parseDoctor(t, out)
	if doc.Reported {
		t.Errorf("reported = true with --no-report")
	}
	if after := len(c.srv.Reports()); after != before {
		t.Errorf("--no-report sent %d reports", after-before)
	}
	human, _, _ := c.run("doctor", "--no-report")
	if !strings.Contains(human, "Not reported (--no-report).") {
		t.Errorf("human output missing the no-report line:\n%s", human)
	}
}

// TestDoctorLock: a held sync.lock is a warn; --fix says a sync is running and changes nothing.
func TestDoctorLock(t *testing.T) {
	c := doctorAllTargets(t)
	unlock, err := fsx.Lock(c.sb.Paths.Lock())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	out, _, code := c.run("doctor", "--json")
	if code != 0 {
		t.Fatalf("doctor with the lock held: exit %d\n%s", code, out)
	}
	doc := parseDoctor(t, out)
	l := doc.check("lock")
	if l.Status != "warn" || len(l.Findings) != 1 || l.Findings[0].Kind != "sync_running" || l.Findings[0].Message != "a sync is running now; results may change" {
		t.Errorf("lock check = %+v", l)
	}
	// --fix while the lock is held: fix_errors has the message and nothing is changed.
	if err := os.Remove(c.home(".claude/skills/demo")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(c.sb.Paths.StateFile(), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _, code = c.run("doctor", "--fix", "--json")
	if code != 1 {
		t.Fatalf("doctor --fix with the lock held: exit %d, want 1 (problems remain)\n%s", code, out)
	}
	doc = parseDoctor(t, out)
	if len(doc.FixErrors) != 1 || doc.FixErrors[0] != "a sync is running; run quiver doctor --fix again when it's done" || len(doc.Fixed) != 0 {
		t.Errorf("fix_errors %v fixed %+v", doc.FixErrors, doc.Fixed)
	}
	if _, err := os.Lstat(c.home(".claude/skills/demo")); !os.IsNotExist(err) {
		t.Errorf("the missing link was recreated while a sync held the lock")
	}
	if fi, err := os.Lstat(c.sb.Paths.StateFile()); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("state.json was chmodded while a sync held the lock")
	}
}

// leakSecret is a generated fake secret and its random part (the part the leak checks look for).
type leakSecret struct {
	value  string
	random string
}

// doctorSecretsLeakRun runs the whole leak scenario on a fresh all-targets CLI: a generated fake secret of every
// kind in the five config files, then doctor, doctor --json, doctor --fix, doctor --json --fix and a malformed
// settings.json holding a secret. It returns every byte written or sent (CLI output, the files under the state
// directory, the cached manifest and the reports), every finding of the secrets check in the doctor --json
// --fix document and in the final document, and the secrets.
func doctorSecretsLeakRun(t *testing.T) (text string, mainFindings, finalFindings []doctorFinding, secs []leakSecret) {
	t.Helper()
	c := doctorAllTargets(t)
	// Distinctive random tail of every value's random part: an upper-case base32 suffix, so a 4-character
	// window of it can be looked for in the outputs.
	suffix := doctorLeakSuffix()
	randPart := func(n int) string {
		if n <= len(suffix) {
			return suffix[len(suffix)-n:]
		}
		return doctorNeutralDraw(func() string { return doctorRand(n-len(suffix)) + suffix })
	}
	qToken := doctorNeutralDraw(func() string { return doctorRandBase32(52-len(suffix)) + suffix })
	sk, pKey, ghp, fTok, glp := randPart(40), randPart(35), randPart(36), randPart(40), randPart(30)
	cloud := strings.ToUpper(randPart(16))
	pemLine := randPart(64)
	bearer := randPart(32)
	basic := randPart(24)
	urlPass := randPart(20)
	hi := doctorNeutralDraw(func() string { return "h" + randPart(39) }) // lower-case first letter, like arg1 and arg2: never an environment variable name
	query := randPart(24)
	jwt := "eyJ" + randPart(16) + ".eyJ" + randPart(16) + "." + randPart(24)
	xox := randPart(30)
	// Command-line argument secrets: random values with the distinctive suffix, no known shape, lower-case
	// first letter (an all-caps value would be an environment variable name to the argument rule).
	arg1 := doctorNeutralDraw(func() string { return "a" + randPart(38) })
	arg2 := doctorNeutralDraw(func() string { return "b" + randPart(38) })
	secs = []leakSecret{
		{"qv_dev_" + qToken, qToken},
		{"sk-proj-" + sk, sk},
		{"AIza" + pKey, pKey},
		{"ghp_" + ghp, ghp},
		{"github_pat_" + fTok, fTok},
		{"glpat-" + glp, glp},
		{"AKIA" + cloud, cloud},
		{"-----BEGIN RSA PRIVATE KEY-----\n" + pemLine + "\n-----END RSA PRIVATE KEY-----\n", pemLine},
		{"Bearer " + bearer, bearer},
		{"Basic " + basic, basic},
		{"https://user:" + urlPass + "@host.example/x", urlPass},
		{hi, hi},
		{"https://example.com/cb?token=" + query, query},
		{jwt, jwt},
		{"xoxb-" + xox, xox},
		{arg1, arg1},
		{arg2, arg2},
	}
	v := func(i int) string { return secs[i].value }
	ocJSON := `{"command":["npx","-y","srv","--api-key","` + v(15) + `","--token=` + v(16) + `"],"mcp":{"a":{"environment":{"NOTES_TOKEN":"` + v(1) + `"}},"b":{"headers":{"Authorization":"` + v(8) + `"}}}}`
	ocJSONC := `{"mcp":{"c":{"environment":{"TOKEN":"` + v(0) + `"}}},"k":"` + v(2) + `","u":"` + v(12) + `"}`
	claudeJSON := `{"mcpServers":{"x":{"env":{"Y":"` + v(3) + `"},"Authorization":"` + v(11) + `"}}}`
	settings := `{"env":{"H":"` + v(9) + `"},"jwt":"` + v(13) + `"}`
	codexTOML := "[a]\nu = \"" + v(4) + "\"\nv = \"" + v(5) + "\"\nw = \"" + v(14) + "\"\nk = " + "'''" + v(7) + "'''" +
		"\ndsn = \"" + v(10) + "\"\ncloud = \"" + v(6) + "\"\n"
	paths := map[string]string{
		c.home(".config/opencode/opencode.json"):  ocJSON,
		c.home(".config/opencode/opencode.jsonc"): ocJSONC,
		c.home(".claude.json"):                    claudeJSON,
		c.home(".claude/settings.json"):           settings,
		c.home(".codex/config.toml"):              codexTOML,
	}
	for p, content := range paths {
		c.sb.WriteFile(t, p, content)
	}
	var mainDoc doctorDoc
	for _, args := range [][]string{{"doctor"}, {"doctor", "--json"}, {"doctor", "--fix"}, {"doctor", "--json", "--fix"}} {
		out, errOut, code := c.run(args...)
		if code != 1 {
			t.Fatalf("%v: exit %d, want 1\n%s%s", args, code, out, errOut)
		}
		if args[len(args)-1] == "--json" {
			mainDoc = parseDoctor(t, out)
		}
	}
	// A malformed config holding a secret: the error must not quote it.
	bad := `{"env": {"API_KEY": "` + v(1) + `" "broken"}`
	c.sb.WriteFile(t, c.home(".claude/settings.json"), bad)
	out, errOut, code := c.run("doctor", "--json")
	if code != 1 {
		t.Fatalf("malformed config doctor: exit %d\n%s%s", code, out, errOut)
	}
	finalDoc := parseDoctor(t, out)
	mainFindings = mainDoc.check("secrets").Findings
	finalFindings = finalDoc.check("secrets").Findings

	// Collect everything that could hold a value.
	var blobs []string
	blobs = append(blobs, c.outputs.String())
	_ = filepath.WalkDir(c.sb.Paths.StateDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if b, err := os.ReadFile(p); err == nil { // #nosec G304 -- test sandbox
			blobs = append(blobs, string(b))
		}
		return nil
	})
	if b, err := os.ReadFile(c.sb.Paths.Manifest()); err == nil {
		blobs = append(blobs, string(b))
	}
	if rep, err := json.Marshal(c.srv.Reports()); err == nil {
		blobs = append(blobs, string(rep))
	}
	return maskTimestamps(strings.Join(blobs, "\n\x00\n")), mainFindings, finalFindings, secs
}

// doctorRandBase32 returns n random upper-case base32 characters (A-Z, 2-7).
func doctorRandBase32(n int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	var b strings.Builder
	maxN := big.NewInt(int64(len(alphabet)))
	for range n {
		v, err := rand.Int(rand.Reader, maxN)
		if err != nil {
			panic(err)
		}
		b.WriteByte(alphabet[v.Int64()])
	}
	return b.String()
}

// secretKinds are all the kind sentences the scanner reports for a plain_text_secret finding.
var secretKinds = map[string]bool{
	doctor.KindQuiverToken: true, doctor.KindAPIKey: true, doctor.KindAccessToken: true, doctor.KindCloudKey: true,
	doctor.KindPrivateKey: true, doctor.KindBearerHeader: true, doctor.KindBasicAuth: true, doctor.KindURLCredential: true,
	doctor.KindJWT: true, doctor.KindURLQuery: true, doctor.KindArgument: true, doctor.KindHighEntropy: true,
}

func TestDoctorSecretsLeak(t *testing.T) {
	baseline, _, _, _ := doctorSecretsLeakRun(t)
	text, mainFindings, finalFindings, secs := doctorSecretsLeakRun(t)

	// Every plain_text_secret finding: the kind sentence, a known key path and the fix text; and the whole list
	// equals the expected one (sorted by file, then key path).
	type wantFinding struct{ path, key, message string }
	want := []wantFinding{
		{"~/.claude.json", "mcpServers.x.Authorization", doctor.KindHighEntropy},
		{"~/.claude.json", "mcpServers.x.env.Y", doctor.KindAccessToken},
		{"~/.claude/settings.json", "env.H", doctor.KindBasicAuth},
		{"~/.claude/settings.json", "jwt", doctor.KindJWT},
		{"~/.codex/config.toml", "a.cloud", doctor.KindCloudKey},
		{"~/.codex/config.toml", "a.dsn", doctor.KindURLCredential},
		{"~/.codex/config.toml", "a.k", doctor.KindPrivateKey},
		{"~/.codex/config.toml", "a.u", doctor.KindAccessToken},
		{"~/.codex/config.toml", "a.v", doctor.KindAccessToken},
		{"~/.codex/config.toml", "a.w", doctor.KindAccessToken},
		{"~/.config/opencode/opencode.json", "command.#4", doctor.KindArgument},
		{"~/.config/opencode/opencode.json", "command.#5", doctor.KindArgument},
		{"~/.config/opencode/opencode.json", "mcp.a.environment.NOTES_TOKEN", doctor.KindAPIKey},
		{"~/.config/opencode/opencode.json", "mcp.b.headers.Authorization", doctor.KindBearerHeader},
		{"~/.config/opencode/opencode.jsonc", "k", doctor.KindAPIKey},
		{"~/.config/opencode/opencode.jsonc", "mcp.c.environment.TOKEN", doctor.KindQuiverToken},
		{"~/.config/opencode/opencode.jsonc", "u", doctor.KindURLQuery},
	}
	assertPlain := func(name string, got []doctorFinding, want []wantFinding) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s plain_text_secret findings = %d, want %d:\n%+v", name, len(got), len(want), got)
		}
		for i, w := range want {
			f := got[i]
			if f.Status != "problem" || f.Kind != "plain_text_secret" || f.Path != w.path || f.KeyPath != w.key ||
				f.Message != w.message || f.Fix != doctor.SecretFix || f.Target != "" || f.ItemKind != "" || f.Fixable {
				t.Errorf("%s finding %d = %+v, want %s %s %q with SecretFix and nothing else", name, i, f, w.path, w.key, w.message)
			}
			if !secretKinds[f.Message] {
				t.Errorf("%s finding %d message %q is not a kind sentence", name, i, f.Message)
			}
		}
	}

	// The main document (doctor --json --fix, before the malformed config): the secrets check holds exactly the
	// 17 plain_text_secret findings (including the two command-line arguments) and nothing else.
	assertPlain("main", mainFindings, want)

	// The final document: settings.json is now malformed, so its two findings are gone and one unreadable_config
	// warning for it comes first; the other 15 plain_text_secret findings are unchanged, and nothing else.
	expected := make([]wantFinding, 0, len(want))
	for _, w := range want {
		if w.path != "~/.claude/settings.json" {
			expected = append(expected, w)
		}
	}
	if len(finalFindings) != 1+len(expected) {
		t.Fatalf("final secrets check has %d findings, want %d (one unreadable_config and %d plain_text_secret):\n%+v", len(finalFindings), 1+len(expected), len(expected), finalFindings)
	}
	un := finalFindings[0]
	if un.Status != "warn" || un.Kind != "unreadable_config" || un.Path != "~/.claude/settings.json" || un.Message != "isn't valid JSON" ||
		un.Target != "" || un.ItemKind != "" || un.KeyPath != "" || un.Fix != "" || un.Fixable {
		t.Errorf("final first finding = %+v, want the unreadable_config warning for ~/.claude/settings.json", un)
	}
	assertPlain("final", finalFindings[1:], expected)

	// Leak checks against the baseline text (same steps with different values).
	for _, sv := range secs {
		if strings.Contains(text, sv.value) {
			t.Fatalf("a secret value leaked into the output, a report or the state directory")
		}
		for i := 0; i+4 <= len(sv.random); i++ {
			w := sv.random[i : i+4]
			if allDigits(w) || strings.Contains(baseline, w) {
				continue
			}
			if strings.Contains(text, w) {
				t.Fatalf("a 4-byte window of a secret's random part leaked into the output, a report or the state directory")
			}
		}
		if last := sv.value[len(sv.value)-4:]; !allDigits(last) && !strings.Contains(baseline, last) && strings.Contains(text, last) {
			t.Fatalf("the last 4 characters of a secret leaked into the output, a report or the state directory")
		}
	}
}

// TestUnquotedSecretNeverLeaks: an unquoted fake secret in the synced opencode.json makes it invalid JSON. The
// syntax error is reported by its line and column only: the value (or any window of its random part, up to 4
// characters before the end) appears in no output, no report and no file under the state directory, for doctor,
// doctor --json and sync.
func TestUnquotedSecretNeverLeaks(t *testing.T) {
	c := doctorAllTargets(t)
	ocPath := c.home(".config/opencode/opencode.json")
	// Distinctive random suffix: the random part is base62 with an upper-case base32 tail at the end.
	random := doctorRand(16) + strings.ToUpper(doctorRand(24))
	secret := "sk-proj-" + random
	if err := os.WriteFile(ocPath, []byte("{\n  \"apiKey\": "+secret+"\n}\n"), 0o644); err != nil { // #nosec G306 -- test config
		t.Fatal(err)
	}
	const wantPos = " (line 2, column 13)"

	// doctor: human then --json; both exit 1.
	out, errOut, code := c.run("doctor")
	if code != 1 {
		t.Fatalf("doctor: exit %d\n%s%s", code, out, errOut)
	}
	if !strings.Contains(out, "isn't valid JSON or JSONC"+wantPos) {
		t.Errorf("doctor output lacks the position-only message:\n%s", out)
	}
	outJSON, errJSON, code := c.run("doctor", "--json")
	if code != 1 {
		t.Fatalf("doctor --json: exit %d\n%s%s", code, outJSON, errJSON)
	}
	doc := parseDoctor(t, outJSON)
	errs := doc.check("managed").findings("error")
	wantMsg := ocPath + ": reading instructions[]: the file isn't valid JSON or JSONC" + wantPos
	if len(errs) != 1 || errs[0].Status != "problem" || errs[0].Target != "opencode" || errs[0].ItemKind != "config-edit" ||
		errs[0].KeyPath != "instructions[]" || errs[0].Message != wantMsg {
		t.Errorf("managed error finding = %+v, want message %q", errs, wantMsg)
	}

	// sync: the same error is reported, not the value.
	syncOut, syncErr, code := c.run("sync", "--yes")
	if code == 0 || !strings.Contains(syncOut+syncErr, "isn't valid JSON or JSONC"+wantPos) {
		t.Errorf("sync (exit %d) lacks the position-only message:\n%s%s", code, syncOut, syncErr)
	}
	_, errSync, _ := c.run("sync", "--yes")

	// The report carries the error with the home directory shortened to ~, never the absolute home path.
	reports := c.srv.Reports()
	foundReportErr := false
	for _, rp := range reports {
		for _, it := range rp.Doctor.Errors {
			if it.Kind == "config-edit" && strings.Contains(it.Message, "isn't valid JSON or JSONC"+wantPos) {
				foundReportErr = true
				if strings.Contains(it.Message, c.sb.Paths.Home) || !strings.Contains(it.Message, "~/.config/opencode/opencode.json") {
					t.Errorf("report message doesn't shorten home: %q", it.Message)
				}
			}
		}
	}
	if !foundReportErr {
		t.Errorf("no report carried the managed error finding")
	}

	// Nothing holds the value, any 8-byte window of its random part, or its last 4 characters.
	var blobs []string
	blobs = append(blobs, c.outputs.String())
	if rep, err := json.Marshal(c.srv.Reports()); err == nil {
		blobs = append(blobs, string(rep))
	}
	_ = filepath.WalkDir(c.sb.Paths.StateDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if b, err := os.ReadFile(p); err == nil { // #nosec G304 -- test sandbox
			blobs = append(blobs, string(b))
		}
		return nil
	})
	blobs = append(blobs, errSync)
	for _, blob := range blobs {
		blob = maskTimestamps(blob)
		if strings.Contains(blob, secret) {
			t.Fatalf("the secret value leaked into the output, a report or the state directory")
		}
		for i := 0; i+8 <= len(random); i++ {
			if strings.Contains(blob, random[i:i+8]) {
				t.Fatalf("an 8-byte window of the secret's random part leaked into the output, a report or the state directory")
			}
		}
		if last := random[len(random)-4:]; !allDigits(last) && strings.Contains(blob, last) {
			t.Fatalf("the last 4 characters of the secret leaked into the output, a report or the state directory")
		}
	}
}

// TestDoctorFixWithoutSyncLeavesNoState: an enrolled machine that never synced, doctor --fix: nothing to
// repair, so state.json isn't created.
func TestDoctorFixWithoutSyncLeavesNoState(t *testing.T) {
	c := newCLI(t)
	c.allTargets = true
	c.sb.WriteFile(t, c.home(".config/opencode/opencode.json"), "{\n  \"theme\": \"dark\"\n}\n")
	if err := os.MkdirAll(c.home(".claude/rules"), 0o750); err != nil {
		t.Fatal(err)
	}
	c.sb.WriteFile(t, c.home(".codex/AGENTS.md"), "# my codex notes\n")
	c.sb.WriteFile(t, c.home(".agents/skills/other-tool/SKILL.md"), "theirs\n")
	tree := c.srv.AddTree(map[string]string{"SKILL.md": "---\nname: demo\ndescription: d\n---\nBody\n"})
	c.srv.SetManifest(manifest.Manifest{
		Revision: 1, Profile: "personal",
		Targets: []string{manifest.TargetOpenCode, manifest.TargetClaudeCode, manifest.TargetCodex},
		Skills:  []manifest.Skill{{ID: "demo", Origin: "own", Version: 1, Tree: tree}},
		Instructions: map[string][]string{
			manifest.TargetOpenCode: {c.srv.AddBlob([]byte("Be kind.\n"))}, manifest.TargetClaudeCode: {c.srv.AddBlob([]byte("Be kind.\n"))},
			manifest.TargetCodex: {c.srv.AddBlob([]byte("Be kind.\n"))}, manifest.TargetAgents: {c.srv.AddBlob([]byte("Be kind.\n"))},
		},
	})
	c.srv.ApproveAfterPolls = 1
	c.mustRun("enroll", c.srv.URL, "--label", "test")
	out, errOut, code := c.run("doctor", "--fix", "--json")
	if code != 0 && code != 1 {
		t.Fatalf("doctor --fix before any sync: exit %d\n%s%s", code, out, errOut)
	}
	if len(parseDoctor(t, out).Fixed) != 0 {
		t.Errorf("fixed = %+v, want none", parseDoctor(t, out).Fixed)
	}
	if _, err := os.Lstat(c.sb.Paths.StateFile()); !os.IsNotExist(err) {
		t.Fatalf("state.json was created by doctor --fix before any sync: %v", err)
	}
}

// timestampRE matches the RFC 3339 times quiver writes (state.json, the manifest cache, reports).
var timestampRE = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)

// maskTimestamps replaces every RFC 3339 time with a fixed placeholder before the leak checks. Times differ
// from run to run, so a baseline can't exclude them, and a 4-character window of a generated secret can match
// one by chance ("725Z" in "…592725Z"): that's a coincidence in the test's own text, not a leak.
func maskTimestamps(s string) string { return timestampRE.ReplaceAllString(s, "<time>") }

// doctorLeakSuffix returns the distinctive 24-character upper-case base32 suffix the leak fixture's values
// share, drawn again when it holds a placeholder word (which would make every value a placeholder).
func doctorLeakSuffix() string {
	return doctorNeutralDraw(func() string { return doctorRandBase32(24) })
}

// doctorNeutralDraw draws gen until its value is neutral filler to the scanner: none of its placeholder words
// ("your", "example", "changeme", "placeholder", "xxxx", "replace", compared lower-case; by chance about 2.5 in
// 100,000 random parts, which the scanner then rightly skips: the rare "16 findings, want 17"), and no prefix of
// a shape plain alphanumeric text can start. Such a draw would make the fixture expect the wrong finding, so it's
// drawn again. The scanner side is covered by doctor's TestClassifyProperty.
func doctorNeutralDraw(gen func() string) string {
	for {
		s := gen()
		lower, clean := strings.ToLower(s), true
		for _, w := range []string{"your", "example", "changeme", "placeholder", "xxxx", "replace"} {
			if strings.Contains(lower, w) {
				clean = false
			}
		}
		// The only known shapes plain alphanumeric text can start (the others need "_", "-" or "."): a cloud key
		// prefix in a 20-character part, say, which the scanner would rightly report as a cloud key instead.
		for _, p := range []string{"AKIA", "ASIA", "AIza"} {
			if strings.Contains(s, p) {
				clean = false
			}
		}
		if clean {
			return s
		}
	}
}

// allDigits reports whether s is only digits. Such a window of a generated secret isn't distinctive: the test's
// own text holds run-specific numbers (temp directory names in paths, server ports) that a baseline run can't
// exclude, so a 4-digit window can match one by chance. Every window with a letter is still checked.
func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}
