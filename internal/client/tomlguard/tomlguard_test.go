package tomlguard

import (
	"strings"
	"testing"
)

func TestTooDeep(t *testing.T) {
	deep := []struct{ name, doc string }{
		{"array brackets", strings.Repeat("[", 1_000_000)},
		{"inline tables", "a = " + strings.Repeat("{b = ", 100_000) + "1" + strings.Repeat("}", 100_000)},
		{"braces only", strings.Repeat("{", MaxDepth+1)},
		{"array bracket over a table header", strings.Repeat("[", MaxDepth) + "["},
	}
	for _, tc := range deep {
		if !TooDeep([]byte(tc.doc)) {
			t.Errorf("%s: TooDeep = false, want true", tc.name)
		}
	}
	shallow := []string{
		"",
		"server_url = \"https://quiver.example\"\n[targets]\nenable = [\"codex\"]\ndisable = [\"opencode\"]\n",
		"[mcp_servers.x]\nargs = [\"a\", \"b\"]\n[mcp_servers.y.env]\nX = \"{file:~/x}\"\n",
		strings.Repeat("[a]\n", 100) + strings.Repeat("[", 0),
		strings.Repeat("[", MaxDepth) + strings.Repeat("]", MaxDepth),
	}
	for _, doc := range shallow {
		if TooDeep([]byte(doc)) {
			t.Errorf("TooDeep(%q) = true, want false", doc[:min(len(doc), 40)])
		}
	}
	// Closers without openers don't make later opens deeper.
	if TooDeep([]byte(strings.Repeat("]", 5000) + strings.Repeat("[", MaxDepth))) {
		t.Error("closers counted as opens")
	}
}
