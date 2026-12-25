// Package targets is the registry of target adapters the CLI knows (docs/06-agent-targets.md). Each adapter
// lives in its own subpackage and implements apply.Target. The agent tool adapters (opencode, claude-code,
// codex, agents) arrive with QVR-9; until then only the built-in skill store is registered.
package targets

import (
	"slices"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/store"
)

// All returns every registered target. Order matters: the store comes first, so skill directories exist
// before the symlinks pointing at them.
func All() []apply.Target {
	return []apply.Target{store.New()}
}

// Enabled returns the names of the targets to plan for: the store, the manifest's targets, and `agents` when
// OpenCode or Codex is enabled (both read skills from ~/.agents/skills).
func Enabled(m *manifest.Manifest) []string {
	out := []string{store.Name}
	if m == nil {
		return out
	}
	out = append(out, m.Targets...)
	if (slices.Contains(m.Targets, "opencode") || slices.Contains(m.Targets, "codex")) && !slices.Contains(m.Targets, "agents") {
		out = append(out, "agents")
	}
	return out
}
