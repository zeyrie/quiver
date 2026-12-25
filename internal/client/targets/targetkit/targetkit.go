// Package targetkit holds what the agent target adapters share: where each tool keeps its files, how a
// machine's installation is detected, which skill directories are quiver's, how instruction documents are
// rendered and which paths are reserved (docs/06-agent-targets.md).
package targetkit

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/paths"
	execmanifest "github.com/zeyrie/quiver/internal/manifest"
)

// Paths of the agent tools, resolved from the user's home directory and XDG config base directory.
type Paths struct {
	Home string
	// ConfigHome is the XDG config base directory ($XDG_CONFIG_HOME when absolute, else ~/.config), for tools
	// that follow XDG (OpenCode). "" means ~/.config.
	ConfigHome string
}

// For returns the agent tool paths for quiver's resolved layout: the same HOME and XDG_CONFIG_HOME the paths
// package read, never the process environment directly.
func For(p paths.Paths) Paths { return Paths{Home: p.Home, ConfigHome: p.XDGConfigHome} }

// ForEnv is For(env.Paths).
func ForEnv(env apply.Env) Paths { return For(env.Paths) }

// AgentsSkills is the shared skill directory read by OpenCode and Codex: ~/.agents/skills.
func (p Paths) AgentsSkills() string { return filepath.Join(p.Home, ".agents", "skills") }

// ClaudeSkills is Claude Code's skill directory: ~/.claude/skills.
func (p Paths) ClaudeSkills() string { return filepath.Join(p.Home, ".claude", "skills") }

// OpenCodeConfigDir is where OpenCode keeps its global config: $XDG_CONFIG_HOME/opencode when
// XDG_CONFIG_HOME is an absolute path, otherwise ~/.config/opencode (as OpenCode itself decides).
func (p Paths) OpenCodeConfigDir() string {
	base := p.ConfigHome
	if base == "" {
		base = filepath.Join(p.Home, ".config")
	}
	return filepath.Join(base, "opencode")
}

// OpenCodeConfigFile returns OpenCode's global config file: opencode.jsonc when it exists (also when both
// exist: OpenCode reads both, and the .jsonc one is the newer default), otherwise opencode.json. When neither
// exists it's opencode.json, the name OpenCode documents, which the adapter then creates.
func (p Paths) OpenCodeConfigFile() string {
	dir := p.OpenCodeConfigDir()
	jsonc := filepath.Join(dir, "opencode.jsonc")
	if _, err := os.Stat(jsonc); err == nil {
		return jsonc
	}
	return filepath.Join(dir, "opencode.json")
}

// OpenCodeConfigFiles returns the config file OpenCode reads, in order of preference: both opencode.jsonc
// and opencode.json, whichever exist (both when both do).
func (p Paths) OpenCodeConfigFiles() []string {
	dir := p.OpenCodeConfigDir()
	var out []string
	for _, name := range []string{"opencode.jsonc", "opencode.json"} {
		f := filepath.Join(dir, name)
		if _, err := os.Stat(f); err == nil {
			out = append(out, f)
		}
	}
	return out
}

// OpenCodeAgentsMD is ~/.config/opencode/AGENTS.md, OpenCode's global instructions file. The adapter keeps a
// placeholder there (OpenCodeAgentsPlaceholder) so OpenCode doesn't fall back to ~/.claude/CLAUDE.md.
func (p Paths) OpenCodeAgentsMD() string { return filepath.Join(p.OpenCodeConfigDir(), "AGENTS.md") }

// ClaudeDir is Claude Code's config directory: ~/.claude.
func (p Paths) ClaudeDir() string { return filepath.Join(p.Home, ".claude") }

// ClaudeRulesFile is the user-level rule file quiver owns: ~/.claude/rules/quiver.md.
func (p Paths) ClaudeRulesFile() string { return filepath.Join(p.ClaudeDir(), "rules", "quiver.md") }

// ClaudeJSON is Claude Code's main state file, ~/.claude.json.
func (p Paths) ClaudeJSON() string { return filepath.Join(p.Home, ".claude.json") }

// CodexDir is Codex's config directory: ~/.codex.
func (p Paths) CodexDir() string { return filepath.Join(p.Home, ".codex") }

// CodexAgentsMD is Codex's global instructions file: ~/.codex/AGENTS.md.
func (p Paths) CodexAgentsMD() string { return filepath.Join(p.CodexDir(), "AGENTS.md") }

// RenderedDir is where OpenCode's rendered instructions live: ~/.local/share/quiver/rendered.
func RenderedDir(env apply.Env) string { return env.Paths.Rendered() }

// OpenCodeRenderedFile is the rendered instruction file for OpenCode.
func OpenCodeRenderedFile(env apply.Env) string {
	return filepath.Join(RenderedDir(env), "opencode.md")
}

// --- installation detection --------------------------------------------------------------------------------

// Installed reports whether tool's files or binary exist on this machine. lookPath finds a binary on PATH:
// exec.LookPath in production; nil finds none (detection by files only, for tests). The rules (docs/06):
//
//   - opencode: its config directory ($XDG_CONFIG_HOME/opencode or ~/.config/opencode) exists,
//     opencode.json(c) exists, or the `opencode` binary is on PATH.
//   - claude-code: ~/.claude exists, ~/.claude.json exists, or the `claude` binary is on PATH.
//   - codex: ~/.codex exists, or the `codex` binary is on PATH.
//   - agents: ~/.agents exists, or OpenCode or Codex is installed (both read ~/.agents/skills).
func Installed(tool string, p Paths, lookPath func(string) (string, error)) bool {
	if lookPath == nil {
		lookPath = noBinaries
	}
	dirExists := func(p string) bool {
		fi, err := os.Stat(p)
		return err == nil && fi.IsDir()
	}
	fileExists := func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	}
	bin := func(name string) bool {
		_, err := lookPath(name)
		return err == nil
	}
	switch tool {
	case manifest.TargetOpenCode:
		return dirExists(p.OpenCodeConfigDir()) || len(p.OpenCodeConfigFiles()) > 0 || bin("opencode")
	case manifest.TargetClaudeCode:
		return dirExists(p.ClaudeDir()) || fileExists(p.ClaudeJSON()) || bin("claude")
	case manifest.TargetCodex:
		return dirExists(p.CodexDir()) || bin("codex")
	case manifest.TargetAgents:
		return dirExists(filepath.Join(p.Home, ".agents")) ||
			Installed(manifest.TargetOpenCode, p, lookPath) || Installed(manifest.TargetCodex, p, lookPath)
	}
	return false
}

// --- reserved names ----------------------------------------------------------------------------------------

// ReservedSkillID reports whether a skill ID must never be written: Claude Code's synced skills
// directory (~/.claude/skills/synced/), anthropic-skills* directories (the user's or Anthropic's), and
// Codex's built-in skills directory (~/.codex/skills/.system). Quiver never owns a skill with such an ID.
func ReservedSkillID(id string) bool {
	return id == "synced" || id == ".system" || strings.HasPrefix(id, "anthropic-skills")
}

// ReservedPath reports whether path is or is inside a reserved location (docs/06 rule 6): Claude Code's
// synced skills, Codex's built-in skills and anthropic-skills* directories. SkillLinks skips such paths, so
// adapters never emit items there. Paths are compared relative to home.
func ReservedPath(home, path string) bool {
	rel, err := filepath.Rel(home, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return false
	}
	rel = filepath.ToSlash(rel)
	for _, r := range []string{".claude/skills/synced", ".codex/skills/.system"} {
		if rel == r || strings.HasPrefix(rel, r+"/") {
			return true
		}
	}
	if strings.HasPrefix(rel, ".claude/skills/anthropic-skills") || strings.HasPrefix(rel, ".agents/skills/anthropic-skills") ||
		strings.HasPrefix(rel, ".codex/skills/anthropic-skills") {
		return true
	}
	return false
}

// --- skills ------------------------------------------------------------------------------------------------

// SkillLink is one symlink to create: Path → Target.
type SkillLink struct {
	ID     string
	Path   string // where the symlink lives, e.g. ~/.agents/skills/<id>
	Target string // the skill's store directory: ~/.local/share/quiver/skills/<id>
}

// SkillLinks returns the symlinks under dir (e.g. ~/.agents/skills) for the manifest's skills that have a tree,
// which the store target builds in ~/.local/share/quiver/skills. Skills without a tree (installed by other tools)
// aren't linked yet. Reserved IDs and paths are skipped: quiver never links or replaces them.
func SkillLinks(m *manifest.Manifest, env apply.Env, dir string) []SkillLink {
	if m == nil {
		return nil
	}
	var out []SkillLink
	for _, s := range m.Skills {
		path := filepath.Join(dir, s.ID)
		if s.Tree == "" || ReservedSkillID(s.ID) || ReservedPath(env.Paths.Home, path) {
			continue
		}
		out = append(out, SkillLink{ID: s.ID, Path: path, Target: env.SkillDir(s.ID)})
	}
	return out
}

// SkillItems turns SkillLinks into Symlink items, labelled "skill <id>".
func SkillItems(links []SkillLink) []apply.Item {
	items := make([]apply.Item, 0, len(links))
	for _, l := range links {
		it := apply.Symlink(l.Path, l.Target)
		it.Label = "skill " + l.ID
		items = append(items, it)
	}
	return items
}

// --- instructions ------------------------------------------------------------------------------------------

// InstructionHeader is the generated header line of every rendered instruction document (docs/06). The server
// renders the same line (internal/manifest.InstructionHeader), and this wrapper keeps the client tests and the importer
// reading it from one place.
func InstructionHeader(profile string, revision int64) string {
	return execmanifest.InstructionHeader(profile, revision)
}

// RenderInstructions renders a target's instruction document from the manifest, byte-for-byte as the server
// does (internal/domain/library RenderInstructions, docs/04): the generated header line, a newline; then,
// when there are fragments, a blank line and each fragment body in manifest order, each ending with a newline
// and separated by a blank line. With no fragments the file is just the header line. The manifest lists the
// fragment body hashes per target; the bodies come from env.Blobs.
func RenderInstructions(env apply.Env, target string) ([]byte, error) {
	m := env.Manifest
	if m == nil {
		return nil, nil
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "%s\n", InstructionHeader(m.Profile, m.Revision))
	hashes := m.Instructions[target]
	if len(hashes) == 0 {
		return out.Bytes(), nil
	}
	bodies := make([][]byte, 0, len(hashes))
	for _, h := range hashes {
		if env.Blobs == nil {
			return nil, fmt.Errorf("rendering instructions for %s: no blob cache", target)
		}
		b, err := env.Blobs.Get(h)
		if err != nil {
			return nil, fmt.Errorf("rendering instructions for %s: %w", target, err)
		}
		bodies = append(bodies, b)
	}
	out.WriteByte('\n')
	for i, body := range bodies {
		out.Write(body)
		if !bytes.HasSuffix(body, []byte("\n")) {
			out.WriteByte('\n')
		}
		if i < len(bodies)-1 {
			out.WriteByte('\n')
		}
	}
	return out.Bytes(), nil
}

// OpenCodePlaceholderLabel is the label of the placeholder's item in plans.
const OpenCodePlaceholderLabel = "AGENTS.md placeholder"

// OpenCodeAgentsPlaceholder is the whole content of the ~/.config/opencode/AGENTS.md placeholder. It's
// fixed (no profile, no revision), so it never changes once written: a user's edits to it are drift that's
// kept, never a conflict. Its first line is how the adapter recognises the file as quiver's.
const OpenCodeAgentsPlaceholder = "<!-- Managed by quiver: a placeholder so OpenCode doesn't also load ~/.claude/CLAUDE.md. Quiver's instructions for OpenCode are in rendered/opencode.md in quiver's data directory (quiver status shows where). -->\n"

// HasInstructions reports whether the manifest has instruction fragments for target.
func HasInstructions(m *manifest.Manifest, target string) bool {
	return m != nil && len(m.Instructions[target]) > 0
}

// MaxCodexAgentsBytes is Codex's limit on the total size of its global AGENTS.md: 32 KiB.
const MaxCodexAgentsBytes = 32 * 1024

// CodexBlockBegin and CodexBlockEnd are the markers around quiver's block in ~/.codex/AGENTS.md (the same
// markers the managed-block item uses).
const (
	CodexBlockBegin = "<!-- quiver:begin -->"
	CodexBlockEnd   = "<!-- quiver:end -->"
)

// CheckCodexAgentsSize reports an error when ~/.codex/AGENTS.md, with quiver's block set to body, would be
// at least MaxCodexAgentsBytes bytes: Codex only reads the first 32 KiB of its instructions files, and the
// limit includes project AGENTS.md files. existing is the file's current content (nil when there's none).
//
// It measures exactly what the engine would write (apply.SetBlock), markers included. A malformed block is
// left to the engine, which reports it.
func CheckCodexAgentsSize(existing, body []byte) error {
	next, err := apply.SetBlock(existing, CodexBlockBegin, CodexBlockEnd, body)
	if err != nil {
		return nil
	}
	if len(next) >= MaxCodexAgentsBytes {
		return fmt.Errorf("the result would be %d bytes, over the 32 KiB Codex allows for AGENTS.md in total (including project files); shorten the instructions", len(next))
	}
	return nil
}

// noBinaries is the lookPath that finds nothing.
func noBinaries(string) (string, error) { return "", exec.ErrNotFound }
