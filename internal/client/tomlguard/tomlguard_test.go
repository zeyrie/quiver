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
		// Each level's string holds a closer: strings don't decrement the depth.
		{"closers inside basic strings", "a = " + strings.Repeat(`"]", [`, 1_000_000)},
		{"closers inside literal strings", "a = " + strings.Repeat("'''] ''', [", 1_000_000)},
		// Lines of comments holding closers between opens: comments don't decrement the depth.
		{"closers inside comments", "a = " + strings.Repeat("[\n# ]]]]\n", 1_000_000)},
		{"closers inside a multi-line basic string", "a = " + strings.Repeat(`["""]]]""",`, 100_000)},
		{"closers inside a multi-line literal string", "a = " + strings.Repeat("[''']]]''',", 100_000)},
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
		strings.Repeat("[a]\n", 100),
		strings.Repeat("[", MaxDepth) + strings.Repeat("]", MaxDepth),
		// Brackets inside strings and comments neither count nor close.
		"[a]\n# ]]] { # a comment with ] and [\nx = \"]]]] {{{\" # trailing comment ]]\ny = ']]]' ## [[[\nz = \"\"\"\n}}}\n]]]\n\"\"\"\nw = '''\n]]]\n'''\n",
		// A quote or backslash inside a string doesn't end it.
		"a = \"quote \\\" and ]]{{ here\"\nb = \"\\\\\" # ]]]\n",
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
	// An unterminated string ends the scan (the parser rejects the file); brackets in it don't count.
	if TooDeep([]byte("a = \"" + strings.Repeat("[", 5000))) {
		t.Error("an unterminated basic string was counted")
	}
	if TooDeep([]byte("a = '''" + strings.Repeat("[", 5000))) {
		t.Error("an unterminated multi-line literal string was counted")
	}
}
