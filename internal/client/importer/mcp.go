package importer

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"

	"github.com/BurntSushi/toml"
	"github.com/tailscale/hujson"

	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/client/tomlguard"
)

// MCP servers aren't imported in phase 1: they need the vault for their secrets (docs/05, import step 4). Import
// only counts them, so it can say what waits for the vault. It never reads a secret value: it decides from key
// names alone whether a server has inline secrets (a non-empty env, environment or headers table, or a key named
// like a token, key, secret or password), and keeps nothing but the counts. MCP config files stay untouched.

// MCPFile is one tool's MCP config file and what it holds.
type MCPFile struct {
	Tool        string
	Path        string
	Servers     int
	WithSecrets int
	Problem     string // the file couldn't be parsed; counted as zero
}

// MCPCount is every MCP config file import looked at.
type MCPCount struct {
	Files       []MCPFile
	Servers     int
	WithSecrets int
}

var (
	// secretKeyName matches key names that usually hold a credential.
	secretKeyName = regexp.MustCompile(`(?i)(token|secret|password|passwd|api[_-]?key|apikey|authorization|bearer|credential|private[_-]?key)`)
	// secretTables are tables whose entries are usually credentials or carry them (env vars, HTTP headers).
	secretTables = map[string]bool{"env": true, "environment": true, "headers": true, "http_headers": true, "env_http_headers": true}
)

// ScanMCP counts the MCP servers in OpenCode's, Claude Code's and Codex's config files.
func ScanMCP(p targetkit.Paths) MCPCount {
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
		}))
	}
	out.add(countJSON(manifest.TargetClaudeCode, p.ClaudeJSON(), func(doc map[string]any) []any {
		m, _ := doc["mcpServers"].(map[string]any)
		var servers []any
		for _, s := range m {
			servers = append(servers, s)
		}
		return servers
	}))
	out.add(countTOML(manifest.TargetCodex, filepath.Join(p.CodexDir(), "config.toml")))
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
func countJSON(tool, path string, servers func(map[string]any) []any) *MCPFile {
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
		if hasInlineSecrets(obj) {
			f.WithSecrets++
		}
	}
	return f
}

// countTOML counts Codex's [mcp_servers.<name>] tables.
func countTOML(tool, path string) *MCPFile {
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
		if hasInlineSecrets(s) {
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

// hasInlineSecrets decides from key names and value kinds only, never from a value's text.
func hasInlineSecrets(obj map[string]any) bool {
	for k, v := range obj {
		switch val := v.(type) {
		case map[string]any:
			if secretTables[k] && len(val) > 0 {
				return true
			}
			if hasInlineSecrets(val) {
				return true
			}
		case string:
			if secretKeyName.MatchString(k) && val != "" {
				return true
			}
		}
	}
	return false
}
