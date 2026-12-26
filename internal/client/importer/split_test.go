package importer

import (
	"bytes"
	"errors"
	"math/rand"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/content"
)

// memBlobs is an in-memory blob cache for the renderer.
type memBlobs map[string][]byte

func (m memBlobs) Get(h string) ([]byte, error) {
	b, ok := m[h]
	if !ok {
		return nil, errors.New("no blob " + h)
	}
	return b, nil
}

func (memBlobs) Tree(string) ([]manifest.TreeEntry, error) { return nil, errors.New("no trees") }

// render runs the real renderer over bodies for target, as a manifest would list them.
func render(t *testing.T, target string, bodies [][]byte) []byte {
	t.Helper()
	blobs := memBlobs{}
	var hashes []string
	for _, b := range bodies {
		h := content.HashBytes(b).Prefixed()
		blobs[h] = b
		hashes = append(hashes, h)
	}
	m := &manifest.Manifest{Revision: 7, Profile: "main", Instructions: map[string][]string{target: hashes}}
	out, err := targetkit.RenderInstructions(apply.Env{Manifest: m, Blobs: blobs}, target)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// want is the documented byte-identity rule: quiver's header line, a blank line, then the file exactly (with a
// final newline added if it had none).
func want(doc []byte) []byte {
	return append([]byte(targetkit.InstructionHeader("main", 7)+"\n\n"), Rendered(doc)...)
}

func bodiesOf(segs []Segment) [][]byte {
	out := make([][]byte, 0, len(segs))
	for _, s := range segs {
		out = append(out, s.Body)
	}
	return out
}

var splitDocs = map[string]string{
	"preamble and sections": "Intro line.\n\n# One\n\nText one.\n\n# Two\n\nText two.\n",
	"title with sections":   "# Title\n\nAbout.\n\n## A\n\na\n\n## B\n\nb\n",
	"no final newline":      "# A\n\na\n\n# B\n\nb",
	"extra blank lines":     "# A\n\na\n\n\n\n# B\n\nb\n\n\n",
	"no blank before":       "# A\na\n# B\nb\n\n# C\nc\n",
	"crlf":                  "# A\r\n\r\na\r\n\r\n# B\r\n\r\nb\r\n",
	"heading in fence":      "# A\n\n```sh\n# not a heading\n```\n\n# B\n\nb\n",
	"tilde fence":           "# A\n\n~~~\n# no\n~~~\n\n# B\n",
	"single heading":        "# Only\n\nbody\n",
	"no headings":           "just text\nmore\n",
	"leading blank lines":   "\n\n# A\n\na\n\n# B\n\nb\n",
	"closing hashes":        "# A #\n\na\n\n# B ##\n\nb\n",
	"indented heading":      "   # A\n\na\n\n   # B\n",
	"empty sections":        "# A\n\n# B\n\n# C\n",
	"trailing spaces":       "# A  \n\na  \n\n# B\n\nb   ",
}

// Rendering a file's segments through the real renderer gives back the file (TestSplit... byte-identical rule).
func TestSplitRenderParity(t *testing.T) {
	for name, doc := range splitDocs {
		t.Run(name, func(t *testing.T) {
			segs := Split([]byte(doc))
			if got := render(t, manifest.TargetClaudeCode, bodiesOf(segs)); !bytes.Equal(got, want([]byte(doc))) {
				t.Errorf("render differs:\n got %q\nwant %q", got, want([]byte(doc)))
			}
			if got := RenderBodies(bodiesOf(segs)); !bytes.Equal(got, Rendered([]byte(doc))) {
				t.Errorf("RenderBodies differs: %q", got)
			}
		})
	}
}

func TestSplitWhere(t *testing.T) {
	titles := func(doc string) []string {
		var out []string
		for _, s := range Split([]byte(doc)) {
			out = append(out, s.Title)
		}
		return out
	}
	cases := []struct {
		name string
		doc  string
		want []string
	}{
		{"preamble is its own fragment", splitDocs["preamble and sections"], []string{"Preamble", "One", "Two"}},
		{"splits at the shallowest repeated level", splitDocs["title with sections"], []string{"Title", "A", "B"}},
		{"no blank line keeps pieces together", splitDocs["no blank before"], []string{"A", "C"}},
		{"crlf isn't split", splitDocs["crlf"], []string{"A"}},
		{"fenced # isn't a heading", splitDocs["heading in fence"], []string{"A", "B"}},
		{"one heading: one fragment", splitDocs["single heading"], []string{"Only"}},
		{"no headings: one fragment", splitDocs["no headings"], []string{"Preamble"}},
		{"leading blank lines stay with the first", splitDocs["leading blank lines"], []string{"A", "B"}},
		{"closing hashes are dropped", splitDocs["closing hashes"], []string{"A", "B"}},
	}
	for _, c := range cases {
		if got := titles(c.doc); !slices.Equal(got, c.want) {
			t.Errorf("%s: titles %q, want %q", c.name, got, c.want)
		}
	}
	if l := SplitLevel([]byte("# T\n\n## a\n\n### x\n\n## b\n")); l != 2 {
		t.Errorf("SplitLevel = %d, want 2", l)
	}
	// The body is the piece without the newline the renderer adds back as the separator.
	segs := Split([]byte("# A\n\na\n\n# B\n"))
	if string(segs[0].Body) != "# A\n\na\n" || string(segs[1].Body) != "# B\n" {
		t.Errorf("bodies %q %q", segs[0].Body, segs[1].Body)
	}
	if segs := Split([]byte("# A\n\na\n\n# B")); string(segs[1].Body) != "# B\n" {
		t.Errorf("last body gets the final newline: %q", segs[1].Body)
	}
}

// Random markdown-ish documents round-trip through Split and the real renderer.
func TestSplitRenderParityRandom(t *testing.T) {
	r := rand.New(rand.NewSource(10)) // #nosec G404 -- test data
	parts := []string{"# H\n", "## h\n", "text\n", "\n", "\n\n", "```\n", "# in?\n", "  # x\n", "\r\n", "tail", "### d\n", "~~~\n"}
	for i := 0; i < 3000; i++ {
		var b strings.Builder
		for n := r.Intn(14); n >= 0; n-- {
			b.WriteString(parts[r.Intn(len(parts))])
		}
		doc := []byte(b.String())
		if len(bytes.TrimSpace(doc)) == 0 {
			continue // empty files aren't imported
		}
		segs := Split(doc)
		if got := render(t, manifest.TargetCodex, bodiesOf(segs)); !bytes.Equal(got, want(doc)) {
			t.Fatalf("doc %q:\n got %q\nwant %q", doc, got, want(doc))
		}
	}
}

// Every tool's fragments, filtered and ordered as the server's manifest does, render to that tool's file.
func TestMergeFragmentsRenderParity(t *testing.T) {
	claude := "Shared preamble.\n\n# Style\n\nBe terse.\n\n# Claude only\n\nUse tools.\n\n# Git\n\nCommit often.\n"
	opencode := "Shared preamble.\n\n# Style\n\nBe terse.\n\n# OpenCode bits\n\nPlugins.\n\n# Git\n\nCommit often.\n"
	codex := "# Style\n\nBe verbose.\n\n# Git\n\nCommit often."
	files := []InstructionFile{
		{Tool: manifest.TargetClaudeCode, Content: []byte(claude), Segments: Split([]byte(claude))},
		{Tool: manifest.TargetOpenCode, Content: []byte(opencode), Segments: Split([]byte(opencode))},
		{Tool: manifest.TargetCodex, Content: []byte(codex), Segments: Split([]byte(codex))},
	}
	frags, _ := MergeFragments(files)
	for _, f := range files {
		var bodies [][]byte
		for _, fr := range frags { // positions ascend in the slice already
			if fr.Targets == nil || slices.Contains(fr.Targets, f.Tool) {
				bodies = append(bodies, fr.Body)
			}
		}
		if got := render(t, f.Tool, bodies); !bytes.Equal(got, want(f.Content)) {
			t.Errorf("%s:\n got %q\nwant %q", f.Tool, got, want(f.Content))
		}
	}

	byTitle := map[string][]Fragment{}
	for i, fr := range frags {
		if fr.Position != (i+1)*10 {
			t.Errorf("%s at position %d, want %d", fr.Slug, fr.Position, (i+1)*10)
		}
		byTitle[fr.Title] = append(byTitle[fr.Title], fr)
	}
	// Shared by all three: no targets. Shared by two: both listed (canonical order). One tool: just it.
	// Codex's Git section lacks the final newline, which the renderer adds anyway: still one shared fragment.
	if g := byTitle["Git"]; len(g) != 1 || g[0].Targets != nil {
		t.Errorf("Git fragments: %+v", g)
	}
	if p := byTitle["Preamble"]; len(p) != 1 || !slices.Equal(p[0].Targets, []string{"opencode", "claude-code"}) {
		t.Errorf("Preamble: %+v", p)
	}
	if s := byTitle["Style"]; len(s) != 2 {
		t.Errorf("Style: want a shared one and Codex's own, got %+v", s)
	}
	if c := byTitle["Claude only"]; len(c) != 1 || !slices.Equal(c[0].Targets, []string{"claude-code"}) || c[0].Slug != "claude-only-claude-code" {
		t.Errorf("Claude only: %+v", c)
	}
	slugs := map[string]bool{}
	for _, fr := range frags {
		if slugs[fr.Slug] {
			t.Errorf("duplicate slug %s", fr.Slug)
		}
		slugs[fr.Slug] = true
	}
}

// Identical files in all three tools become fragments shared by every target.
func TestMergeFragmentsAllShared(t *testing.T) {
	doc := "# A\n\na\n\n# B\n\nb\n"
	var files []InstructionFile
	for _, tool := range InstructionTools {
		files = append(files, InstructionFile{Tool: tool, Content: []byte(doc), Segments: Split([]byte(doc))})
	}
	frags, _ := MergeFragments(files)
	if len(frags) != 2 || frags[0].Targets != nil || frags[1].Targets != nil || frags[0].Slug != "a" {
		t.Errorf("frags: %+v", frags)
	}
}

func TestSlugifyAndSuggestProfile(t *testing.T) {
	for in, want := range map[string]string{"Hello, World!": "hello-world", "  ": "fragment", "Use `git` & tests": "use-git-tests"} {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
	// A hostname that gives nothing usable suggests "imported-" plus four random lowercase base32 characters
	// (a-z2-7), never "main": every account has main from sign-up and an import grant can only create a new
	// profile (ADR-017), so "main" would always be refused. The random suffix keeps two machines from colliding.
	for in, want := range map[string]string{"Ann's MacBook.local": "anns-macbook", "build-01.example.com": "build-01"} {
		if got := SuggestProfile(in); got != want {
			t.Errorf("SuggestProfile(%q) = %q, want %q", in, got, want)
		}
	}
	fallback := regexp.MustCompile(`^imported-[a-z2-7]{4}$`)
	for _, host := range []string{"", "   ", "fragment"} {
		got := SuggestProfile(host)
		if !fallback.MatchString(got) || !manifest.ValidSkillID(got) {
			t.Errorf("SuggestProfile(%q) = %q, want imported- and four chars of a-z2-7 (a valid slug)", host, got)
		}
	}
	// The random suffix comes from the source it is given, and two fallbacks differ (across a few draws).
	if got := suggestProfile("", func(n int) string { return strings.Repeat("a", n) }); got != "imported-aaaa" {
		t.Errorf("suggestProfile with a fixed suffix = %q, want imported-aaaa", got)
	}
	seen := map[string]bool{}
	for range 20 {
		seen[SuggestProfile("")] = true
	}
	if len(seen) < 2 {
		t.Errorf("20 fallbacks gave one value (%v); the suffix isn't random", seen)
	}
}
