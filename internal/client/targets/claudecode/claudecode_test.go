package claudecode_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/config"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/claudecode"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit/targettest"
)

func TestFreshInstallAndUpdate(t *testing.T) {
	h := targettest.New(t)
	h.Install("claude-code")
	h.Targets(manifest.TargetClaudeCode)
	h.AddSkill("demo", map[string]string{"SKILL.md": "---\nname: demo\ndescription: d\n---\nBody\n"})
	h.SetInstructions(manifest.TargetClaudeCode, "Be kind.\n", "Be brief.\n")
	h.Rev()

	p := h.Plan()
	if c := targettest.Find(p, h.Home(".claude/rules/quiver.md"), ""); c == nil || c.Action != apply.ActionCreate {
		t.Fatalf("rules file: %v", c)
	}
	if c := targettest.Find(p, h.Home(".claude/skills/demo"), ""); c == nil || c.Action != apply.ActionCreate {
		t.Fatalf("skill link: %v", c)
	}
	h.Apply(p, apply.Options{})

	targettest.Golden(t, h, "rules.md", h.Read(".claude/rules/quiver.md"))
	if link, ok := h.Link(".claude/skills/demo"); !ok || link != h.SB.Paths.SkillDir("demo") {
		t.Fatalf("skill link: %q %v", link, ok)
	}
	if h.Owner(".claude/rules/quiver.md") != claudecode.Name || h.Owner(".claude/skills/demo") != claudecode.Name {
		t.Fatalf("state: %+v", h.State().Items)
	}
	if p := h.Plan(); p.Pending() {
		t.Fatalf("second plan not clean: %v", targettest.Actions(p))
	}

	// Update: new instructions content.
	h.SetInstructions(manifest.TargetClaudeCode, "Be precise.\n")
	h.Rev()
	res := h.Sync()
	if len(res.Applied()) == 0 || !strings.Contains(h.Read(".claude/rules/quiver.md"), "Be precise.") {
		t.Fatal("rules not updated")
	}

	// Removal: instructions gone, skill gone.
	delete(h.M.Instructions, manifest.TargetClaudeCode)
	h.DropSkill("demo")
	h.Rev()
	h.Sync()
	if h.Exists(".claude/rules/quiver.md") {
		t.Fatal("rules file kept after instructions were removed")
	}
	if h.Exists(".claude/skills/demo") {
		t.Fatal("skill link kept after the skill was removed")
	}
}

func TestExistingUserFilesKept(t *testing.T) {
	h := targettest.New(t)
	h.Install("claude-code")
	h.Targets(manifest.TargetClaudeCode)
	h.AddSkill("demo", map[string]string{"SKILL.md": "x"})
	h.SetInstructions(manifest.TargetClaudeCode, "Be kind.\n")
	h.Rev()
	// The user has their own CLAUDE.md, other rule files, other skills and the reserved synced directory.
	h.Write(".claude/CLAUDE.md", "# my claude rules\n")
	h.Write(".claude/rules/mine.md", "# my rule\n")
	h.Write(".claude/skills/other/SKILL.md", "theirs\n")
	h.Write(".claude/skills/synced/SKILL.md", "synced\n")
	h.Write(".claude/skills/anthropic-skills-foo/SKILL.md", "anthropic\n")

	h.Sync()

	for _, want := range []struct{ path, content string }{
		{".claude/CLAUDE.md", "# my claude rules\n"},
		{".claude/rules/mine.md", "# my rule\n"},
		{".claude/skills/other/SKILL.md", "theirs\n"},
		{".claude/skills/synced/SKILL.md", "synced\n"},
		{".claude/skills/anthropic-skills-foo/SKILL.md", "anthropic\n"},
	} {
		if got := h.Read(want.path); got != want.content {
			t.Errorf("%s was changed: %q", want.path, got)
		}
	}
	if h.Owner(".claude/CLAUDE.md") != "" || h.Owner(".claude/rules/mine.md") != "" {
		t.Fatal("recorded the user's files as quiver's")
	}
	if link, ok := h.Link(".claude/skills/demo"); !ok || link != h.SB.Paths.SkillDir("demo") {
		t.Fatalf("skill link: %q %v", link, ok)
	}

	// Removal leaves the user's files intact.
	h.DropSkill("demo")
	delete(h.M.Instructions, manifest.TargetClaudeCode)
	h.Rev()
	h.Sync()
	if got := h.Read(".claude/CLAUDE.md"); got != "# my claude rules\n" || h.Read(".claude/rules/mine.md") != "# my rule\n" {
		t.Fatal("user's files touched on removal")
	}
	if got := h.Read(".claude/skills/synced/SKILL.md"); got != "synced\n" {
		t.Fatal("reserved dir touched on removal")
	}
}

func TestDriftConflictAdopt(t *testing.T) {
	h := targettest.New(t)
	h.Install("claude-code")
	h.Targets(manifest.TargetClaudeCode)
	h.SetInstructions(manifest.TargetClaudeCode, "Be kind.\n")
	h.Rev()
	h.Sync()

	// Drift: user edits the rules file, kept.
	h.Write(".claude/rules/quiver.md", "my edit\n")
	p := h.Plan()
	if c := targettest.Find(p, h.Home(".claude/rules/quiver.md"), ""); c == nil || c.Action != apply.ActionDrift {
		t.Fatalf("drift: %v", c)
	}
	h.Apply(p, apply.Options{})
	if h.Read(".claude/rules/quiver.md") != "my edit\n" {
		t.Fatal("drift overwritten")
	}
	// Conflict: the profile changes the instructions, the local edit is backed up and replaced.
	h.SetInstructions(manifest.TargetClaudeCode, "Be very kind.\n")
	h.Rev()
	p = h.Plan()
	if c := targettest.Find(p, h.Home(".claude/rules/quiver.md"), ""); c == nil || c.Action != apply.ActionConflict {
		t.Fatalf("conflict: %v", c)
	}
	res := h.Apply(p, apply.Options{})
	if len(res.Conflicts()) != 1 || !strings.Contains(h.Read(".claude/rules/quiver.md"), "Be very kind.") || res.BackupDir == "" {
		t.Fatalf("conflict: %v", res.Conflicts())
	}

	// Adopt: a rules/quiver.md the user wrote before quiver managed it needs confirmation.
	h2 := targettest.New(t)
	h2.Install("claude-code")
	h2.Targets(manifest.TargetClaudeCode)
	h2.SetInstructions(manifest.TargetClaudeCode, "Be kind.\n")
	h2.Rev()
	h2.Write(".claude/rules/quiver.md", "hand-written\n")
	p = h2.Plan()
	c := targettest.Find(p, h2.Home(".claude/rules/quiver.md"), "")
	if c == nil || c.Action != apply.ActionAdopt || !c.NeedsConfirm {
		t.Fatalf("adopt: %v", c)
	}
	h2.Apply(p, apply.Options{})
	if h2.Read(".claude/rules/quiver.md") != "hand-written\n" {
		t.Fatal("adopted without confirmation")
	}
	p = h2.Plan()
	res = h2.Apply(p, apply.Options{AdoptConfirmed: true})
	if res.BackupDir == "" || !strings.Contains(h2.Read(".claude/rules/quiver.md"), "Be kind.") {
		t.Fatal("adopt with confirmation failed")
	}
}

func TestNotInstalledAndOverride(t *testing.T) {
	h := targettest.New(t)
	h.Targets(manifest.TargetClaudeCode)
	h.SetInstructions(manifest.TargetClaudeCode, "Be kind.\n")
	h.Rev()
	// Not installed: nothing written, nothing removed.
	p := h.Plan()
	for _, c := range p.Changes {
		if c.Target == claudecode.Name {
			t.Fatalf("claude-code planned while not installed: %s", c.Item.Describe(h.SB.Paths.Home))
		}
	}
	h.Apply(p, apply.Options{})
	if h.Exists(".claude") {
		t.Fatal("wrote ~/.claude without the tool installed")
	}

	// enable override: runs.
	h.Config.Enable = []string{manifest.TargetClaudeCode}
	h.SaveConfig()
	h.Sync()
	targettest.Golden(t, h, "rules-enabled.md", h.Read(".claude/rules/quiver.md"))

	// disable override (installed): never runs; what it wrote is removed.
	h.Install("claude-code")
	h.Config = configDisable(manifest.TargetClaudeCode)
	h.SaveConfig()
	h.Sync()
	if h.Exists(".claude/rules/quiver.md") {
		t.Fatal("disabled target's file was kept")
	}
}

func TestSkillDirIsAFileConflict(t *testing.T) {
	h := targettest.New(t)
	h.Install("claude-code")
	h.Targets(manifest.TargetClaudeCode)
	h.AddSkill("demo", map[string]string{"SKILL.md": "x"})
	h.Rev()
	// Something that isn't a link is where the skill link goes: adopt, not silently replaced.
	h.Write(".claude/skills/demo", "a file\n")
	p := h.Plan()
	c := targettest.Find(p, h.Home(".claude/skills/demo"), "")
	if c == nil || c.Action != apply.ActionAdopt || !c.NeedsConfirm {
		t.Fatalf("existing file: %v", c)
	}
	// A directory instead: adopt as well.
	h2 := targettest.New(t)
	h2.Install("claude-code")
	h2.Targets(manifest.TargetClaudeCode)
	h2.AddSkill("demo", map[string]string{"SKILL.md": "x"})
	h2.Rev()
	if err := os.MkdirAll(h2.Home(".claude/skills/demo"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h2.Home(".claude/skills/demo"), "SKILL.md"), []byte("theirs"), 0o644); err != nil { // #nosec G306 -- test
		t.Fatal(err)
	}
	p = h2.Plan()
	c = targettest.Find(p, h2.Home(".claude/skills/demo"), "")
	if c == nil || c.Action != apply.ActionAdopt || !c.NeedsConfirm {
		t.Fatalf("existing directory: %v", c)
	}
}

func configDisable(names ...string) (cfg config.Targets) {
	cfg.Disable = names
	return cfg
}
