package targets_test

import (
	"os/exec"
	"testing"

	"github.com/zeyrie/quiver/internal/client/config"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

func TestResolveNilLookPathFindsNoBinaries(t *testing.T) {
	home := t.TempDir()
	m := &manifest.Manifest{Targets: []string{"opencode", "claude-code", "codex"}}

	byName := func(d []targets.Decision) map[string]targets.Decision {
		out := map[string]targets.Decision{}
		for _, x := range d {
			out[x.Name] = x
		}
		return out
	}

	// A nil lookPath never looks at the real PATH: it finds no binaries, so an empty home has nothing
	// installed.
	d := byName(targets.Resolve(m, targetkit.Paths{Home: home}, config.Targets{}, nil))
	for _, name := range []string{"opencode", "claude-code", "codex", "agents"} {
		x, ok := d[name]
		if !ok {
			t.Fatalf("%s missing from decisions: %+v", name, d)
		}
		if x.Active || x.Installed {
			t.Errorf("%s with nil lookPath: active=%v installed=%v, want both false", name, x.Active, x.Installed)
		}
	}

	// A stub that finds only the claude binary makes claude-code installed and active (it's in the profile).
	claudeOnly := func(name string) (string, error) {
		if name == "claude" {
			return "/usr/local/bin/claude", nil
		}
		return "", exec.ErrNotFound
	}
	d = byName(targets.Resolve(m, targetkit.Paths{Home: home}, config.Targets{}, claudeOnly))
	if cc := d["claude-code"]; !cc.Installed || !cc.Active {
		t.Fatalf("claude-code with claude stub: %+v, want installed and active", cc)
	}
	for _, name := range []string{"opencode", "codex", "agents"} {
		if x := d[name]; x.Active || x.Installed {
			t.Errorf("%s with claude-only stub: active=%v installed=%v, want both false", name, x.Active, x.Installed)
		}
	}
}
