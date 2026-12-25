package agents_test

import (
	"os"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/agents"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit/targettest"
)

func TestSkillsOnly(t *testing.T) {
	h := targettest.New(t)
	h.Install("agents")
	h.Targets(manifest.TargetAgents)
	h.AddSkill("demo", map[string]string{"SKILL.md": "---\nname: demo\ndescription: d\n---\nBody\n", "scripts/run.sh": "#!/bin/sh\n"})
	// Instructions for the agents target exist in the manifest, but no tool reads them there.
	h.SetInstructions(manifest.TargetAgents, "Be kind.\n")
	// An installer skill (no tree) lives elsewhere: no link.
	h.M.Skills = append(h.M.Skills, manifest.Skill{ID: "local-skill", Origin: "local", Path: "/opt/local-skill"})
	h.Rev()

	p := h.Plan()
	if len(p.Changes) == 0 {
		t.Fatal("no changes")
	}
	for _, c := range p.Changes {
		if c.Target == agents.Name && (c.Item.Kind != apply.KindSymlink || c.Item.Label != "skill demo") {
			t.Fatalf("unexpected item: %s", c.Item.Describe(h.SB.Paths.Home))
		}
	}
	h.Apply(p, apply.Options{})

	if link, ok := h.Link(".agents/skills/demo"); !ok || link != h.SB.Paths.SkillDir("demo") {
		t.Fatalf("link: %q %v", link, ok)
	}
	if got := h.Read(".agents/skills/demo/SKILL.md"); got == "" || h.Read(".agents/skills/demo/SKILL.md") != "---\nname: demo\ndescription: d\n---\nBody\n" {
		t.Fatalf("skill via link: %q", got)
	}
	if h.Owner(".agents/skills/demo") != agents.Name {
		t.Fatalf("owner: %+v", h.State().Items)
	}
	if h.Exists(".agents/skills/local-skill") {
		t.Fatal("linked an installer skill into ~/.agents/skills")
	}
	if h.Exists(".agents/AGENTS.md") || h.Exists(".agents/instructions.md") {
		t.Fatal("wrote instructions for ~/.agents")
	}
	if p := h.Plan(); p.Pending() {
		t.Fatalf("second plan not clean: %v", targettest.Actions(p))
	}

	// Removal: the skill leaves the manifest, the link goes, the store copy goes.
	h.DropSkill("demo")
	h.Rev()
	h.Sync()
	if h.Exists(".agents/skills/demo") || h.Exists(h.Rel(h.SB.Paths.SkillDir("demo"))) {
		t.Fatal("skill link or store left after removal")
	}
	// ~/.agents/skills itself existed before quiver linked anything: it stays.
	if !h.Exists(".agents/skills") {
		t.Fatal("~/.agents/skills (the user's directory) was removed")
	}
}

func TestReservedAndForeignSkills(t *testing.T) {
	h := targettest.New(t)
	h.Install("agents")
	h.Targets(manifest.TargetAgents)
	h.AddSkill("demo", map[string]string{"SKILL.md": "x"})
	h.Rev()
	// Other tools' skills and reserved names already in ~/.agents/skills.
	h.Write(".agents/skills/other/SKILL.md", "other tool\n")
	h.Write(".agents/skills/anthropic-skills-a/SKILL.md", "anthropic\n")
	h.Write(".agents/skills/synced/SKILL.md", "synced\n")
	h.Sync()
	if h.Read(".agents/skills/other/SKILL.md") != "other tool\n" || h.Read(".agents/skills/anthropic-skills-a/SKILL.md") != "anthropic\n" {
		t.Fatal("touched another tool's skill")
	}
	// The manifest never carries reserved IDs (the server rejects them); if one slipped in, the adapter
	// skips it and never replaces something that's already there.
	h.AddSkill("tmp", map[string]string{"SKILL.md": "q"})
	h.M.Skills[len(h.M.Skills)-1].ID = "synced"
	h.Rev()
	p := h.Plan()
	for _, c := range p.Changes {
		if c.Item.Path == h.Home(".agents/skills/synced") {
			t.Fatalf("reserved skill planned: %s", c.Item.Describe(h.SB.Paths.Home))
		}
	}
	h.Sync()
	if h.Read(".agents/skills/synced/SKILL.md") != "synced\n" {
		t.Fatal("reserved skill touched")
	}
}

func TestExistingLinkToStoreIsRecorded(t *testing.T) {
	h := targettest.New(t)
	h.Install("agents")
	h.Targets(manifest.TargetAgents)
	h.AddSkill("demo", map[string]string{"SKILL.md": "x"})
	h.Rev()
	h.Sync()
	// The link already points where quiver wants it, but state.json is lost: recorded, not rewritten.
	if err := os.Remove(h.SB.Paths.StateFile()); err != nil {
		t.Fatal(err)
	}
	p := h.Plan()
	c := targettest.Find(p, h.Home(".agents/skills/demo"), "")
	if c == nil || c.Action != apply.ActionRecord {
		t.Fatalf("existing correct link: %v", c)
	}
	h.Apply(p, apply.Options{})
	if h.Owner(".agents/skills/demo") != agents.Name {
		t.Fatal("link not recorded")
	}
}

func TestUpgradeToLinkChange(t *testing.T) {
	h := targettest.New(t)
	h.Install("agents")
	h.Targets(manifest.TargetAgents)
	h.AddSkill("demo", map[string]string{"SKILL.md": "x"})
	h.Rev()
	h.Sync()
	// The user repoints the link somewhere else: drift, kept.
	other := h.Home(".agents/skills/other")
	if err := os.MkdirAll(other, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(h.Home(".agents/skills/demo")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, h.Home(".agents/skills/demo")); err != nil {
		t.Fatal(err)
	}
	p := h.Plan()
	if c := targettest.Find(p, h.Home(".agents/skills/demo"), ""); c == nil || c.Action != apply.ActionDrift {
		t.Fatalf("repointed link: %v", c)
	}
	h.Apply(p, apply.Options{})
	if link, _ := h.Link(".agents/skills/demo"); link != other {
		t.Fatal("drift overwritten")
	}
}
