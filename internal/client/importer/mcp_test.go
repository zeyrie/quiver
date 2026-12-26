package importer

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// Obvious fake credentials: never real ones.
const (
	fakeSecret = "sk-FAKE-0123456789abcdef-NOT-REAL"
	fakeToken  = "fake-bearer-token-ffff"
)

// writeMCPConfigs writes one MCP config file for each tool and returns the paths written.
func writeMCPConfigs(t *testing.T, sb *clienttest.Sandbox, p targetkit.Paths) (openCode, claude, codex string) {
	t.Helper()

	openCode = filepath.Join(p.OpenCodeConfigDir(), "opencode.json")
	// JSONC: a line comment and a trailing comma are allowed.
	sb.WriteFile(t, openCode, `{
  // OpenCode's MCP servers: V1 entries and a V2 block.
  "mcp": {
    "xcode": {"type": "local", "command": ["xcrun", "mcpbridge"]},
    "dokploy": {"type": "local", "command": ["npx", "x"], "environment": {"API_KEY": "`+fakeSecret+`"}},
    "servers": {
      "hub": {"type": "remote", "url": "https://hub.example/mcp", "headers": {"Authorization": "Bearer `+fakeToken+`"}},
    },
  },
}
`)

	claude = p.ClaudeJSON()
	sb.WriteFile(t, claude, `{
  "numStartups": 42,
  "projects": {"/some/path": {"lastUsed": "today"}},
  "mcpServers": {
    "a": {"type": "http", "url": "https://x"},
    "b": {"type": "stdio", "command": "c", "env": {"TOKEN": "`+fakeSecret+`"}}
  }
}
`)

	codex = filepath.Join(p.CodexDir(), "config.toml")
	sb.WriteFile(t, codex, "[mcp_servers.one]\ncommand = \"x\"\n\n"+
		"[mcp_servers.two]\nurl = \"https://y\"\nbearer_token = \""+fakeToken+"\"\n\n"+
		"[mcp_servers.three]\ncommand = \"z\"\n[mcp_servers.three.env]\nKEY = \""+fakeSecret+"\"\n")

	return openCode, claude, codex
}

// recordingRule is a SecretRule stub for importer's tests (package importer can't import doctor, which imports
// importer): it records every server object it gets and says true when the object, JSON-marshalled, contains
// one of the fake secrets. It proves ScanMCP passes each server exactly once and counts what the rule says.
type recordingRule struct {
	secrets []string
	got     []string // one JSON form of each server object, in call order
}

func (r *recordingRule) rule(server any) bool {
	b, _ := json.Marshal(server)
	r.got = append(r.got, string(b))
	for _, s := range r.secrets {
		if strings.Contains(string(b), s) {
			return true
		}
	}
	return false
}

// TestMCPCounts: ScanMCP hands every server (V1 mcp.<name>, V2 mcp.servers.<name>, mcpServers,
// [mcp_servers.<name>]) to the rule exactly once, counts the servers whose rule answer is true, and with a nil
// rule counts servers only.
func TestMCPCounts(t *testing.T) {
	sb := clienttest.New(t)
	p := targetkit.For(sb.Paths)
	openCode, claude, codex := writeMCPConfigs(t, sb, p)

	rule := &recordingRule{secrets: []string{fakeSecret, fakeToken}}
	count := ScanMCP(p, rule.rule)
	if count.Servers != 8 || count.WithSecrets != 5 {
		t.Errorf("totals = %d servers, %d with secrets; want 8, 5", count.Servers, count.WithSecrets)
	}
	if len(rule.got) != 8 {
		t.Fatalf("the rule got %d server objects, want 8 (one per server, passed exactly once): %v", len(rule.got), rule.got)
	}
	seen := map[string]bool{}
	for _, s := range rule.got {
		if seen[s] {
			t.Errorf("a server object was passed twice: %s", s)
		}
		seen[s] = true
	}
	wantTrue := 0
	for _, s := range rule.got {
		for _, secret := range rule.secrets {
			if strings.Contains(s, secret) {
				wantTrue++
				break
			}
		}
	}
	if wantTrue != count.WithSecrets {
		t.Errorf("WithSecrets = %d, want %d (the rule's true answers)", count.WithSecrets, wantTrue)
	}
	// A nil rule counts servers only: no WithSecrets, no calls.
	if only := ScanMCP(p, nil); only.Servers != 8 || only.WithSecrets != 0 {
		t.Errorf("ScanMCP(p, nil) = %d servers, %d with secrets; want 8, 0", only.Servers, only.WithSecrets)
	}
	if len(count.Files) != 3 {
		t.Fatalf("files = %+v, want 3", count.Files)
	}

	// Files are sorted by path; look each up by path so the order doesn't matter here.
	byPath := map[string]MCPFile{}
	for _, f := range count.Files {
		byPath[f.Path] = f
	}
	for _, tc := range []struct {
		name, tool, path     string
		servers, withSecrets int
	}{
		{"opencode", manifest.TargetOpenCode, openCode, 3, 2},
		{"claude-code", manifest.TargetClaudeCode, claude, 2, 1},
		{"codex", manifest.TargetCodex, codex, 3, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, ok := byPath[tc.path]
			if !ok {
				t.Fatalf("no file entry for %s (%s); files = %+v", tc.name, tc.path, count.Files)
			}
			if f.Tool != tc.tool {
				t.Errorf("tool = %q, want %q", f.Tool, tc.tool)
			}
			if f.Servers != tc.servers || f.WithSecrets != tc.withSecrets {
				t.Errorf("%s: %d servers, %d with secrets; want %d, %d", tc.name, f.Servers, f.WithSecrets, tc.servers, tc.withSecrets)
			}
			if f.Problem != "" {
				t.Errorf("%s: unexpected problem %q", tc.name, f.Problem)
			}
		})
	}
}

func TestMCPNoSecretValuesKept(t *testing.T) {
	sb := clienttest.New(t)
	p := targetkit.For(sb.Paths)
	writeMCPConfigs(t, sb, p)

	rule := &recordingRule{secrets: []string{fakeSecret, fakeToken}}
	count := ScanMCP(p, rule.rule)
	// Guard the test itself: the fixture must actually contain the fake secrets.
	if count.WithSecrets == 0 {
		t.Fatal("fixture counted no servers with secrets; test would prove nothing")
	}
	for _, s := range []string{fakeSecret, fakeToken} {
		if strings.Contains(fmt.Sprintf("%#v", count), s) {
			t.Errorf("fmt %%#v of MCPCount contains a secret value: %#v", count)
		}
	}
	b, err := json.Marshal(count)
	if err != nil {
		t.Fatalf("json.Marshal(MCPCount): %v", err)
	}
	for _, s := range []string{fakeSecret, fakeToken} {
		if strings.Contains(string(b), s) {
			t.Errorf("JSON of MCPCount contains a secret value: %s", b)
		}
	}
}

func TestMCPBadFiles(t *testing.T) {
	sb := clienttest.New(t)
	p := targetkit.For(sb.Paths)

	openCode := filepath.Join(p.OpenCodeConfigDir(), "opencode.json")
	sb.WriteFile(t, openCode, "{nope")

	rule := &recordingRule{secrets: []string{fakeSecret, fakeToken}}
	count := ScanMCP(p, rule.rule)
	if len(rule.got) != 0 {
		t.Errorf("a broken file passed %d server objects to the rule, want 0: %v", len(rule.got), rule.got)
	}
	if len(count.Files) != 1 {
		t.Fatalf("files = %+v, want only the bad opencode.json (missing ~/.claude.json and config.toml are skipped)", count.Files)
	}
	f := count.Files[0]
	if f.Path != openCode || f.Tool != manifest.TargetOpenCode {
		t.Errorf("file = %s (%s), want %s (opencode)", f.Path, f.Tool, openCode)
	}
	if f.Problem == "" {
		t.Errorf("bad opencode.json has an empty Problem")
	} else if !strings.Contains(f.Problem, "JSON") {
		t.Errorf("problem = %q, want it to mention JSON", f.Problem)
	}
	if f.Servers != 0 || f.WithSecrets != 0 {
		t.Errorf("bad opencode.json counted %d servers, %d with secrets; want 0, 0", f.Servers, f.WithSecrets)
	}
	if count.Servers != 0 || count.WithSecrets != 0 {
		t.Errorf("totals = %d, %d; want 0, 0", count.Servers, count.WithSecrets)
	}
}
