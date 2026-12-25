// Package claudecode is the Claude Code target (docs/06-agent-targets.md). It places skill symlinks in
// ~/.claude/skills/<id> → ~/.local/share/quiver/skills/<id> and writes the user-level rule file quiver owns,
// ~/.claude/rules/quiver.md. It never touches ~/.claude/CLAUDE.md or the user's other rule files (`quiver import`
// retires CLAUDE.md once its content is in fragments: docs/05, "Import").
//
// MCP servers (~/.claude.json) arrive with phase 4 (QVR-1); the adapter leaves them alone.
package claudecode

import (
	"context"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// Name is the target name in the manifest.
const Name = manifest.TargetClaudeCode

// Target is the Claude Code adapter.
type Target struct{}

// New returns the Claude Code target.
func New() Target { return Target{} }

// Name implements apply.Target.
func (Target) Name() string { return Name }

// Roots implements apply.Target: ~/.claude (skills and rules).
func (Target) Roots(env apply.Env) []string {
	return []string{targetkit.ForEnv(env).ClaudeDir()}
}

// Desired implements apply.Target: a skill symlink per skill and, when the manifest has fragments for
// Claude Code, the rules file.
func (Target) Desired(_ context.Context, env apply.Env) ([]apply.Item, error) {
	p := targetkit.ForEnv(env)
	items := targetkit.SkillItems(targetkit.SkillLinks(env.Manifest, env, p.ClaudeSkills()))
	// Instructions are part of the profile when the manifest has a key for this target: with no fragments
	// the file is the header line only (quiver's placeholder). Without the key the file isn't desired.
	if env.Manifest == nil {
		return items, nil
	}
	if _, ok := env.Manifest.Instructions[Name]; !ok {
		return items, nil
	}
	body, err := targetkit.RenderInstructions(env, Name)
	if err != nil {
		return nil, err
	}
	it := apply.File(p.ClaudeRulesFile(), body, 0o644)
	it.Label = "instructions"
	items = append(items, it)
	return items, nil
}
