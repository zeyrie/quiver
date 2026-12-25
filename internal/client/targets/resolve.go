// Package targets is the registry of target adapters the CLI knows (docs/06-agent-targets.md). Each adapter
// lives in its own subpackage and implements apply.Target. The built-in skill store is always on; the agent
// tool adapters are opencode, claude-code, codex and agents.
package targets

import (
	"slices"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/config"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/agents"
	"github.com/zeyrie/quiver/internal/client/targets/claudecode"
	"github.com/zeyrie/quiver/internal/client/targets/codex"
	"github.com/zeyrie/quiver/internal/client/targets/opencode"
	"github.com/zeyrie/quiver/internal/client/targets/store"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// All returns every registered target. Order matters: the store comes first, so skill directories exist
// before the symlinks pointing at them; agents (the shared ~/.agents/skills links) comes before the tools
// that read them.
func All() []apply.Target {
	return []apply.Target{store.New(), agents.New(), claudecode.New(), opencode.New(), codex.New()}
}

// Decision says whether a target runs on this machine and why.
type Decision struct {
	Name      string
	Active    bool
	Installed bool // the tool (or ~/.agents) was detected on this machine
	InProfile bool // the profile lists it (for agents: or OpenCode/Codex does)
	Forced    bool // turned on with [targets] enable though it isn't installed
	Reason    string
}

// Resolve decides which targets run for a manifest, a machine home directory and the [targets] override in
// config.toml (docs/05-cli-and-sync.md, "Which targets run"). A target runs when the profile lists it AND the
// tool is installed here, unless the override says otherwise:
//
//   - [targets] disable = ["opencode"]: never, even when installed and in the profile;
//   - [targets] enable = ["codex"]: even when the tool isn't detected on this machine (it still has to be in
//     the profile's targets);
//   - `agents` is implied whenever OpenCode or Codex runs (both read skills from ~/.agents/skills): it runs
//     when it's listed in the profile and installed (~/.agents exists), or forced on with enable, or when
//     OpenCode or Codex runs.
//
// The store always runs. lookPath finds a tool's binary on PATH (exec.LookPath in production; nil = none,
// for tests).
func Resolve(m *manifest.Manifest, home string, cfg config.Targets, lookPath func(string) (string, error)) []Decision {
	out := []Decision{{Name: store.Name, Active: true, InProfile: true, Reason: "skill store, always on"}}
	inProfile := func(name string) bool { return m != nil && slices.Contains(m.Targets, name) }
	disabled := func(name string) bool { return slices.Contains(cfg.Disable, name) }
	enabled := func(name string) bool { return slices.Contains(cfg.Enable, name) }

	dec := map[string]*Decision{}
	for _, name := range manifest.AllTargets {
		d := &Decision{Name: name, InProfile: inProfile(name)}
		d.Installed = targetkit.Installed(name, home, lookPath)
		switch {
		case disabled(name):
			d.Reason = "disabled in config.toml ([targets] disable)"
		case name == manifest.TargetAgents:
			// Filled in below, once OpenCode and Codex are decided.
		case !d.InProfile:
			d.Reason = "not in the profile's targets"
		case d.Installed:
			d.Active, d.Reason = true, "installed and in the profile"
		case enabled(name):
			d.Active, d.Forced, d.Reason = true, true, "enabled in config.toml ([targets] enable); not detected on this machine"
		default:
			d.Reason = "not installed on this machine (add it to [targets] enable in config.toml to run it anyway)"
		}
		dec[name] = d
	}
	if a := dec[manifest.TargetAgents]; !disabled(manifest.TargetAgents) {
		impliedBy := ""
		for _, tool := range []string{manifest.TargetOpenCode, manifest.TargetCodex} {
			if dec[tool].Active {
				impliedBy = tool
				break
			}
		}
		listed := inProfile(manifest.TargetAgents)
		switch {
		case listed && a.Installed:
			a.Active, a.Reason = true, "installed and in the profile"
		case listed && enabled(manifest.TargetAgents):
			a.Active, a.Forced, a.Reason = true, true, "enabled in config.toml ([targets] enable)"
		case impliedBy != "" && enabled(manifest.TargetAgents):
			a.Active, a.Forced, a.Reason = true, true, "enabled in config.toml ([targets] enable); implied by "+impliedBy
		case impliedBy != "":
			a.Active, a.Reason = true, "implied by "+impliedBy+" (it reads ~/.agents/skills)"
		case listed:
			a.Reason = "not installed on this machine (add it to [targets] enable in config.toml to run it anyway)"
		default:
			a.Reason = "not in the profile's targets"
		}
		a.InProfile = listed || impliedBy != ""
	}
	for _, name := range manifest.AllTargets {
		out = append(out, *dec[name])
	}
	// Targets that aren't agent tools (tests' fake target, or a target a newer manifest names): listed in
	// the profile is enough; there's nothing to detect on the machine.
	if m != nil {
		for _, name := range m.Targets {
			if !slices.Contains(manifest.AllTargets, name) && !slices.Contains(cfg.Disable, name) {
				out = append(out, Decision{Name: name, Active: true, InProfile: true, Reason: "listed in the profile"})
			}
		}
	}
	return out
}

// Names returns the names of the active targets, in registry order (store first).
func Names(decisions []Decision) []string {
	var out []string
	for _, d := range decisions {
		if d.Active {
			out = append(out, d.Name)
		}
	}
	return out
}
