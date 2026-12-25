// Package manifest holds the CLI's view of the resolved manifest a machine fetches from
// GET /api/v1/machines/me/manifest (docs/02-architecture.md, "Desired state → manifest → apply").
//
// It's the CLI's own type, decoded from the public API; the CLI never imports the server's packages.
package manifest

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Agent target names in the manifest (docs/06-agent-targets.md).
const (
	TargetOpenCode   = "opencode"
	TargetClaudeCode = "claude-code"
	TargetCodex      = "codex"
	TargetAgents     = "agents"
)

// AllTargets lists the agent target names in canonical order.
var AllTargets = []string{TargetOpenCode, TargetClaudeCode, TargetCodex, TargetAgents}

// Manifest is the desired state of one machine.
type Manifest struct {
	Revision int64    `json:"revision"`
	Profile  string   `json:"profile"`
	Targets  []string `json:"targets"`
	Editable bool     `json:"editable,omitempty"` // profile setting: store copies of skills are writable
	Skills   []Skill  `json:"skills"`
	// Instructions maps each target to the ordered hashes ("sha256:<hex>") of its instruction fragment
	// bodies (docs/02-architecture.md, "Desired state → manifest → apply"). The CLI fetches each body and
	// renders the file behind the generated header (docs/06, "Instructions"). A target without a key gets no
	// instructions; an empty list gives the header line alone.
	Instructions map[string][]string `json:"instructions,omitempty"`
	MCP          []MCPServer         `json:"mcp,omitempty"`
	Secrets      []SecretRef         `json:"secrets,omitempty"`
}

// Skill is one skill in the manifest.
type Skill struct {
	ID       string `json:"id"`
	Origin   string `json:"origin"` // own | source | installer | local
	Version  int    `json:"version,omitempty"`
	Tree     string `json:"tree,omitempty"` // "sha256:<hex>" of the tree blob (own and source skills)
	Source   string `json:"source,omitempty"`
	Pin      string `json:"pin,omitempty"`
	Path     string `json:"path,omitempty"`
	Optional bool   `json:"optional,omitempty"`
}

// MCPServer is one MCP server entry.
type MCPServer struct {
	Name      string   `json:"name"`
	Mode      string   `json:"mode"`
	URL       string   `json:"url,omitempty"`
	Command   []string `json:"command,omitempty"`
	Platforms []string `json:"platforms,omitempty"`
	Secrets   []string `json:"secrets,omitempty"`
}

// SecretRef names a secret and its version; values come separately.
type SecretRef struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
}

// skillID is the skill ID pattern from docs/06-agent-targets.md.
var skillID = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ValidSkillID reports whether id is a valid skill ID (also safe as a single path component).
func ValidSkillID(id string) bool { return len(id) <= 64 && skillID.MatchString(id) }

// Parse decodes and validates a manifest.
func Parse(data []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		// Server response (a manifest the user wrote in the console, not an agent config file):
		// encoding/json's error quotes at most one character, not a value from a file on this machine.
		return nil, fmt.Errorf("the manifest isn't valid JSON: %w", err)
	}
	for _, s := range m.Skills {
		if !ValidSkillID(s.ID) {
			return nil, fmt.Errorf("the manifest has an invalid skill ID %q", s.ID)
		}
		if s.Tree != "" {
			if _, err := ParseHash(s.Tree); err != nil {
				return nil, fmt.Errorf("skill %s: %w", s.ID, err)
			}
		}
	}
	return &m, nil
}

// ParseHash accepts "sha256:<hex>" or bare hex and returns the lowercase hex digest.
func ParseHash(s string) (string, error) {
	h := strings.TrimPrefix(s, "sha256:")
	if len(h) != 64 {
		return "", fmt.Errorf("invalid content hash %q", s)
	}
	if _, err := hex.DecodeString(h); err != nil {
		return "", fmt.Errorf("invalid content hash %q", s)
	}
	return strings.ToLower(h), nil
}

// Blobs lists the blob hashes the manifest references directly (trees and instruction documents), without
// the files inside trees.
func (m *Manifest) Blobs() []string {
	var out []string
	add := func(s string) {
		if h, err := ParseHash(s); err == nil {
			out = append(out, h)
		}
	}
	for _, s := range m.Skills {
		if s.Tree != "" {
			add(s.Tree)
		}
	}
	for _, hashes := range m.Instructions {
		for _, h := range hashes {
			add(h)
		}
	}
	return out
}

// TreeEntry is one file in a tree blob: canonical JSON [{"path","mode","blob"}] (docs/03-data-model.md).
type TreeEntry struct {
	Path string `json:"path"`
	Mode string `json:"mode"` // octal, e.g. "0644" or "0755"
	Blob string `json:"blob"` // sha256 hex
}

// Executable reports whether the entry's mode has an execute bit.
func (e TreeEntry) Executable() bool {
	var m uint32
	if _, err := fmt.Sscanf(e.Mode, "%o", &m); err != nil {
		return false
	}
	return m&0o111 != 0
}

// MaxTreeFiles is the most files a skill tree may list (the server's limit).
const MaxTreeFiles = 1000

// foldPath is how paths are compared for collisions: Unicode NFC and lower case, like the server, because
// macOS file systems are normalisation- and case-insensitive by default.
func foldPath(p string) string { return strings.ToLower(norm.NFC.String(p)) }

// ParseTree decodes a tree blob and checks it the way the server does: every path is a safe relative path,
// no two paths collide after NFC normalisation and case folding, no file is also a directory, and there are
// at most MaxTreeFiles entries.
func ParseTree(data []byte) ([]TreeEntry, error) {
	var entries []TreeEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		// Server response (a tree blob): encoding/json's error quotes at most one character.
		return nil, fmt.Errorf("invalid tree: %w", err)
	}
	if len(entries) > MaxTreeFiles {
		return nil, fmt.Errorf("tree lists %d files; at most %d are allowed", len(entries), MaxTreeFiles)
	}
	seen := map[string]string{}
	dirs := map[string]bool{}
	for i := range entries {
		e := &entries[i]
		if err := safeRelPath(e.Path); err != nil {
			return nil, err
		}
		f := foldPath(e.Path)
		if other, dup := seen[f]; dup {
			return nil, fmt.Errorf("tree lists %q and %q, which are the same file on a case-insensitive file system", other, e.Path)
		}
		seen[f] = e.Path
		for d := path.Dir(f); d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
		h, err := ParseHash(e.Blob)
		if err != nil {
			return nil, fmt.Errorf("tree entry %q: %w", e.Path, err)
		}
		e.Blob = h
	}
	for f, p := range seen {
		if dirs[f] {
			return nil, fmt.Errorf("tree lists %q both as a file and as a directory", p)
		}
	}
	return entries, nil
}

func safeRelPath(p string) error {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.Contains(p, "\x00") {
		return fmt.Errorf("unsafe path in tree: %q", p)
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("unsafe path in tree: %q", p)
		}
	}
	return nil
}

// ErrNoManifest is returned when there's no cached manifest to fall back to.
var ErrNoManifest = errors.New("no manifest has been fetched yet")
