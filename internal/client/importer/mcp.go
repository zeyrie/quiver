package importer

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"sort"

	"github.com/BurntSushi/toml"
	"github.com/tailscale/hujson"

	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/client/tomlguard"
)

// MCP servers aren't imported in phase 1: they need the vault for their secrets (docs/05, import step 4). Import
// only counts them, so it can say what waits for the vault. Whether a server holds a plain-text secret is
// decided by the same rule as `quiver doctor`'s secret scan (doctor.HasPlainTextSecret, passed in as a
// SecretRule): values are looked at in memory only, the rule keeps nothing, and import keeps only counts.
// Nothing is printed, logged, stored or sent; MCP config files stay untouched.

// SecretRule reports whether one MCP server's table (a parsed JSON or TOML object) holds a plain-text secret.
// In the CLI it is doctor.HasPlainTextSecret, so import and doctor use the same value rule. A nil rule counts
// servers only.
type SecretRule func(server any) bool

// MCPFile is one tool's MCP config file and what it holds.
type MCPFile struct {
	Tool    string
	Path    string
	Servers int
	// WithSecrets is how many of the servers hold at least one plain-text secret (by the SecretRule).
	WithSecrets int
	Problem     string // the file couldn't be parsed; counted as zero
}

// MCPCount is every MCP config file import looked at.
type MCPCount struct {
	Files       []MCPFile
	Servers     int
	WithSecrets int // servers with at least one plain-text secret
}

// ScanMCP counts the MCP servers in OpenCode's, Claude Code's and Codex's config files. hasSecret decides
// which of them hold plain-text secrets; nil counts servers only (WithSecrets stays 0).
func ScanMCP(p targetkit.Paths, hasSecret SecretRule) MCPCount {
	var out MCPCount
	for _, f := range p.OpenCodeConfigFiles() {
		out.add(countJSON(manifest.TargetOpenCode, f, func(doc map[string]any) []any {
			mcp, _ := doc["mcp"].(map[string]any)
			var servers []any
			for name, v := range mcp {
				if name == "servers" {
					if v2, ok := v.(map[string]any); ok {
						for _, s := range v2 {
							servers = append(servers, s)
						}
					}
					continue
				}
				servers = append(servers, v) // V1: mcp.<name>
			}
			return servers
		}, hasSecret))
	}
	out.add(countJSON(manifest.TargetClaudeCode, p.ClaudeJSON(), func(doc map[string]any) []any {
		m, _ := doc["mcpServers"].(map[string]any)
		var servers []any
		for _, s := range m {
			servers = append(servers, s)
		}
		return servers
	}, hasSecret))
	out.add(countTOML(manifest.TargetCodex, filepath.Join(p.CodexDir(), "config.toml"), hasSecret))
	sort.SliceStable(out.Files, func(i, j int) bool { return out.Files[i].Path < out.Files[j].Path })
	return out
}

func (c *MCPCount) add(f *MCPFile) {
	if f == nil {
		return
	}
	c.Files = append(c.Files, *f)
	c.Servers += f.Servers
	c.WithSecrets += f.WithSecrets
}

// countJSON parses a JSON or JSONC file and counts the servers servers() finds in it. A missing file is nil.
func countJSON(tool, path string, servers func(map[string]any) []any, hasSecret SecretRule) *MCPFile {
	data, err := fsx.ReadRegular(path, mcpConfigLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	f := &MCPFile{Tool: tool, Path: path}
	if problem := readProblem(err); problem != "" {
		f.Problem = problem
		return f
	}
	// Fixed messages only: hujson's and encoding/json's errors can quote the input, so they are discarded.
	std, err := hujson.Standardize(data)
	if err != nil {
		f.Problem = "isn't valid JSON"
		return f
	}
	var doc map[string]any
	if err := json.Unmarshal(std, &doc); err != nil {
		f.Problem = "isn't a JSON object"
		return f
	}
	for _, s := range servers(doc) {
		obj, ok := s.(map[string]any)
		if !ok {
			continue
		}
		f.Servers++
		if hasSecret != nil && hasSecret(obj) {
			f.WithSecrets++
		}
	}
	return f
}

// countTOML counts Codex's [mcp_servers.<name>] tables.
func countTOML(tool, path string, hasSecret SecretRule) *MCPFile {
	data, err := fsx.ReadRegular(path, mcpConfigLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	f := &MCPFile{Tool: tool, Path: path}
	if problem := readProblem(err); problem != "" {
		f.Problem = problem
		return f
	}
	if tomlguard.TooDeep(data) {
		f.Problem = "is too deeply nested"
		return f
	}
	var doc struct {
		Servers map[string]map[string]any `toml:"mcp_servers"`
	}
	if _, err := toml.Decode(string(data), &doc); err != nil {
		f.Problem = "isn't valid TOML"
		return f
	}
	for _, s := range doc.Servers {
		f.Servers++
		if hasSecret != nil && hasSecret(s) {
			f.WithSecrets++
		}
	}
	return f
}

// mcpConfigLimit caps the MCP config files import reads (an agent tool's config, scanned, never kept).
const mcpConfigLimit = 16 << 20

// readProblem names why a config file couldn't be read, with fixed text ("" when err is nil).
func readProblem(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, fsx.ErrNotRegular):
		return "isn't a regular file"
	case errors.Is(err, fsx.ErrTooLarge):
		return "is larger than 16 MiB"
	}
	return "can't read it"
}
