package opencode_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/config"
	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets"
	"github.com/zeyrie/quiver/internal/client/targets/opencode"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit/targettest"
)

func TestFreshInstall(t *testing.T) {
	h := targettest.New(t)
	h.Install("opencode")
	h.Targets(manifest.TargetOpenCode)
	h.AddSkill("demo", map[string]string{"SKILL.md": "---\nname: demo\ndescription: d\n---\nBody\n"})
	h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n", "Be brief.\n")
	h.Rev()

	// Before: everything is missing.
	p := h.Plan()
	acts := targettest.Actions(p)
	if acts["store"][apply.ActionCreate] == 0 || acts[opencode.Name][apply.ActionCreate] == 0 {
		t.Fatalf("fresh plan: %v", acts)
	}
	if c := targettest.Find(p, h.Home(".config/opencode/opencode.json"), opencode.InstructionsKey); c == nil || c.Action != apply.ActionCreate {
		t.Fatalf("config edit not planned: %v", c)
	}
	h.Apply(p, apply.Options{})

	targettest.Golden(t, h, "fresh-opencode.json", h.Read(".config/opencode/opencode.json"))
	targettest.Golden(t, h, "fresh-rendered.md", h.Read(h.RenderedOpenCode()))
	if _, ok := h.Link(h.Rel(filepath.Join(h.SB.Paths.SkillDir("demo"), "SKILL.md"))); ok {
		t.Fatal("store file is a symlink")
	}
	// The agents target links the skill into the shared ~/.agents/skills (OpenCode reads it there).
	if link, ok := h.Link(".agents/skills/demo"); !ok || link != h.SB.Paths.SkillDir("demo") {
		t.Fatalf("agents skill link: %q %v", link, ok)
	}
	if owner := h.Owner(".agents/skills/demo"); owner != "agents" {
		t.Fatalf("skill link owner = %q", owner)
	}
	if owner := h.Owner(".config/opencode/opencode.json"); owner != opencode.Name {
		t.Fatalf("config edit owner = %q", owner)
	}

	// Second run: nothing to do.
	if p := h.Plan(); p.Pending() {
		t.Fatalf("second plan not clean: %v", targettest.Actions(p))
	}
}

func TestExistingConfigKept(t *testing.T) {
	h := targettest.New(t)
	h.Install("opencode")
	h.Targets(manifest.TargetOpenCode)
	h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
	h.Rev()
	h.Write(".config/opencode/opencode.json", `// my config
{
  // keep this comment
  "$schema": "https://opencode.ai/config.json",
  "theme": "dark", // trailing
  "instructions": [
    "~/my-rules.md", // mine
  ],
}
`)
	h.Sync()
	got := h.Read(".config/opencode/opencode.json")
	for _, want := range []string{"// my config", "// keep this comment", `"$schema"`, `"theme": "dark", // trailing`, `"~/my-rules.md", // mine`} {
		if !strings.Contains(got, want) {
			t.Errorf("user's content lost: %q missing in\n%s", want, got)
		}
	}
	if !strings.Contains(got, `"`+h.Home(h.RenderedOpenCode())+`"`) {
		t.Fatalf("rendered path not added:\n%s", got)
	}
	targettest.Golden(t, h, "existing-config.json", got)

	// A user's own instructions entry doesn't count as drift.
	if p := h.Plan(); p.Pending() {
		t.Fatalf("plan after adding own entry: %v", targettest.Actions(p))
	}

	// Instructions change: update the rendered file and keep everything else.
	h.SetInstructions(manifest.TargetOpenCode, "Be precise.\n")
	h.Rev()
	res := h.Sync()
	if len(res.Applied()) == 0 {
		t.Fatal("nothing applied on instruction update")
	}
	if !strings.Contains(h.Read(h.RenderedOpenCode()), "Be precise.") {
		t.Fatal("rendered file not updated")
	}
	if !strings.Contains(h.Read(".config/opencode/opencode.json"), "~/my-rules.md") {
		t.Fatal("user's instruction entry lost on update")
	}

	// Removal: instructions for opencode are dropped from the manifest, the rendered file and config entry go,
	// the user's entries stay.
	delete(h.M.Instructions, manifest.TargetOpenCode)
	h.Rev()
	h.Sync()
	if h.Exists(h.RenderedOpenCode()) {
		t.Fatal("rendered file kept")
	}
	got = h.Read(".config/opencode/opencode.json")
	if !strings.Contains(got, "~/my-rules.md") || strings.Contains(got, "rendered/opencode.md") {
		t.Fatalf("after removal:\n%s", got)
	}
	targettest.Golden(t, h, "after-removal-config.json", got)
}

func TestConfigCreatedByQuiverIsRemoved(t *testing.T) {
	h := targettest.New(t)
	h.Install("opencode")
	h.Targets(manifest.TargetOpenCode)
	h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
	h.Rev()
	h.Sync()
	if !h.Exists(".config/opencode/opencode.json") {
		t.Fatal("config not created")
	}
	// The target is no longer enabled: the config key goes, the file quiver created goes with it.
	p := h.PlanEnabled([]string{"store"}, opencode.Name)
	res := h.Apply(p, apply.Options{})
	for _, o := range res.Errors() {
		t.Fatal(o.Err)
	}
	if h.Exists(".config/opencode/opencode.json") {
		t.Fatalf("config quiver created wasn't removed:\n%s", h.Read(".config/opencode/opencode.json"))
	}
	if h.Exists(h.RenderedOpenCode()) {
		t.Fatal("rendered file wasn't removed")
	}
}

func TestDriftAndConflict(t *testing.T) {
	h := targettest.New(t)
	h.Install("opencode")
	h.Targets(manifest.TargetOpenCode)
	h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
	h.Rev()
	h.Sync()

	// User edits quiver's rendered file: drift kept.
	path := h.RenderedOpenCode()
	h.Write(path, h.Read(path)+"my note\n")
	p := h.Plan()
	c := targettest.Find(p, h.Home(path), "")
	if c == nil || c.Action != apply.ActionDrift {
		t.Fatalf("rendered file drift: %v", c)
	}
	res := h.Apply(p, apply.Options{})
	if len(res.Drift()) != 1 || !strings.Contains(h.Read(path), "my note") {
		t.Fatal("local edit not kept")
	}

	// User removes quiver's entry from instructions: it's missing, so it's recreated (like a deleted
	// managed file); the user's other keys stay.
	cfg := ".config/opencode/opencode.json"
	h.Write(cfg, `{"theme":"dark"}`)
	p = h.Plan()
	c = targettest.Find(p, h.Home(cfg), opencode.InstructionsKey)
	if c == nil || c.Action != apply.ActionCreate || !c.Recreated {
		t.Fatalf("config entry removed by the user: %v", c)
	}
	h.Apply(p, apply.Options{})
	got := h.Read(cfg)
	if !strings.Contains(got, `"theme":"dark"`) || !strings.Contains(got, "rendered/opencode.md") {
		t.Fatalf("config after recreation: %s", got)
	}

	// Server changes the instructions: conflict on the rendered file, backup kept, new content applied.
	h.SetInstructions(manifest.TargetOpenCode, "Be very kind.\n")
	h.Rev()
	p = h.Plan()
	c = targettest.Find(p, h.Home(path), "")
	if c == nil || c.Action != apply.ActionConflict {
		t.Fatalf("conflict not planned: %v", c)
	}
	res = h.Apply(p, apply.Options{})
	if len(res.Conflicts()) != 1 || !strings.Contains(h.Read(path), "Be very kind.") {
		t.Fatalf("conflict: %v", res.Conflicts())
	}
	if res.BackupDir == "" {
		t.Fatal("no backup on conflict")
	}
}

func TestAdoptExistingConfigEntryAndSymlinkedConfig(t *testing.T) {
	h := targettest.New(t)
	h.Install("opencode")
	h.Targets(manifest.TargetOpenCode)
	h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
	h.Rev()
	// A config that exists with other keys: no confirmation needed (adopt needs confirmation only for
	// whole files). We confirm anyway with AdoptConfirmed.
	h.Write(".config/opencode/opencode.json", `{"theme": "dark"}`)
	p := h.Plan()
	c := targettest.Find(p, h.Home(".config/opencode/opencode.json"), opencode.InstructionsKey)
	if c == nil || c.Action != apply.ActionCreate {
		t.Fatalf("config edit not create: %v", c)
	}
	h.Apply(p, apply.Options{})
	if got := h.Read(".config/opencode/opencode.json"); !strings.Contains(got, "theme") || !strings.Contains(got, "rendered/opencode.md") {
		t.Fatalf("config after apply: %s", got)
	}

	// A config that is a symlink is refused: never edited through a symlink.
	h2 := targettest.New(t)
	h2.Install("opencode")
	h2.Targets(manifest.TargetOpenCode)
	h2.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
	h2.Rev()
	if err := os.MkdirAll(h2.Home(".config/opencode"), 0o750); err != nil {
		t.Fatal(err)
	}
	realPath := filepath.Join(h2.SB.Root, "real.json")
	if err := os.WriteFile(realPath, []byte(`{"theme":"dark"}`), 0o644); err != nil { // #nosec G306 -- test
		t.Fatal(err)
	}
	if err := os.Symlink(realPath, h2.Home(".config/opencode/opencode.json")); err != nil {
		t.Fatal(err)
	}
	p = h2.Plan()
	c = targettest.Find(p, h2.Home(".config/opencode/opencode.json"), opencode.InstructionsKey)
	if c == nil || c.Action != apply.ActionError {
		t.Fatalf("symlinked config edit: %v", c)
	}
	res := h2.Apply(p, apply.Options{})
	if len(res.Errors()) == 0 {
		t.Fatal("no error for a symlinked config")
	}
	if b, _ := os.ReadFile(realPath); string(b) != `{"theme":"dark"}` { // #nosec G304 -- test
		t.Fatalf("wrote through the symlink: %s", b)
	}
}

func TestJSONCConfigFile(t *testing.T) {
	h := targettest.New(t)
	h.Install("opencode")
	h.Targets(manifest.TargetOpenCode)
	h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
	h.Rev()
	// opencode.jsonc exists: it's edited instead of creating opencode.json.
	h.Write(".config/opencode/opencode.jsonc", "{\n  // mine\n  \"theme\": \"dark\",\n}\n")
	h.Sync()
	got := h.Read(".config/opencode/opencode.jsonc")
	if !strings.Contains(got, "// mine") || !strings.Contains(got, "rendered/opencode.md") {
		t.Fatalf("jsonc:\n%s", got)
	}
	if h.Exists(".config/opencode/opencode.json") {
		t.Fatal("opencode.json created although opencode.jsonc exists")
	}
	targettest.Golden(t, h, "jsonc-config.jsonc", got)
}

func TestAgentsPlaceholder(t *testing.T) {
	h := targettest.New(t)
	h.Install("opencode")
	h.Targets(manifest.TargetOpenCode)
	h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
	h.Rev()
	agentsMD := ".config/opencode/AGENTS.md"

	// No ~/.claude/CLAUDE.md: no placeholder.
	h.Sync()
	if h.Exists(agentsMD) {
		t.Fatal("placeholder written without ~/.claude/CLAUDE.md")
	}

	// ~/.claude/CLAUDE.md exists, AGENTS.md missing: the placeholder is created, with fixed content.
	h.Write(".claude/CLAUDE.md", "# Claude rules\n")
	h.Rev()
	h.Sync()
	if got := h.Read(agentsMD); got != targetkit.OpenCodeAgentsPlaceholder {
		t.Fatalf("placeholder: %q", got)
	}
	if strings.Contains(targetkit.OpenCodeAgentsPlaceholder, "revision") || strings.Count(targetkit.OpenCodeAgentsPlaceholder, "\n") != 1 {
		t.Fatalf("placeholder must be one fixed line: %q", targetkit.OpenCodeAgentsPlaceholder)
	}

	// The user edits the placeholder: drift, kept, also after revision bumps (the content never changes, so
	// it's never a conflict) and with adopt confirmed.
	h.Write(agentsMD, "# my own rules\n")
	for i := range 3 {
		h.SetInstructions(manifest.TargetOpenCode, fmt.Sprintf("Be kind %d.\n", i))
		h.Rev()
		p := h.Plan()
		if c := targettest.Find(p, h.Home(agentsMD), ""); c == nil || c.Action != apply.ActionDrift {
			t.Fatalf("edited placeholder after a revision bump: %v", c)
		}
		res := h.Apply(p, apply.Options{AdoptConfirmed: true})
		if len(res.Conflicts()) != 0 || len(res.Errors()) != 0 {
			t.Fatalf("conflicts %v errors %v", res.Conflicts(), res.Errors())
		}
		if got := h.Read(agentsMD); got != "# my own rules\n" {
			t.Fatalf("edited placeholder replaced: %q", got)
		}
	}
}

func TestUsersOwnAgentsMDNeverPlanned(t *testing.T) {
	// The second content is the placeholder's text with the user's own rules below it, not recorded in
	// state.json (dotfiles copied from another machine, or state.json lost): still the user's file.
	for _, own := range []string{"# my own rules\n", targetkit.OpenCodeAgentsPlaceholder + "\n# my own rules\n"} {
		for _, mode := range []string{"plain", "adopt confirmed", "import (adopt allowed)"} {
			t.Run(mode, func(t *testing.T) {
				h := targettest.New(t)
				h.Install("opencode")
				h.Targets(manifest.TargetOpenCode)
				h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
				h.Rev()
				h.Write(".claude/CLAUDE.md", "# Claude rules\n")
				h.Write(".config/opencode/AGENTS.md", own)
				if mode == "import (adopt allowed)" {
					h.AllowAdopt()
				}
				p := h.Plan()
				// Not an adopt prompt: the user's own AGENTS.md isn't in the plan at all.
				if c := targettest.Find(p, h.Home(".config/opencode/AGENTS.md"), ""); c != nil {
					t.Fatalf("user's AGENTS.md planned: %v", c)
				}
				h.Apply(p, apply.Options{AdoptConfirmed: mode == "adopt confirmed"})
				if got := h.Read(".config/opencode/AGENTS.md"); got != own {
					t.Fatalf("user's AGENTS.md replaced: %q", got)
				}
				if h.Owner(".config/opencode/AGENTS.md") != "" {
					t.Fatal("user's AGENTS.md recorded in state.json")
				}
			})
		}
	}
	// A symlinked AGENTS.md is the user's too, even when it points at a missing file.
	h := targettest.New(t)
	h.Install("opencode")
	h.Targets(manifest.TargetOpenCode)
	h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
	h.Rev()
	h.Write(".claude/CLAUDE.md", "# Claude rules\n")
	if err := os.Symlink(filepath.Join(h.SB.Root, "missing.md"), h.Home(".config/opencode/AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if c := targettest.Find(h.Plan(), h.Home(".config/opencode/AGENTS.md"), ""); c != nil {
		t.Fatalf("symlinked AGENTS.md planned: %v", c)
	}
}

func TestPlaceholderRecognisedByContent(t *testing.T) {
	// A placeholder quiver wrote whose state.json entry is gone (state.json moved aside) is still quiver's:
	// planned as record (same content) rather than left out.
	h := targettest.New(t)
	h.Install("opencode")
	h.Targets(manifest.TargetOpenCode)
	h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
	h.Rev()
	h.Write(".claude/CLAUDE.md", "# Claude rules\n")
	h.Write(".config/opencode/AGENTS.md", targetkit.OpenCodeAgentsPlaceholder)
	c := targettest.Find(h.Plan(), h.Home(".config/opencode/AGENTS.md"), "")
	if c == nil || c.Action != apply.ActionRecord {
		t.Fatalf("existing placeholder: %v", c)
	}
}

func TestNotInstalledWritesNothing(t *testing.T) {
	h := targettest.New(t)
	h.Targets(manifest.TargetOpenCode)
	h.AddSkill("demo", map[string]string{"SKILL.md": "x"})
	h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
	h.Rev()
	// No ~/.config/opencode, no binary: opencode is not active.
	dec := h.Decisions()
	for _, d := range dec {
		if d.Name == manifest.TargetOpenCode && d.Active {
			t.Fatalf("opencode active without being installed: %+v", d)
		}
	}
	p := h.Plan()
	if len(p.Changes) == 0 {
		t.Fatal("store should still have work")
	}
	for _, c := range p.Changes {
		if c.Target != "store" {
			t.Fatalf("item for target %q planned although not installed: %s", c.Target, c.Item.Describe(h.SB.Paths.Home))
		}
	}
	h.Apply(p, apply.Options{})
	if h.Exists(".config/opencode") || h.Exists(h.RenderedOpenCode()) {
		t.Fatal("files written for a tool that isn't installed")
	}
}

func TestOverrideEnableDisable(t *testing.T) {
	h := targettest.New(t)
	h.Targets(manifest.TargetOpenCode)
	h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
	h.Rev()

	// Not installed, but enabled in config.toml: runs.
	h.Config = configTargets(manifest.TargetOpenCode)
	h.SaveConfig()
	dec := h.Decisions()
	var opencodeDec *targets.Decision
	for i := range dec {
		if dec[i].Name == opencode.Name {
			opencodeDec = &dec[i]
		}
	}
	if opencodeDec == nil || !opencodeDec.Active || !opencodeDec.Forced {
		t.Fatalf("enabled override: %+v", opencodeDec)
	}
	h.Sync()
	targettest.Golden(t, h, "override-enabled-opencode.json", h.Read(".config/opencode/opencode.json"))

	// Installed but disabled: nothing written, and what was written is removed.
	h.Install("opencode")
	h.Config = configTargets("disable:" + manifest.TargetOpenCode)
	h.SaveConfig()
	for _, d := range h.Decisions() {
		if d.Name == opencode.Name && (d.Active || !strings.Contains(d.Reason, "disabled")) {
			t.Fatalf("disabled override: %+v", d)
		}
	}
	h.Sync()
	if h.Exists(".config/opencode/opencode.json") || h.Exists(h.RenderedOpenCode()) {
		t.Fatal("disabled target's files weren't removed")
	}
}

func TestReservedAndOtherSkillsUntouched(t *testing.T) {
	h := targettest.New(t)
	h.Install("opencode")
	h.Install("agents")
	h.Targets(manifest.TargetOpenCode)
	h.AddSkill("demo", map[string]string{"SKILL.md": "x"})
	h.Rev()
	// Skills quiver doesn't manage in ~/.agents/skills and a reserved name in ~/.claude/skills.
	h.Write(".agents/skills/other-tool/SKILL.md", "theirs\n")
	h.Write(".claude/skills/synced/SKILL.md", "synced\n")
	h.Write(".claude/skills/anthropic-skills-x/SKILL.md", "anthropic\n")

	h.Sync()
	if got := h.Read(".agents/skills/other-tool/SKILL.md"); got != "theirs\n" {
		t.Fatal("another tool's skill was touched")
	}
	if got := h.Read(".claude/skills/synced/SKILL.md"); got != "synced\n" {
		t.Fatal("reserved synced skill was touched")
	}
	if link, ok := h.Link(".agents/skills/demo"); !ok || link != h.SB.Paths.SkillDir("demo") {
		t.Fatalf("demo link: %q %v", link, ok)
	}
	// Removing the skill removes our link, not the other tool's skill.
	h.DropSkill("demo")
	h.Rev()
	h.Sync()
	if h.Exists(".agents/skills/demo") {
		t.Fatal("demo link kept after removal")
	}
	if !h.Exists(".agents/skills/other-tool/SKILL.md") {
		t.Fatal("another tool's skill removed")
	}
}

func TestSymlinkPointingElsewhereNeedsAdopt(t *testing.T) {
	h := targettest.New(t)
	h.Install("opencode")
	h.Install("agents")
	h.Targets(manifest.TargetOpenCode)
	h.AddSkill("demo", map[string]string{"SKILL.md": "x"})
	h.Rev()
	if err := os.MkdirAll(h.Home(".agents/skills"), 0o750); err != nil {
		t.Fatal(err)
	}
	// There's already a different link at the skill's place: adopt (needs confirmation).
	other := filepath.Join(h.SB.Root, "elsewhere")
	if err := os.MkdirAll(other, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, h.Home(".agents/skills/demo")); err != nil {
		t.Fatal(err)
	}
	p := h.Plan()
	c := targettest.Find(p, h.Home(".agents/skills/demo"), "")
	if c == nil || c.Action != apply.ActionAdopt || !c.NeedsConfirm {
		t.Fatalf("existing other link: %v", c)
	}
	// Without confirmation: left alone.
	h.Apply(p, apply.Options{})
	if link, _ := h.Link(".agents/skills/demo"); link != other {
		t.Fatalf("link replaced without confirmation: %q", link)
	}
	// With confirmation: backed up and replaced.
	p = h.Plan()
	h.Apply(p, apply.Options{AdoptConfirmed: true})
	if link, _ := h.Link(".agents/skills/demo"); link != h.SB.Paths.SkillDir("demo") {
		t.Fatalf("link after adopt: %q", link)
	}
	backups, _ := filepath.Glob(filepath.Join(h.SB.Paths.Backups(), "*", "home", ".agents", "skills", "demo"))
	if len(backups) == 0 {
		t.Fatal("no backup of the replaced link")
	}
}

func TestRenderInstructionsHeaderOnly(t *testing.T) {
	h := targettest.New(t)
	h.Install("opencode")
	h.Targets(manifest.TargetOpenCode)
	h.M.Instructions = map[string][]string{manifest.TargetOpenCode: {}}
	h.Rev()
	h.Sync()
	got := h.Read(h.RenderedOpenCode())
	want := "<!-- Managed by quiver (profile: personal, revision 2). Edit in the console or with `quiver instructions edit`. -->"
	if r := strings.TrimRight(got, "\n"); r != want {
		t.Fatalf("header-only:\n%q\nwant\n%q", got, want)
	}
	if !strings.HasSuffix(got, "\n") {
		t.Fatal("no trailing newline")
	}
}

func TestInstructionsSeparators(t *testing.T) {
	h := targettest.New(t)
	h.Install("opencode")
	h.Targets(manifest.TargetOpenCode)
	h.SetInstructions(manifest.TargetOpenCode, "First.\n", "Second.\n\n", "Third")
	h.Rev()
	h.Sync()
	got := h.Read(h.RenderedOpenCode())
	// Same rule as the server's RenderInstructions: each body ends with a newline, bodies are separated by
	// a blank line; a body's own trailing newlines aren't trimmed.
	want := "<!-- Managed by quiver (profile: personal, revision 2). Edit in the console or with `quiver instructions edit`. -->\n\nFirst.\n\nSecond.\n\n\nThird\n"
	if got != want {
		t.Fatalf("got:\n%q\nwant:\n%q", got, want)
	}
}

func TestDecisionsStatus(t *testing.T) {
	h := targettest.New(t)
	h.Targets(manifest.TargetOpenCode, manifest.TargetClaudeCode, manifest.TargetCodex)
	h.Install("opencode")
	h.Install("claude-code")
	dec := targets.Resolve(h.M, targetkit.For(h.SB.Paths), configTargets(), nil)
	byName := map[string]targets.Decision{}
	for _, d := range dec {
		byName[d.Name] = d
	}
	if !byName["store"].Active || !byName["opencode"].Active || !byName["claude-code"].Active {
		t.Fatalf("expected active: %+v", dec)
	}
	if byName["codex"].Active || !strings.Contains(byName["codex"].Reason, "not installed") {
		t.Fatalf("codex should be inactive: %+v", byName["codex"])
	}
	// agents is implied by opencode (in profile and installed via ~/.agents? no: ~/.agents doesn't exist,
	// but opencode is active so agents runs to link skills there).
	if !byName["agents"].Active {
		t.Fatalf("agents should be active (implied by opencode): %+v", byName["agents"])
	}
	d := opencode.New()
	if d.Name() != opencode.Name {
		t.Fatal("name")
	}
	if _, err := d.Desired(context.Background(), apply.Env{Paths: h.SB.Paths, Manifest: h.M, Blobs: h.Blobs}); err != nil {
		t.Fatal(err)
	}
}

// configTargets builds a [targets] override from "disable:x" or plain names (enable).
func configTargets(items ...string) (cfg config.Targets) {
	for _, it := range items {
		if name, ok := strings.CutPrefix(it, "disable:"); ok {
			cfg.Disable = append(cfg.Disable, name)
		} else {
			cfg.Enable = append(cfg.Enable, it)
		}
	}
	return cfg
}

// Review B2: removing quiver's entry never throws away the user's comments, and never leaves a zero-byte
// config behind.
func TestConfigRemovalKeepsCommentsAndNeverEmptiesTheFile(t *testing.T) {
	cfg := ".config/opencode/opencode.json"
	setup := func(t *testing.T, before string) *targettest.Harness {
		h := targettest.New(t)
		h.Install("opencode")
		h.Targets(manifest.TargetOpenCode)
		h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
		h.Rev()
		if before != "" {
			h.Write(cfg, before)
		}
		h.Sync()
		return h
	}
	remove := func(t *testing.T, h *targettest.Harness) {
		t.Helper()
		res := h.Apply(h.PlanEnabled([]string{"store"}, opencode.Name), apply.Options{})
		for _, o := range res.Errors() {
			t.Fatal(o.Err)
		}
	}

	t.Run("quiver created the file, the user added a comment", func(t *testing.T) {
		h := setup(t, "")
		h.Write(cfg, "// my note\n"+h.Read(cfg))
		remove(t, h)
		if got := h.Read(cfg); got != "// my note\n{}\n" {
			t.Fatalf("config after removal: %q", got)
		}
	})
	t.Run("quiver created the file, the user commented inside it", func(t *testing.T) {
		h := setup(t, "")
		h.Write(cfg, strings.Replace(h.Read(cfg), "{", "{\n  // keep me\n ", 1))
		remove(t, h)
		if got := h.Read(cfg); !strings.Contains(got, "// keep me") || strings.Contains(got, "instructions") {
			t.Fatalf("config after removal: %q", got)
		}
	})
	t.Run("the user created the file", func(t *testing.T) {
		h := setup(t, "{}\n")
		if !strings.Contains(h.Read(cfg), "instructions") {
			t.Fatal("entry not added")
		}
		remove(t, h)
		if got := h.Read(cfg); got != "{}\n" {
			t.Fatalf("user's config after removal: %q", got)
		}
	})
	t.Run("the user created the file with comments", func(t *testing.T) {
		h := setup(t, "{\n  // settings come later\n}\n")
		remove(t, h)
		if got := h.Read(cfg); got != "{\n  // settings come later\n}\n" {
			t.Fatalf("user's config after removal: %q", got)
		}
	})
}

// With XDG_CONFIG_HOME set (absolute), OpenCode reads $XDG_CONFIG_HOME/opencode, so the adapter detects,
// writes and records its config there, never in ~/.config/opencode.
func TestXDGConfigHome(t *testing.T) {
	h := targettest.NewLayout(t, clienttest.LayoutXDG)
	ocDir := targetkit.For(h.SB.Paths).OpenCodeConfigDir()
	if want := filepath.Join(h.SB.Env["XDG_CONFIG_HOME"], "opencode"); ocDir != want || fsx.Within(h.SB.Paths.Home, ocDir) {
		t.Fatalf("OpenCode config dir %s, want %s (outside the fake home)", ocDir, want)
	}
	h.Targets(manifest.TargetOpenCode)
	h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
	h.Rev()

	// ~/.config/opencode isn't where OpenCode looks now: it doesn't count as installed.
	if err := os.MkdirAll(h.Home(".config/opencode"), 0o750); err != nil {
		t.Fatal(err)
	}
	if targetkit.Installed(manifest.TargetOpenCode, targetkit.For(h.SB.Paths), nil) {
		t.Fatal("detected OpenCode from ~/.config/opencode although XDG_CONFIG_HOME is set")
	}
	h.Install("opencode")
	if !targetkit.Installed(manifest.TargetOpenCode, targetkit.For(h.SB.Paths), nil) {
		t.Fatal("OpenCode in $XDG_CONFIG_HOME/opencode not detected")
	}
	h.SB.WriteFile(t, filepath.Join(ocDir, "opencode.json"), "{\"theme\": \"dark\"}\n")

	h.Sync()
	got := h.SB.ReadFile(t, filepath.Join(ocDir, "opencode.json"))
	rendered := filepath.Join(h.SB.Paths.Rendered(), "opencode.md")
	if !strings.Contains(got, rendered) || !strings.Contains(got, "dark") {
		t.Fatalf("opencode.json in XDG_CONFIG_HOME:\n%s", got)
	}
	if _, err := os.Stat(h.Home(".config/opencode/opencode.json")); !os.IsNotExist(err) {
		t.Fatal("wrote ~/.config/opencode/opencode.json although XDG_CONFIG_HOME is set")
	}
	recorded := false
	for _, it := range h.State().Items {
		if it.Path == filepath.Join(ocDir, "opencode.json") {
			recorded = true
		}
	}
	if !recorded {
		t.Fatal("the XDG opencode.json isn't recorded in state.json")
	}
	if p := h.Plan(); p.Pending() {
		t.Fatalf("second plan not clean: %v", targettest.Actions(p))
	}
}
