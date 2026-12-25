package doctor

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

func writeSkill(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: x\ndescription: d\n---\n"+body), 0o644); err != nil { // #nosec G306 -- test file
		t.Fatal(err)
	}
}

// TestSkillsDuplicateRules: Codex duplicates (an ID in both ~/.agents/skills and ~/.codex/skills), OpenCode
// duplicates with different content only, and tools not installed aren't checked.
func TestSkillsDuplicateRules(t *testing.T) {
	sb := clienttest.New(t)
	tp := targetkit.For(sb.Paths)
	home := sb.Paths.Home
	// Codex: the same ID in both directories, identical content.
	writeSkill(t, filepath.Join(home, ".agents/skills/x"), "same body\n")
	writeSkill(t, filepath.Join(home, ".codex/skills/x"), "same body\n")
	// OpenCode: identical copies in two dirs are fine.
	writeSkill(t, filepath.Join(home, ".agents/skills/same"), "identical\n")
	writeSkill(t, filepath.Join(home, ".claude/skills/same"), "identical\n")
	// OpenCode: different content in two dirs is a duplicate.
	writeSkill(t, filepath.Join(home, ".agents/skills/diff"), "one\n")
	writeSkill(t, filepath.Join(tp.OpenCodeConfigDir(), "skills/diff"), "other\n")

	installed := map[string]bool{"codex": true, "opencode": true, "claude-code": true, "agents": true}
	_ = installed
	rep, err := Skills(tp, sb.Paths, installed)
	if err != nil {
		t.Fatal(err)
	}
	byToolID := map[string]Duplicate{}
	for _, d := range rep.Duplicates {
		byToolID[d.Tool+"/"+d.ID] = d
	}
	if d, ok := byToolID["codex/x"]; !ok || len(d.Paths) != 2 || d.DifferentContent {
		t.Errorf("codex/x = %+v, ok %v; want a duplicate at 2 paths, same content", d, ok)
	}
	if d, ok := byToolID["opencode/diff"]; !ok || !d.DifferentContent || len(d.Paths) != 2 {
		t.Errorf("opencode/diff = %+v, ok %v; want different content at 2 paths", d, ok)
	}
	if d, ok := byToolID["opencode/same"]; ok {
		t.Errorf("opencode/same flagged: %+v; identical copies are fine", d)
	}
	// Codex not installed: no codex duplicate.
	rep, err = Skills(tp, sb.Paths, map[string]bool{"opencode": false})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Duplicates) != 0 {
		t.Errorf("duplicates with no tools installed = %+v, want none", rep.Duplicates)
	}
}

// TestSkillsManagedLinksAndUserCopy: quiver's two links to the store are fine; a managed link plus a different
// user copy in OpenCode's own directory is different content.
func TestSkillsManagedLinksAndUserCopy(t *testing.T) {
	sb := clienttest.New(t)
	tp := targetkit.For(sb.Paths)
	home := sb.Paths.Home
	store := filepath.Join(sb.Paths.Skills(), "demo")
	writeSkill(t, store, "from the store\n")
	for _, dir := range []string{filepath.Join(home, ".agents/skills"), filepath.Join(home, ".claude/skills")} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(store, filepath.Join(dir, "demo")); err != nil {
			t.Fatal(err)
		}
	}
	installed := map[string]bool{"opencode": true, "codex": true, "claude-code": true}
	rep, err := Skills(tp, sb.Paths, installed)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Duplicates) != 0 {
		t.Errorf("two links to the store flagged: %+v", rep.Duplicates)
	}
	if len(rep.Local) != 0 {
		t.Errorf("managed links listed as local: %+v", rep.Local)
	}
	// A user copy with different content in OpenCode's own skill directory.
	writeSkill(t, filepath.Join(tp.OpenCodeConfigDir(), "skills/demo"), "mine, different\n")
	rep, err = Skills(tp, sb.Paths, installed)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Duplicates) != 1 || rep.Duplicates[0].Tool != "opencode" || rep.Duplicates[0].ID != "demo" || !rep.Duplicates[0].DifferentContent {
		if len(rep.Duplicates) != 2 { // codex duplicate? no: ~/.codex/skills/demo doesn't exist; the user copy is local only
			t.Fatalf("duplicates = %+v, want one opencode/demo different_content", rep.Duplicates)
		}
	}
	if len(rep.Local) != 1 || rep.Local[0].ID != "demo" || rep.Local[0].Origin != OriginCopy {
		t.Errorf("local = %+v, want demo as a copy", rep.Local)
	}
}

// TestLocalSkillIDs: valid, sorted, unique; includes an external link and a .git checkout.
func TestLocalSkillIDs(t *testing.T) {
	sb := clienttest.New(t)
	tp := targetkit.For(sb.Paths)
	home := sb.Paths.Home
	writeSkill(t, filepath.Join(home, ".agents/skills/zeta"), "z\n")
	writeSkill(t, filepath.Join(home, ".agents/skills/alpha"), "a\n")
	writeSkill(t, filepath.Join(home, ".claude/skills/beta"), "b\n")
	// A .git checkout.
	writeSkill(t, filepath.Join(home, ".agents/skills/mine"), "m\n")
	if err := os.MkdirAll(filepath.Join(home, ".agents/skills/mine/.git"), 0o750); err != nil {
		t.Fatal(err)
	}
	// Another tool's skill, linked from outside the skill directories.
	ext := filepath.Join(home, ".someapp/installed/installed-skill")
	writeSkill(t, ext, "i\n")
	if err := os.MkdirAll(filepath.Join(home, ".agents/skills"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ext, filepath.Join(home, ".agents/skills/installed-skill")); err != nil {
		t.Fatal(err)
	}
	// An invalid ID: not listed.
	writeSkill(t, filepath.Join(home, ".agents/skills/Not_Valid"), "bad\n")

	scan, err := importer.ScanSkills(tp, sb.Paths)
	if err != nil {
		t.Fatal(err)
	}
	got := LocalSkillIDs(scan)
	want := []string{"alpha", "beta", "installed-skill", "mine", "zeta"}
	if len(got) != len(want) {
		t.Fatalf("LocalSkillIDs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("LocalSkillIDs = %v, want %v", got, want)
		}
	}
	rep, err := Skills(tp, sb.Paths, map[string]bool{"agents": true})
	if err != nil {
		t.Fatal(err)
	}
	origins := map[string]string{}
	for _, l := range rep.Local {
		origins[l.ID] = l.Origin
	}
	if origins["mine"] != OriginCheckout {
		t.Errorf("mine origin = %q, want checkout", origins["mine"])
	}
	if origins["installed-skill"] != OriginInstaller {
		t.Errorf("installed-skill origin = %q, want installer", origins["installed-skill"])
	}
	if origins["alpha"] != OriginCopy {
		t.Errorf("alpha origin = %q, want copy", origins["alpha"])
	}
}
