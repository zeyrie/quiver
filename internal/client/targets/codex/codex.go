// Package codex is the Codex target (docs/06-agent-targets.md). Codex reads skills from the shared
// ~/.agents/skills directory (the agents target handles that), so this adapter owns Codex's global
// instructions: a marked block in ~/.codex/AGENTS.md between <!-- quiver:begin --> and <!-- quiver:end -->.
// The rest of that file is the user's and is never touched. Codex only reads the first 32 KiB of its
// instructions files, so a result of 32 KiB or more is refused with an error instead of being written.
//
// MCP servers (~/.codex/config.toml) arrive with phase 4 (QVR-1).
package codex

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// Name is the target name in the manifest.
const Name = manifest.TargetCodex

// Target is the Codex adapter.
type Target struct{}

// New returns the Codex target.
func New() Target { return Target{} }

// Name implements apply.Target.
func (Target) Name() string { return Name }

// Roots implements apply.Target: ~/.codex (AGENTS.md).
func (Target) Roots(env apply.Env) []string {
	return []string{targetkit.Paths{Home: env.Paths.Home}.CodexDir()}
}

// Desired implements apply.Target: the managed block with the rendered instructions, when the manifest has
// an instructions key for Codex (an empty list gives the header line alone).
func (Target) Desired(_ context.Context, env apply.Env) ([]apply.Item, error) {
	if env.Manifest == nil {
		return nil, nil
	}
	if _, ok := env.Manifest.Instructions[Name]; !ok {
		return nil, nil
	}
	body, err := targetkit.RenderInstructions(env, Name)
	if err != nil {
		return nil, err
	}
	path := targetkit.Paths{Home: env.Paths.Home}.CodexAgentsMD()
	it := apply.Block(path, targetkit.CodexBlockBegin, targetkit.CodexBlockEnd, body)
	it.Label = "instructions"
	// The 32 KiB check looks at the file as it is on disk now; the engine plans the item from this same
	// file. If the result would be too big, the item is an error in the plan: nothing is written.
	if err := checkSize(path, body); err != nil {
		it.Err = err
	}
	return []apply.Item{it}, nil
}

// checkSize refuses a block that would push ~/.codex/AGENTS.md to 32 KiB or more. A file that exists but
// can't be read is left to the engine (its observation reports the error); a missing one counts as empty.
func checkSize(path string, body []byte) error {
	existing, err := os.ReadFile(path) // #nosec G304 -- the user's own Codex config
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			existing = nil
		} else {
			return nil
		}
	}
	return targetkit.CheckCodexAgentsSize(existing, body)
}
