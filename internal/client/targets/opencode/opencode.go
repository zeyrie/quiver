// Package opencode is the OpenCode (V2) target (docs/06-agent-targets.md). OpenCode reads skills from the
// shared ~/.agents/skills directory (the `agents` target links them there) and from ~/.claude/skills (the
// `claude-code` target), so this adapter writes no skill links of its own. It owns:
//
//   - the rendered instructions: ~/.quiver/rendered/opencode.md, the profile's fragments for OpenCode behind
//     the generated header;
//   - the `instructions` entry in OpenCode's global config (~/.config/opencode/opencode.json, or .jsonc when
//     that file exists), added once and removed cleanly through the JSONC editor (comments, formatting and
//     the user's own entries stay);
//   - an empty ~/.config/opencode/AGENTS.md (the header line only) when ~/.claude/CLAUDE.md exists and the
//     user has none, so OpenCode doesn't fall back to the Claude instructions file. A user's own AGENTS.md
//     is never touched.
//
// MCP servers (mcp.servers.<name>) arrive with phase 4 (QVR-1).
package opencode

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/jsonc"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// Name is the target name in the manifest.
const Name = manifest.TargetOpenCode

// InstructionsKey is the key path of the config edit: the `instructions` array of the global config.
const InstructionsKey = "instructions[]"

// Target is the OpenCode adapter.
type Target struct{}

// New returns the OpenCode target.
func New() Target { return Target{} }

// Name implements apply.Target.
func (Target) Name() string { return Name }

// Roots implements apply.Target: OpenCode's config directory and quiver's rendered-instructions directory.
func (Target) Roots(env apply.Env) []string {
	return []string{targetkit.Paths{Home: env.Home}.OpenCodeConfigDir(), targetkit.RenderedDir(env)}
}

// Editors implements apply.EditorProvider: the JSONC editor, told which instructions entries are quiver's
// (the rendered file).
func (Target) Editors(env apply.Env) []apply.ConfigEditor {
	ours := targetkit.OpenCodeRenderedFile(env)
	return []apply.ConfigEditor{jsonc.Editor{Owned: func(v string) bool { return v == ours }}}
}

// Desired implements apply.Target.
func (Target) Desired(_ context.Context, env apply.Env) ([]apply.Item, error) {
	if env.Manifest == nil {
		return nil, nil
	}
	p := targetkit.Paths{Home: env.Home}
	var items []apply.Item

	// Instructions are part of the profile when the manifest has a key for this target (even an empty
	// list): the rendered file is at least the header line, and the config points at it.
	if _, ok := env.Manifest.Instructions[Name]; ok {
		body, err := targetkit.RenderInstructions(env, Name)
		if err != nil {
			return nil, err
		}
		rendered := targetkit.OpenCodeRenderedFile(env)
		fi := apply.File(rendered, body, 0o644)
		fi.Label = "instructions"
		items = append(items, fi)

		value, err := json.Marshal([]string{rendered})
		if err != nil {
			return nil, err
		}
		items = append(items, apply.ConfigKey(p.OpenCodeConfigFile(), jsonc.Name, InstructionsKey, value))

		if placeholder := agentsPlaceholder(env, p); placeholder != nil {
			items = append(items, *placeholder)
		}
	}
	return items, nil
}

// agentsPlaceholder returns the ~/.config/opencode/AGENTS.md placeholder item when ~/.claude/CLAUDE.md
// exists: OpenCode falls back to the Claude instructions file when there is no global AGENTS.md. The
// placeholder is the generated header line only. A user's own AGENTS.md is never replaced without the
// engine's adopt confirmation (and a file quiver wrote that the user edited is drift, kept).
func agentsPlaceholder(env apply.Env, p targetkit.Paths) *apply.Item {
	if _, err := os.Stat(filepath.Join(p.Home, ".claude", "CLAUDE.md")); err != nil {
		return nil
	}
	body := []byte(targetkit.InstructionHeader(env.Manifest.Profile, env.Manifest.Revision) + "\n")
	it := apply.File(p.OpenCodeAgentsMD(), body, 0o644)
	it.Label = "AGENTS.md placeholder"
	return &it
}
