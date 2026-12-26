// Package opencode is the OpenCode (V2) target (docs/06-agent-targets.md). OpenCode reads skills from the
// shared ~/.agents/skills directory (the `agents` target links them there) and from ~/.claude/skills (the
// `claude-code` target), so this adapter writes no skill links of its own. It owns:
//
//   - the rendered instructions: ~/.local/share/quiver/rendered/opencode.md (quiver's data directory), the
//     profile's fragments for OpenCode behind the generated header;
//   - the `instructions` entry in OpenCode's global config (~/.config/opencode/opencode.json, or .jsonc when
//     that file exists), added once and removed cleanly through the JSONC editor (comments, formatting and
//     the user's own entries stay);
//   - a placeholder ~/.config/opencode/AGENTS.md (one fixed comment line) when ~/.claude/CLAUDE.md exists
//     and the user has no AGENTS.md of their own, so OpenCode doesn't fall back to the Claude instructions
//     file. A user's own AGENTS.md is never touched.
//
// MCP servers (mcp.servers.<name>) arrive with phase 4 (QVR-1).
package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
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

// Roots implements apply.Target: OpenCode's config directory and quiver's rendered-instructions directory. A
// rendered file from before QUIVER_HOME or XDG_DATA_HOME changed is elsewhere: when state.json records this target
// writing a file with exactly the rendered file's shape (<dir>/rendered/opencode.md), that one file is a root too
// (never its directory, so nothing else there can be touched), and the next sync removes it (QVR-32) instead of
// failing on it every time. It's skipped when the `rendered` directory itself is a symlink.
func (Target) Roots(env apply.Env) []string {
	roots := []string{targetkit.ForEnv(env).OpenCodeConfigDir(), targetkit.RenderedDir(env)}
	for _, f := range env.RecordedFiles(Name) {
		if isRenderedFile(f) && filepath.Dir(f) != targetkit.RenderedDir(env) && realDir(filepath.Dir(f)) {
			roots = append(roots, f)
		}
	}
	return roots
}

// realDir reports whether dir (the old `rendered` directory) is itself a real directory, or gone: then the file
// in it is gone too, and its record is only forgotten. A symlink there (or anything else) is skipped. Its
// ancestors are trusted like those of quiver's other roots (a symlinked /var or ~/.local/share is fine).
func realDir(dir string) bool {
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	return err == nil && fi.IsDir()
}

// isRenderedFile reports whether v is a clean absolute path shaped like the rendered file: <dir>/rendered/opencode.md.
func isRenderedFile(v string) bool {
	return filepath.IsAbs(v) && filepath.Clean(v) == v &&
		filepath.Base(v) == renderedName && filepath.Base(filepath.Dir(v)) == "rendered"
}

// renderedName is the rendered file's name in quiver's rendered directory (targetkit.OpenCodeRenderedFile).
const renderedName = "opencode.md"

// Editors implements apply.EditorProvider: the JSONC editor, told which instructions entries are quiver's: the
// rendered file's current path, and the exact entries state.json records quiver adding (a path from before
// QUIVER_HOME or XDG_DATA_HOME changed, say), so a stale entry is replaced or removed instead of forgotten (QVR-32).
// A user's entry that only looks like quiver's is never matched.
func (Target) Editors(env apply.Env) []apply.ConfigEditor {
	ours := map[string]bool{targetkit.OpenCodeRenderedFile(env): true}
	for _, v := range env.RecordedEntries(Name, InstructionsKey) {
		ours[v] = true
	}
	return []apply.ConfigEditor{jsonc.Editor{Owned: func(v string) bool { return ours[v] }}}
}

// Desired implements apply.Target.
func (Target) Desired(_ context.Context, env apply.Env) ([]apply.Item, error) {
	if env.Manifest == nil {
		return nil, nil
	}
	p := targetkit.ForEnv(env)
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
		entry := apply.ConfigKey(p.OpenCodeConfigFile(), jsonc.Name, InstructionsKey, value)
		entry.Entries = []string{rendered}
		items = append(items, entry)

		if placeholder := agentsPlaceholder(env, p); placeholder != nil {
			items = append(items, *placeholder)
		}
	}
	return items, nil
}

// agentsPlaceholder returns the ~/.config/opencode/AGENTS.md placeholder item when ~/.claude/CLAUDE.md
// exists (OpenCode falls back to the Claude instructions file when there is no global AGENTS.md), and only
// when AGENTS.md is missing or already quiver's: recorded in state.json, or exactly the placeholder's
// content. A user's own AGENTS.md is never part of the plan, so it never shows up as an adopt and --adopt never
// replaces it (only `quiver import` retires it, once its content is in fragments: docs/05, "Import"). The content
// is fixed, so edits to the placeholder stay as kept drift.
func agentsPlaceholder(env apply.Env, p targetkit.Paths) *apply.Item {
	if _, err := os.Stat(filepath.Join(p.Home, ".claude", "CLAUDE.md")); err != nil {
		return nil
	}
	path := p.OpenCodeAgentsMD()
	if !env.Recorded(path) && !missingOrPlaceholder(path) {
		return nil
	}
	it := apply.File(path, []byte(targetkit.OpenCodeAgentsPlaceholder), 0o644)
	it.Label = targetkit.OpenCodePlaceholderLabel
	return &it
}

// missingOrPlaceholder reports whether nothing is at path, or a regular file holding exactly the placeholder.
// Anything else (including the placeholder line followed by the user's own text) (the user's file, a symlink,
// something unreadable) is the user's.
func missingOrPlaceholder(path string) bool {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	b, err := os.ReadFile(path) // #nosec G304 -- OpenCode's global instructions file
	if err != nil {
		return false
	}
	return bytes.Equal(b, []byte(targetkit.OpenCodeAgentsPlaceholder))
}
