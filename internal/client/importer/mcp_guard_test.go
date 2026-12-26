package importer

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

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

	count := ScanMCP(p, nil)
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
	if f := countTOML(manifest.TargetCodex, inlineTOML, nil); f.Problem != "is too deeply nested" || f.Servers != 0 {
		t.Errorf("inline-table TOML = %+v, want the too-deeply-nested problem", f)
	}
	// Deeply dotted keys (S1): bare, inline-table and header forms, refused quickly.
	const segs = 2_000_000
	for name, doc := range map[string]string{
		"bare":   strings.Repeat("a.", segs) + "a = 1\n",
		"inline": "x = {" + strings.Repeat("a.", segs) + "a = 1}\n",
		"header": "[" + strings.Repeat("a.", segs) + "a]\n",
		// Nested inline tables whose keys have 99 dots each: no single key is too long, the path is.
		"nested path": "[mcp_servers.x]\ny = " + strings.Repeat("{"+strings.Repeat("a.", 99)+"a = ", 300) + "1" + strings.Repeat("}", 300) + "\n",
	} {
		dotted := filepath.Join(p.CodexDir(), "dotted-"+strings.ReplaceAll(name, " ", "-")+".toml")
		sb.WriteFile(t, dotted, doc)
		start := time.Now()
		f := countTOML(manifest.TargetCodex, dotted, nil)
		if f.Problem != "is too deeply nested" || f.Servers != 0 {
			t.Errorf("%s dotted key = %+v, want the too-deeply-nested problem", name, f)
		}
		if d := time.Since(start); d >= time.Second {
			t.Errorf("%s dotted key: count took %v, want under 1 s", name, d)
		}
	}
}

// TestMCPCountFIFO: a FIFO where a config file should be doesn't hang the MCP count.
func TestMCPCountFIFO(t *testing.T) {
	sb := clienttest.New(t)
	p := targetkit.For(sb.Paths)
	fifo := p.ClaudeJSON()
	if err := os.MkdirAll(filepath.Dir(fifo), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan MCPCount, 1)
	go func() { done <- ScanMCP(p, nil) }()
	select {
	case count := <-done:
		found := false
		for _, f := range count.Files {
			if f.Path == fifo {
				found = true
				if f.Problem != "isn't a regular file" || f.Servers != 0 {
					t.Errorf("claude = %+v, want the not-a-regular-file problem", f)
				}
			}
		}
		if !found {
			t.Errorf("files = %+v, want ~/.claude.json listed", count.Files)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ScanMCP hung on a FIFO")
	}
}
