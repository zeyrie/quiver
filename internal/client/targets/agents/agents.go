// Package agents is the ~/.agents target (docs/06-agent-targets.md). It only places skill symlinks:
// ~/.agents/skills/<id> → ~/.local/share/quiver/skills/<id>. OpenCode and Codex both read skills from there. No
// agent tool reads instructions from ~/.agents, so this target has none.
package agents

import (
	"context"
	"path/filepath"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// Name is the target name in the manifest.
const Name = manifest.TargetAgents

// Target is the ~/.agents adapter.
type Target struct{}

// New returns the ~/.agents target.
func New() Target { return Target{} }

// Name implements apply.Target.
func (Target) Name() string { return Name }

// Roots implements apply.Target: ~/.agents, where the skill symlinks live.
func (Target) Roots(env apply.Env) []string {
	return []string{filepath.Join(env.Paths.Home, ".agents")}
}

// Desired implements apply.Target.
func (Target) Desired(_ context.Context, env apply.Env) ([]apply.Item, error) {
	p := targetkit.Paths{Home: env.Paths.Home}
	return targetkit.SkillItems(targetkit.SkillLinks(env.Manifest, env, p.AgentsSkills())), nil
}
