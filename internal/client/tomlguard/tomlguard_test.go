package tomlguard

import (
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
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

// TestDeeplyDottedKeys (S1): keys with millions of dotted segments (bare key, inline-table key, table header)
// are refused quickly; a legitimate key, quoted segments with dots inside, and a long float array aren't.
func TestDeeplyDottedKeys(t *testing.T) {
	const n = 2_000_000
	deep := []struct{ name, doc string }{
		{"bare dotted key", strings.Repeat("a.", n) + "a = 1\n"},
		{"inline-table dotted key", "x = {" + strings.Repeat("a.", n) + "a = 1}\n"},
		{"table header", "[" + strings.Repeat("a.", n) + "a]\n"},
		{"quoted segments around outside dots", `"` + strings.Repeat("a.", n) + `"` + strings.Repeat(".b", MaxKeySegments+1) + " = 1\n"},
	}
	for _, tc := range deep {
		start := time.Now()
		if !TooDeep([]byte(tc.doc)) {
			t.Errorf("%s: TooDeep = false, want true", tc.name)
		}
		if d := time.Since(start); d >= time.Second {
			t.Errorf("%s: TooDeep took %v, want under 1 s", tc.name, d)
		}
	}
	// A legitimate 20-segment key in all three forms still parses.
	key := strings.Repeat("a.", 19) + "a"
	for _, doc := range []string{
		key + " = 1\n",
		"x = {" + key + " = 1}\n",
		"[" + key + "]\n",
	} {
		if TooDeep([]byte(doc)) {
			t.Errorf("TooDeep(%q) = true, want false", doc[:40])
		}
		var m map[string]any
		if _, err := toml.Decode(doc, &m); err != nil {
			t.Errorf("a legitimate 20-segment key (%q) doesn't parse: %v", doc[:40], err)
		}
	}
	// A quoted segment's dots inside don't count; only the dots outside do.
	inside := `"` + strings.Repeat("a.", 500) + `".b.c = 1` + "\n"
	if TooDeep([]byte(inside)) {
		t.Error("dots inside a quoted key segment were counted")
	}
	legit := []string{
		idiomatic(),
		"x = [" + strings.TrimSuffix(strings.Repeat("1.5, ", 100_000), ", ") + "]\n",
		"x = [\n" + strings.Repeat("1.25, # one point two five\n", 50_000) + "]\n",
	}
	for _, doc := range legit {
		if TooDeep([]byte(doc)) {
			t.Errorf("TooDeep(legitimate, %d bytes) = true, want false", len(doc))
		}
	}
}

// TestNestedPathSegments: nested inline tables (or arrays of them) whose keys have 99 dots each are refused
// quickly although no single key is over MaxKeySegments: the parser's cost grows with the whole path. Shallow
// nesting with short keys still parses.
func TestNestedPathSegments(t *testing.T) {
	key99 := strings.Repeat("a.", 99) + "a"
	deep := []struct{ name, doc string }{
		{"inline tables, 300 levels", "x = " + strings.Repeat("{"+key99+" = ", 300) + "1" + strings.Repeat("}", 300) + "\n"},
		{"inline tables, 2 levels", "x = {" + key99 + " = {" + key99 + " = 1}}\n"},
		{"arrays of inline tables, 300 levels", key99 + " = " + strings.Repeat("[{"+key99+" = ", 300) + "1" + strings.Repeat("}]", 300) + "\n"},
	}
	for _, tc := range deep {
		start := time.Now()
		if !TooDeep([]byte(tc.doc)) {
			t.Errorf("%s: TooDeep = false, want true", tc.name)
		}
		if d := time.Since(start); d >= 100*time.Millisecond {
			t.Errorf("%s: TooDeep took %v, want well under a second", tc.name, d)
		}
	}
	legit := []string{
		// 10 levels, short keys.
		"x = " + strings.Repeat("{a = ", 10) + "1" + strings.Repeat("}", 10) + "\n",
		// 10 levels, 5-segment keys (40 dots along the path), and siblings at each level.
		"x = " + strings.Repeat("{b = 2, a.b.c.d.e = ", 10) + "1" + strings.Repeat(", c = 3}", 10) + "\n",
		// Arrays of inline tables, a few levels.
		"servers = [{name = \"a\", env = {A_B = \"1.2.3\"}}, {name = \"b\", args = [\"--x\", \"1.5\"]}]\n",
		// Sibling dotted keys inside one inline table don't add up.
		"x = {a.b.c.d.e.f.g.h.i.j = 1, k.l.m.n.o.p.q.r.s.t = 2}\n",
		idiomatic(),
	}
	for _, doc := range legit {
		if TooDeep([]byte(doc)) {
			t.Errorf("TooDeep(%q) = true, want false", doc[:min(len(doc), 60)])
		}
		var m map[string]any
		if _, err := toml.Decode(doc, &m); err != nil {
			t.Errorf("legitimate nesting (%q) doesn't parse: %v", doc[:min(len(doc), 60)], err)
		}
	}
	// Siblings: many inline tables side by side, each with a 99-dot key, don't add up (the path pops at `}`).
	siblings := "x = [" + strings.TrimSuffix(strings.Repeat("{"+key99+" = 1}, ", 50), ", ") + "]\n"
	if TooDeep([]byte(siblings)) {
		t.Error("sibling inline tables were summed as one path")
	}
}

// idiomatic is a realistic config.toml: dots in URLs, versions and comments, table headers, arrays.
func idiomatic() string {
	return `# quiver config: see https://quiver.example/docs/v1.2.3
server_url = "https://quiver.example"
machine_id = "m-1"
[targets]
enable = ["codex"] # e.g. 1.2.3
disable = ["opencode"]
[mcp_servers.hub]
url = "https://hub.example/mcp"
args = ["--version", "1.2.3", "-y"]
[profiles.work.extra]
note = 'single.quoted.dots'
float = 3.14159
`
}
