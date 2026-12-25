package importer

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// TestMCPCountDeepFiles: a deeply nested TOML or JSON config doesn't crash the MCP count (no recursion), it's
// reported as a fixed problem with no servers counted.
func TestMCPCountDeepFiles(t *testing.T) {
	sb := clienttest.New(t)
	p := targetkit.For(sb.Paths)
	codex := filepath.Join(p.CodexDir(), "config.toml")
	sb.WriteFile(t, codex, strings.Repeat("[", 1_000_000))
	openCode := filepath.Join(p.OpenCodeConfigDir(), "opencode.json")
	sb.WriteFile(t, openCode, strings.Repeat("[", 1_000_000))
	claude := p.ClaudeJSON()
	sb.WriteFile(t, claude, strings.Repeat("[", 1_000_000))
	inlineTOML := filepath.Join(p.CodexDir(), "inline.toml")
	sb.WriteFile(t, inlineTOML, "a = "+strings.Repeat("{b = ", 100_000)+"1"+strings.Repeat("}", 100_000))

	count := ScanMCP(p)
	byPath := map[string]MCPFile{}
	for _, f := range count.Files {
		byPath[f.Path] = f
	}
	if f, ok := byPath[codex]; !ok || f.Problem != "is too deeply nested" || f.Servers != 0 {
		t.Errorf("codex = %+v, want the too-deeply-nested problem", f)
	}
	if f, ok := byPath[openCode]; !ok || f.Problem != "isn't valid JSON" || f.Servers != 0 {
		t.Errorf("opencode = %+v, want the isn't-valid-JSON problem", f)
	}
	if f, ok := byPath[claude]; !ok || f.Problem != "isn't valid JSON" || f.Servers != 0 {
		t.Errorf("claude = %+v, want the isn't-valid-JSON problem", f)
	}
	if f := countTOML(manifest.TargetCodex, inlineTOML); f.Problem != "is too deeply nested" || f.Servers != 0 {
		t.Errorf("inline-table TOML = %+v, want the too-deeply-nested problem", f)
	}
}
