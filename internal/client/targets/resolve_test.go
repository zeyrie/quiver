package targets_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/config"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

func noBin(string) (string, error) { return "", exec.ErrNotFound }

func anyBin(name string) (string, error) {
	if name == "codex" || name == "opencode" || name == "claude" {
		return "/usr/local/bin/" + name, nil
	}
	return "", exec.ErrNotFound
}

func active(d []targets.Decision) []string {
	var out []string
	for _, x := range d {
		if x.Active {
			out = append(out, x.Name)
		}
	}
	return out
}

func TestRegistryAndDetection(t *testing.T) {
	sb := clienttest.New(t)
	home := sb.Paths.Home
	d := targets.Resolve(&manifest.Manifest{Targets: []string{"opencode", "claude-code", "codex"}}, targetkit.Paths{Home: home}, config.Targets{}, noBin)
	if got := active(d); !slices.Equal(got, []string{"store"}) {
		t.Fatalf("nothing installed: active = %v", got)
	}
	// agents (~/.agents) isn't there either, and nothing that reads it is installed.
	if targetkit.Installed("agents", targetkit.Paths{Home: home}, noBin) {
		t.Fatal("agents detected without ~/.agents or a tool that reads it")
	}
	if !targetkit.Installed("agents", targetkit.Paths{Home: home}, anyBin) {
		t.Fatal("agents not detected alongside a codex/opencode binary")
	}
	// Why: every tool target says it isn't installed.
	for _, x := range d {
		if x.Name != "store" && x.Active {
			t.Errorf("%s active without installation: %+v", x.Name, x)
		}
		if x.Name != "store" && x.Reason == "" {
			t.Errorf("%s has no reason", x.Name)
		}
	}

	// Detection rules (docs/06):
	// opencode: ~/.config/opencode directory, opencode.json(c), or the binary on PATH.
	if err := os.MkdirAll(filepath.Join(home, ".config", "opencode"), 0o750); err != nil {
		t.Fatal(err)
	}
	if !targetkit.Installed("opencode", targetkit.Paths{Home: home}, noBin) {
		t.Fatal("opencode not detected from ~/.config/opencode")
	}
	// claude-code: ~/.claude directory, ~/.claude.json, or the claude binary.
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte("{}"), 0o644); err != nil { // #nosec G306 -- test
		t.Fatal(err)
	}
	if !targetkit.Installed("claude-code", targetkit.Paths{Home: home}, noBin) {
		t.Fatal("claude-code not detected from ~/.claude.json")
	}
	// codex: ~/.codex directory or the codex binary.
	bin := anyBin
	if targetkit.Installed("codex", targetkit.Paths{Home: home}, noBin) {
		t.Fatal("codex detected without ~/.codex or a binary")
	}
	if !targetkit.Installed("codex", targetkit.Paths{Home: home}, bin) {
		t.Fatal("codex not detected from its binary on PATH")
	}
	// opencode is installed in this home now, so agents counts as installed too (both tools read
	// ~/.agents/skills). Before that, it needs ~/.agents or a binary.
	if !targetkit.Installed("agents", targetkit.Paths{Home: home}, noBin) {
		t.Fatal("agents not detected alongside an installed opencode")
	}

	// Now opencode and claude-code are installed, codex isn't; agents is implied by opencode being in
	// the profile and installed.
	d = targets.Resolve(&manifest.Manifest{Targets: []string{"opencode", "claude-code", "codex"}}, targetkit.Paths{Home: home}, config.Targets{}, noBin)
	// Decisions come store first, then the manifest's canonical target order.
	if got := active(d); !slices.Equal(got, []string{"store", "opencode", "claude-code", "agents"}) {
		t.Fatalf("active = %v", got)
	}
	if names := targets.Names(d); !slices.Equal(names, []string{"store", "opencode", "claude-code", "agents"}) {
		t.Fatalf("Names = %v", names)
	}
}

func TestOverrides(t *testing.T) {
	sb := clienttest.New(t)
	home := sb.Paths.Home
	m := &manifest.Manifest{Targets: []string{"opencode", "claude-code"}}
	// enable: runs although not installed, but only when it's in the profile.
	cfg := config.Targets{Enable: []string{"codex", "claude-code"}}
	d := targets.Resolve(m, targetkit.Paths{Home: home}, cfg, noBin)
	byName := map[string]targets.Decision{}
	for _, x := range d {
		byName[x.Name] = x
	}
	if !byName["claude-code"].Active || !byName["claude-code"].Forced {
		t.Fatalf("claude-code forced: %+v", byName["claude-code"])
	}
	if byName["codex"].Active {
		t.Fatalf("codex enabled but not in the profile must not run: %+v", byName["codex"])
	}
	if byName["opencode"].Active {
		t.Fatalf("opencode not installed and not enabled must not run: %+v", byName["opencode"])
	}
	// disable: never, even when installed and in the profile.
	if err := os.MkdirAll(filepath.Join(home, ".config", "opencode"), 0o750); err != nil {
		t.Fatal(err)
	}
	d = targets.Resolve(m, targetkit.Paths{Home: home}, config.Targets{Disable: []string{"opencode"}}, noBin)
	for _, x := range d {
		if x.Name == "opencode" && (x.Active || !contains(x.Reason, "disable")) {
			t.Fatalf("disabled opencode: %+v", x)
		}
		// agents isn't implied by a disabled OpenCode.
		if x.Name == "agents" && x.Active {
			t.Fatalf("agents active although opencode is disabled and ~/.agents doesn't exist: %+v", x)
		}
	}
	// disable beats enable.
	d = targets.Resolve(m, targetkit.Paths{Home: home}, config.Targets{Enable: []string{"opencode"}, Disable: []string{"opencode"}}, noBin)
	for _, x := range d {
		if x.Name == "opencode" && x.Active {
			t.Fatalf("disable didn't win: %+v", x)
		}
	}
	// None: the store alone.
	d = targets.Resolve(&manifest.Manifest{}, targetkit.Paths{Home: home}, config.Targets{}, noBin)
	if got := active(d); !slices.Equal(got, []string{"store"}) {
		t.Fatalf("empty manifest: active = %v", got)
	}
	// Unknown (non-agent) target names in the profile stay enabled as before (tests' fake target).
	d = targets.Resolve(&manifest.Manifest{Targets: []string{"fake"}}, targetkit.Paths{Home: home}, config.Targets{}, noBin)
	if got := active(d); !slices.Equal(got, []string{"store", "fake"}) {
		t.Fatalf("fake target: active = %v", got)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestReservedPaths(t *testing.T) {
	sb := clienttest.New(t)
	home := sb.Paths.Home
	for _, p := range []string{
		".claude/skills/synced", ".claude/skills/synced/x", ".codex/skills/.system", ".codex/skills/.system/SKILL.md",
		".claude/skills/anthropic-skills-1", ".agents/skills/anthropic-skills-x",
	} {
		if !targetkit.ReservedPath(home, filepath.Join(home, p)) {
			t.Errorf("%s should be reserved", p)
		}
	}
	for _, p := range []string{".claude/skills/demo", ".agents/skills/demo", ".codex/skills/legacy", ".claude/rules/quiver.md"} {
		if targetkit.ReservedPath(home, filepath.Join(home, p)) {
			t.Errorf("%s shouldn't be reserved", p)
		}
	}
	for _, id := range []string{"synced", ".system", "anthropic-skills-x"} {
		if !targetkit.ReservedSkillID(id) {
			t.Errorf("%s should be a reserved skill ID", id)
		}
	}
	if targetkit.ReservedSkillID("demo") {
		t.Error("demo is reserved")
	}
}
