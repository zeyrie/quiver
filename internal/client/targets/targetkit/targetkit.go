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
)

// Paths of one agent tool, resolved from the user's home directory.
type Paths struct {
	Home string
}

// AgentsSkills is the shared skill directory read by OpenCode and Codex: ~/.agents/skills.
func (p Paths) AgentsSkills() string { return filepath.Join(p.Home, ".agents", "skills") }

// ClaudeSkills is Claude Code's skill directory: ~/.claude/skills.
func (p Paths) ClaudeSkills() string { return filepath.Join(p.Home, ".claude", "skills") }

// OpenCodeConfigDir is Where OpenCode keeps its global config: ~/.config/opencode.
func (p Paths) OpenCodeConfigDir() string { return filepath.Join(p.Home, ".config", "opencode") }

// OpenCodeConfigFile returns OpenCode's global config file, preferring opencode.jsonc over opencode.json
// when both exist (OpenCode reads both; the .jsonc one is the newer default). When neither exists it's the
// .jsonc path is not created for the user: the adapter creates opencode.json, the name OpenCode documents.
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

// OpenCodeAgentsMD is the empty placeholder ~/.config/opencode/AGENTS.md the adapter keeps so OpenCode
// doesn't fall back to ~/.claude/CLAUDE.md.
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

// RenderedDir is where OpenCode's rendered instructions live: ~/.quiver/rendered.
func RenderedDir(env apply.Env) string { return filepath.Join(env.QuiverHome, "rendered") }

// OpenCodeRenderedFile is the rendered instruction file for OpenCode.
func OpenCodeRenderedFile(env apply.Env) string {
	return filepath.Join(RenderedDir(env), "opencode.md")
}

// --- installation detection --------------------------------------------------------------------------------

// Installed reports whether tool's files or binary exist on this machine. The rules (docs/06):
//
//   - opencode: ~/.config/opencode exists, or the `opencode` binary is on PATH.
//   - claude-code: ~/.claude exists, ~/.claude.json exists, or the `claude` binary is on PATH.
//   - codex: ~/.codex exists, or the `codex` binary is on PATH.
//   - agents: ~/.agents exists, or OpenCode or Codex is installed (both read ~/.agents/skills).
func Installed(tool string, home string, lookPath func(string) (string, error)) bool {
	if lookPath == nil {
		lookPath = lookPathDefault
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
	p := Paths{Home: home}
	switch tool {
	case manifest.TargetOpenCode:
		return dirExists(p.OpenCodeConfigDir()) || len(p.OpenCodeConfigFiles()) > 0 || bin("opencode")
	case manifest.TargetClaudeCode:
		return dirExists(p.ClaudeDir()) || fileExists(p.ClaudeJSON()) || bin("claude")
	case manifest.TargetCodex:
		return dirExists(p.CodexDir()) || bin("codex")
	case manifest.TargetAgents:
		return dirExists(filepath.Join(home, ".agents")) ||
			Installed(manifest.TargetOpenCode, home, lookPath) || Installed(manifest.TargetCodex, home, lookPath)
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

// ReservedPath reports whether path is or is inside a reserved location (docs/06 rule 6). Adapters never
// emit items there, and the engine refuses them if they do. Paths are compared relative to home.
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
	Target string // the skill's store directory: ~/.quiver/skills/<id>
}

// SkillLinks returns the symlinks for the manifest's skills (those with a tree: own and source skills live
// in the store, installer and local ones live where their tool put them) under dir (e.g. ~/.agents/skills).
// Reserved names are skipped: quiver never links or replaces them.
func SkillLinks(m *manifest.Manifest, env apply.Env, dir string) []SkillLink {
	if m == nil {
		return nil
	}
	var out []SkillLink
	for _, s := range m.Skills {
		if s.Tree == "" || ReservedSkillID(s.ID) {
			continue
		}
		out = append(out, SkillLink{ID: s.ID, Path: filepath.Join(dir, s.ID), Target: env.SkillDir(s.ID)})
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

// InstructionHeader is the generated header line of every rendered instruction document (docs/06).
func InstructionHeader(profile string, revision int64) string {
	return fmt.Sprintf("<!-- Managed by quiver (profile: %s, revision %d). Edit in the console or with `quiver instructions edit`. -->", profile, revision)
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
// The result is computed the way the engine's managed block does it (apply.setBlock): the block replaces
// the text between the markers, or is appended after the user's text with a blank line between.
func CheckCodexAgentsSize(existing, body []byte) error {
	body = normalizeCodexBody(body)
	next := append([]byte(nil), existing...)
	if i := bytes.Index(existing, []byte(CodexBlockBegin)); i >= 0 {
		if j := bytes.Index(existing[i:], []byte(CodexBlockEnd)); j >= 0 {
			end := i + j + len(CodexBlockEnd)
			if end < len(existing) && existing[end] == '\n' {
				end++
			}
			next = append(append(next[:i], body...), existing[end:]...)
		} else {
			return nil // malformed: the engine's block check reports it
		}
	} else {
		if len(existing) > 0 {
			if existing[len(existing)-1] != '\n' {
				next = append(next, '\n')
			}
			if !bytes.HasSuffix(next, []byte("\n\n")) {
				next = append(next, '\n')
			}
		}
		next = append(next, CodexBlockBegin+"\n"...)
		next = append(next, body...)
		next = append(next, CodexBlockEnd+"\n"...)
	}
	if len(next) >= MaxCodexAgentsBytes {
		return fmt.Errorf("the result would be %d bytes, over the 32 KiB Codex allows for AGENTS.md in total (including project files); shorten the instructions", len(next))
	}
	return nil
}

// normalizeCodexBody makes a non-empty block body end with a newline (the engine does the same, so the end
// marker sits on its own line).
func normalizeCodexBody(body []byte) []byte {
	if len(body) > 0 && body[len(body)-1] != '\n' {
		return append(append([]byte(nil), body...), '\n')
	}
	return body
}

func lookPathDefault(name string) (string, error) { return exec.LookPath(name) }
