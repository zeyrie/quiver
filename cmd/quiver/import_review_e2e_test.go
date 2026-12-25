package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/importer"
)

// The review's scenarios for the switch-over (QVR-10), each on its own machine against one real server.

// profileFragments counts the instruction fragments in a profile, through the console.
func profileFragments(t *testing.T, rs *realServer, profile string) int {
	t.Helper()
	var items struct {
		Items []struct {
			Kind string `json:"kind"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rs.console("GET", "/profiles/"+profile+"/items", nil), &items); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, it := range items.Items {
		if it.Kind == "instruction_fragment" {
			n++
		}
	}
	return n
}

// A CLAUDE.md in another encoding than UTF-8 can't come back byte for byte from the library: import skips it,
// and the switch-over never retires it.
func TestImportSkipsNonUTF8Instructions(t *testing.T) {
	rs := newRealServer(t)
	rs.profile()
	var outputs strings.Builder
	m := rs.machine(t, &outputs)
	m.grantProfile = "latin"
	latin1 := "# R\xe8gles\n\nR\xe9ponds en fran\xe7ais.\n"
	m.sb.WriteFile(t, m.home(".claude/CLAUDE.md"), latin1)
	m.sb.WriteFile(t, m.home(".agents/skills/solo/SKILL.md"), "---\nname: solo\ndescription: Solo\n---\nSolo\n")
	m.enroll("personal")

	o := m.mustRun(false, "", "import", "--yes", "--profile", "latin")
	if !strings.Contains(o, "~/.claude/CLAUDE.md: not UTF-8; save it as UTF-8 and run import again") || strings.Contains(o, "retired  instructions") {
		t.Fatalf("import: %s", o)
	}
	if got := m.sb.ReadFile(t, m.home(".claude/CLAUDE.md")); got != latin1 {
		t.Fatalf("CLAUDE.md changed: %q", got)
	}
	if n := profileFragments(t, rs, "latin"); n != 0 {
		t.Fatalf("%d fragments imported from a non-UTF-8 file", n)
	}
	m.mustRun(false, "", "sync", "--yes", "--adopt")
	if got := m.sb.ReadFile(t, m.home(".claude/CLAUDE.md")); got != latin1 {
		t.Fatalf("sync changed CLAUDE.md: %q", got)
	}
}

// import --no-sync, then an edit to CLAUDE.md, then sync --adopt: CLAUDE.md is kept and reported once with the
// duplicates warning, and sync stops asking. A second import replaces import's earlier fragments for Claude Code
// (no duplicates; Codex keeps its own copies), and its switch-over retires CLAUDE.md since the rendering matches.
func TestImportEditThenReimport(t *testing.T) {
	rs := newRealServer(t)
	rs.profile()
	var outputs strings.Builder
	m := rs.machine(t, &outputs)
	m.grantProfile = "edit"
	original := "# A\n\nOne.\n\n# B\n\nTwo.\n"
	edited := "# A\n\nOne.\n\n# B\n\nTwo, edited.\n"
	m.sb.WriteFile(t, m.home(".claude/CLAUDE.md"), original)
	m.sb.WriteFile(t, m.home(".codex/AGENTS.md"), original)
	m.sb.WriteFile(t, m.home(".config/opencode/opencode.json"), "{}\n") // OpenCode is set up, without an AGENTS.md
	m.enroll("personal")

	m.mustRun(false, "", "import", "--yes", "--no-sync", "--profile", "edit")
	if n := profileFragments(t, rs, "edit"); n != 2 {
		t.Fatalf("first import: %d fragments, want 2 shared", n)
	}
	m.sb.WriteFile(t, m.home(".claude/CLAUDE.md"), edited)

	o := m.mustRun(false, "", "sync", "--yes", "--adopt")
	for _, want := range []string{
		"kept     instructions (~/.claude/CLAUDE.md): changed since it was imported",
		"retired  instructions (~/.codex/AGENTS.md)",
		"Claude Code now reads these instructions twice: quiver's and ~/.claude/CLAUDE.md. Delete ~/.claude/CLAUDE.md, or run quiver import again after undoing your edit.",
	} {
		if !strings.Contains(o, want) {
			t.Fatalf("sync --adopt: missing %q in\n%s", want, o)
		}
	}
	if j, err := journalOf(m); err != nil || j.Pending != nil {
		t.Fatalf("journal after the kept retirement = %+v, %v", j, err)
	}
	// CLAUDE.md is kept, so OpenCode gets the placeholder that keeps it from reading CLAUDE.md as well.
	if got := m.sb.ReadFile(t, m.home(".config/opencode/AGENTS.md")); !strings.Contains(got, "placeholder") {
		t.Fatalf("OpenCode placeholder: %q", got)
	}
	// Reported once: the next sync neither asks nor warns again.
	if o := m.mustRun(false, "", "sync", "--yes", "--adopt"); strings.Contains(o, "twice") || strings.Contains(o, "retire") {
		t.Fatalf("second sync: %s", o)
	}
	codexBefore := m.sb.ReadFile(t, m.home(".codex/AGENTS.md"))

	o = m.mustRun(false, "", "import", "--yes", "--profile", "edit")
	for _, want := range []string{
		"Replaced 2 fragments an earlier import put in the profile (they stay in your library); 2 copies kept for tools not imported again.",
		"retired  instructions (~/.claude/CLAUDE.md)",
	} {
		if !strings.Contains(o, want) {
			t.Fatalf("re-import: missing %q in\n%s", want, o)
		}
	}
	if n := profileFragments(t, rs, "edit"); n != 4 {
		t.Fatalf("after the re-import: %d fragments, want 2 for Claude Code and OpenCode and 2 copies for Codex", n)
	}
	renderedFor(t, []byte(m.sb.ReadFile(t, m.home(".claude/rules/quiver.md"))), edited, "edit")
	// Codex reads the same text (only the header's revision moves on).
	withoutHeader := func(s string) string {
		var keep []string
		for _, line := range strings.Split(s, "\n") {
			if !strings.HasPrefix(line, "<!-- Managed by quiver") {
				keep = append(keep, line)
			}
		}
		return strings.Join(keep, "\n")
	}
	if codexAfter := m.sb.ReadFile(t, m.home(".codex/AGENTS.md")); withoutHeader(codexAfter) != withoutHeader(codexBefore) {
		t.Fatalf("Codex's instructions changed:\nbefore %q\n after %q", codexBefore, codexAfter)
	}
	if _, err := os.Lstat(m.home(".claude/CLAUDE.md")); !os.IsNotExist(err) {
		t.Fatalf("CLAUDE.md still there: %v", err)
	}
	if _, err := os.Lstat(m.home(".config/opencode/AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("the OpenCode placeholder outlived CLAUDE.md: %v", err)
	}

	// Idempotent: nothing more to import, and the profile is unchanged.
	if o := m.mustRun(false, "", "import", "--yes", "--profile", "edit"); !strings.Contains(o, "Nothing to import") {
		t.Fatalf("third import: %s", o)
	}
	if n := profileFragments(t, rs, "edit"); n != 4 {
		t.Fatalf("after the third import: %d fragments", n)
	}
}

// When quiver's replacement fails to apply, nothing it would replace is retired, and the next sync finishes it.
func TestImportFailedApplyRetiresNothing(t *testing.T) {
	rs := newRealServer(t)
	rs.profile()
	var outputs strings.Builder
	m := rs.machine(t, &outputs)
	m.grantProfile = "fails"
	m.sb.WriteFile(t, m.home(".claude/CLAUDE.md"), "# Rules\n\nKeep me.\n")
	m.sb.WriteFile(t, m.home(".claude/rules"), "a file where quiver needs a directory\n") // the injected failure
	m.enroll("personal")

	o, code := m.run(false, "", "import", "--yes", "--profile", "fails")
	if code == 0 || !strings.Contains(o, "not retired, because quiver's claude-code files didn't apply") {
		t.Fatalf("import (exit %d): %s", code, o)
	}
	if got := m.sb.ReadFile(t, m.home(".claude/CLAUDE.md")); got != "# Rules\n\nKeep me.\n" {
		t.Fatalf("CLAUDE.md: %q", got)
	}
	j, err := journalOf(m)
	if err != nil || j.Pending == nil || len(j.Pending.Retire) != 1 || j.Pending.Retire[0].Path != m.home(".claude/CLAUDE.md") {
		t.Fatalf("journal = %+v, %v", j, err)
	}

	if err := os.Remove(m.home(".claude/rules")); err != nil {
		t.Fatal(err)
	}
	if o := m.mustRun(false, "", "sync", "--yes", "--adopt"); !strings.Contains(o, "retired  instructions (~/.claude/CLAUDE.md)") {
		t.Fatalf("sync after the fix: %s", o)
	}
	if j, err := journalOf(m); err != nil || j.Pending != nil {
		t.Fatalf("journal after the fix = %+v, %v", j, err)
	}
}

// Every original import replaced is kept for good; quiver status says so, and unenroll --restore puts them all
// back byte for byte. The switch-over's preview doesn't list the OpenCode placeholder it won't write.
func TestImportUnenrollRestoresOriginals(t *testing.T) {
	rs := newRealServer(t)
	rs.profile()
	var outputs strings.Builder
	m := rs.machine(t, &outputs)
	m.grantProfile = "restore"
	files := map[string]string{
		".claude/CLAUDE.md":                         "# Mine\n\nKeep this exactly.",
		".codex/AGENTS.md":                          "# Codex\n\nSandbox rules.\n",
		".agents/skills/kappa/SKILL.md":             "---\nname: kappa\ndescription: Kappa\n---\nKappa\n",
		".codex/skills/lambda/SKILL.md":             "---\nname: lambda\ndescription: Lambda\n---\nLambda\n",
		".codex/skills/lambda/scripts/go.sh":        "#!/bin/sh\necho lambda\n",
		".config/opencode/skills/mu/SKILL.md":       "---\nname: mu\ndescription: Mu\n---\nMu\n",
		".config/opencode/opencode.json":            "{}\n",
		".agents/skills/repo/SKILL.md":              "---\nname: repo\ndescription: Repo\n---\nRepo\n",
		".agents/skills/repo/.git/HEAD":             "ref: refs/heads/main\n",
		".config/opencode/skills/repo/SKILL.md":     "---\nname: repo\ndescription: Repo\n---\nOther repo\n",
		".config/opencode/skills/repo/notes/one.md": "one\n",
	}
	for rel, s := range files {
		m.sb.WriteFile(t, m.home(rel), s)
	}
	if err := os.Chmod(m.home(".codex/skills/lambda/scripts/go.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	m.enroll("personal")

	o := m.mustRun(false, "", "import", "--yes", "--profile", "restore")
	if strings.Contains(o, "AGENTS.md placeholder") {
		t.Fatalf("the preview lists the placeholder that isn't written:\n%s", o)
	}
	for _, want := range []string{
		"repo                         ~/.agents/skills/repo: kept: has a .git directory",
		"kept: another copy (~/.agents/skills/repo) has a .git directory",
		"retired  instructions (~/.claude/CLAUDE.md)", "retired  skill lambda (~/.codex/skills/lambda)",
	} {
		if !strings.Contains(o, want) {
			t.Fatalf("import: missing %q in\n%s", want, o)
		}
	}
	if _, err := os.Lstat(m.home(".config/opencode/AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("placeholder written although CLAUDE.md is gone: %v", err)
	}
	for _, rel := range []string{".agents/skills/repo/.git/HEAD", ".config/opencode/skills/repo/notes/one.md"} {
		if got := m.sb.ReadFile(t, m.home(rel)); got != files[rel] {
			t.Fatalf("%s touched: %q", rel, got)
		}
	}
	if link, err := os.Readlink(m.home(".agents/skills/kappa")); err != nil || link != m.sb.Paths.SkillDir("kappa") {
		t.Fatalf("kappa: %q %v", link, err)
	}
	if o := m.mustRun(false, "", "status"); !strings.Contains(o, "Originals: 5 files and skills quiver import replaced are kept; quiver unenroll can put them back.") {
		t.Fatalf("status: %s", o)
	}

	// Review round 4, S2: every backup and restore-record copy is private, whatever the original's mode.
	for _, dir := range []string{m.sb.Paths.Backups(), filepath.Join(m.sb.Paths.StateDir, importer.OriginalsDir)} {
		n := 0
		if err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			fi, err := d.Info()
			if err != nil {
				return err
			}
			switch {
			case fi.Mode()&os.ModeSymlink != 0:
			case fi.IsDir() && fi.Mode().Perm() != 0o700, !fi.IsDir() && fi.Mode().Perm() != 0o600:
				t.Errorf("%s is %v", p, fi.Mode())
			default:
				n++
			}
			return nil
		}); err != nil || n < 5 {
			t.Fatalf("walking %s: %v (%d entries)", dir, err, n)
		}
	}

	// Without a terminal, unenroll needs to be told; nothing changes until it is.
	if o, code := m.run(false, "", "unenroll", "--yes"); code == 0 || !strings.Contains(o, "--restore") {
		t.Fatalf("unenroll without --restore/--no-restore (exit %d): %s", code, o)
	}
	o = m.mustRun(false, "", "unenroll", "--yes", "--restore")
	if strings.Count(o, "  restored ") != 5 {
		t.Fatalf("unenroll --restore: %s", o)
	}
	for rel, want := range files {
		if got := m.sb.ReadFile(t, m.home(rel)); got != want {
			t.Errorf("%s not restored byte for byte: %q", rel, got)
		}
	}
	if fi, err := os.Stat(m.home(".codex/skills/lambda/scripts/go.sh")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("lambda's script isn't 0755 again: %v %v", fi, err)
	}
	if fi, err := os.Lstat(m.home(".agents/skills/kappa")); err != nil || !fi.IsDir() {
		t.Errorf("kappa isn't a directory again: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(m.sb.Paths.StateDir, importer.JournalFile)); !os.IsNotExist(err) {
		t.Errorf("import.json outlived the enrollment: %v", err)
	}
	if rec, err := importer.LoadOriginals(m.sb.Paths.StateDir); err != nil || len(rec.Items) != 0 {
		t.Errorf("restore record after restoring = %+v, %v", rec, err)
	}
}

// Review round 2, B1: a local skill with the ID of a library skill that another profile uses, with other content,
// isn't uploaded (the server refuses an import token a new version of it). Import lists it with the profiles that
// use it, imports the rest, and leaves the local copy where it is.
func TestImportLeavesSkillsOtherProfilesUse(t *testing.T) {
	rs := newRealServer(t)
	rs.profile() // personal includes demo
	var outputs strings.Builder
	m := rs.machine(t, &outputs)
	m.grantProfile = "mine"
	localDemo := "---\nname: demo\ndescription: My own demo\n---\n# Mine\n"
	m.sb.WriteFile(t, m.home(".agents/skills/demo/SKILL.md"), localDemo)
	m.sb.WriteFile(t, m.home(".agents/skills/solo/SKILL.md"), "---\nname: solo\ndescription: Solo\n---\nSolo\n")
	m.enroll("personal")

	// A grant for an existing profile that import didn't create is refused before anything is uploaded.
	m.grantProfile = "personal"
	if o, code := m.run(false, "", "import", "--yes", "--no-sync", "--profile", "personal", "--prefer", "agents"); code == 0 ||
		!strings.Contains(o, `profile "personal" already exists and wasn't created by quiver import on this machine`) {
		t.Fatalf("import into personal (exit %d): %s", code, o)
	}
	m.grantProfile = "mine"

	o := m.mustRun(false, "", "import", "--yes", "--no-sync", "--profile", "mine", "--prefer", "agents")
	want := "not imported: skill demo already exists in your library with different content; it's used by profile(s) personal; " +
		"update it in the console, or rename the local copy and import again"
	if !strings.Contains(o, want) || !strings.Contains(o, "Uploaded: 1 new skill, 0 new versions") {
		t.Fatalf("import: %s", o)
	}
	var demo struct {
		Current struct {
			Version int `json:"version"`
		} `json:"current"`
	}
	if err := json.Unmarshal(rs.console("GET", "/skills/demo", nil), &demo); err != nil || demo.Current.Version != 1 {
		t.Fatalf("demo in the library: %+v %v", demo, err)
	}
	m.mustRun(false, "", "sync", "--yes", "--adopt")
	if got := m.sb.ReadFile(t, m.home(".agents/skills/demo/SKILL.md")); got != localDemo {
		t.Fatalf("the local demo changed: %q", got)
	}
	if _, err := os.Lstat(m.home(".agents/skills/solo")); err != nil {
		t.Fatalf("solo: %v", err)
	}
}

// Review round 4, S1: a switch-over that crashes while retiring Codex's AGENTS.md, after renaming it aside (the
// next sync's apply then writes a block-only AGENTS.md before the retire runs) or after writing the block-only
// file. The next sync --adopt finishes the retire: no hidden copy is left, no duplicates warning, and unenroll
// --restore puts the original back.
func TestImportCodexRetireCrashRecovers(t *testing.T) {
	for _, crash := range []string{"after the rename", "after the block-only write"} {
		t.Run(crash, func(t *testing.T) {
			rs := newRealServer(t)
			rs.profile()
			var outputs strings.Builder
			m := rs.machine(t, &outputs)
			m.grantProfile = "codex"
			const original = "# Codex\n\nSandbox rules.\n"
			m.sb.WriteFile(t, m.home(".codex/AGENTS.md"), original)
			if err := os.Chmod(m.home(".codex/AGENTS.md"), 0o640); err != nil {
				t.Fatal(err)
			}
			m.enroll("personal")
			m.mustRun(false, "", "import", "--yes", "--no-sync", "--profile", "codex")

			hook := func(aside string) {
				if strings.Contains(filepath.Base(aside), "AGENTS.md") {
					panic("crash")
				}
			}
			if crash == "after the rename" {
				m.afterRetireRename = hook
			} else {
				m.afterRetireLeave = hook
			}
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("the sync didn't crash")
					}
				}()
				m.run(false, "", "sync", "--yes", "--adopt")
			}()
			m.afterRetireRename, m.afterRetireLeave = nil, nil
			asides := func() []string {
				got, err := filepath.Glob(m.home(".codex/.AGENTS.md.quiver-retire-*"))
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			if len(asides()) != 1 {
				t.Fatalf("after the crash: renamed copies = %v, want 1", asides())
			}

			o := m.mustRun(false, "", "sync", "--yes", "--adopt")
			if !strings.Contains(o, "retired  instructions (~/.codex/AGENTS.md)") || strings.Contains(o, "twice") || strings.Contains(o, "kept") {
				t.Fatalf("sync after the crash:\n%s", o)
			}
			if left := asides(); len(left) != 0 {
				t.Fatalf("renamed copies left: %v", left)
			}
			agents := m.sb.ReadFile(t, m.home(".codex/AGENTS.md"))
			if !strings.HasPrefix(agents, "<!-- quiver:begin -->\n") || !strings.HasSuffix(agents, "<!-- quiver:end -->\n") {
				t.Fatalf("AGENTS.md after the switch-over: %q", agents)
			}
			if o := m.mustRun(false, "", "sync", "--yes"); strings.Contains(o, "twice") || strings.Contains(o, "retire") {
				t.Fatalf("the next sync still mentions the switch-over:\n%s", o)
			}

			o = m.mustRun(false, "", "unenroll", "--yes", "--restore")
			if !strings.Contains(o, "restored ~/.codex/AGENTS.md") {
				t.Fatalf("unenroll:\n%s", o)
			}
			if got := m.sb.ReadFile(t, m.home(".codex/AGENTS.md")); got != original {
				t.Fatalf("restored AGENTS.md = %q", got)
			}
			if fi, err := os.Stat(m.home(".codex/AGENTS.md")); err != nil || fi.Mode().Perm() != 0o640 {
				t.Fatalf("restored mode: %v %v", fi, err)
			}
		})
	}
}
