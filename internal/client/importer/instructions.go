package importer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	libmanifest "github.com/zeyrie/quiver/internal/manifest"
)

// InstructionTools are the targets with global instructions, in the order their files are merged.
var InstructionTools = []string{manifest.TargetClaudeCode, manifest.TargetOpenCode, manifest.TargetCodex}

// InstructionFile is what one tool reads as its global instructions today.
type InstructionFile struct {
	Tool    string
	Path    string // the file the tool reads
	Content []byte
	// Retire: import takes this file over (backs it up and removes it during the switch-over). False when the
	// tool reads another tool's file (OpenCode falling back to ~/.claude/CLAUDE.md, which Claude Code's import
	// retires).
	Retire   bool
	Segments []Segment
	Note     string // e.g. the missing final newline the renderer adds
}

// Hash is the SHA-256 of the file's content, recorded so the switch-over removes only what was imported.
func (f InstructionFile) Hash() string { return hashOf(f.Content) }

func hashOf(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// ScanInstructions finds each tool's global instructions file (docs/06): ~/.claude/CLAUDE.md for Claude Code;
// OpenCode's global AGENTS.md, or ~/.claude/CLAUDE.md when it has none (OpenCode falls back to it); Codex's
// ~/.codex/AGENTS.md. Files import can't take over exactly are skipped with the reason.
func ScanInstructions(p targetkit.Paths) ([]InstructionFile, []Skipped) {
	var files []InstructionFile
	var skipped []Skipped
	add := func(tool, path string, retire bool, note string) {
		b, reason := readInstructions(path)
		switch {
		case reason == "absent":
			return
		case reason != "":
			if !slices.ContainsFunc(skipped, func(k Skipped) bool { return k.Path == path }) { // OpenCode's fallback is the same file
				skipped = append(skipped, Skipped{Path: path, Reason: reason})
			}
			return
		}
		f := InstructionFile{Tool: tool, Path: path, Content: b, Retire: retire, Note: note}
		if !bytes.HasSuffix(b, []byte("\n")) {
			f.Note = strings.TrimPrefix(f.Note+"; the file doesn't end with a newline, quiver's copy will", "; ")
		}
		f.Segments = Split(b)
		files = append(files, f)
	}

	claudeMD := filepath.Join(p.ClaudeDir(), "CLAUDE.md")
	add(manifest.TargetClaudeCode, claudeMD, true, "")

	ocAgents := p.OpenCodeAgentsMD()
	if b, err := os.ReadFile(ocAgents); err == nil && bytes.Equal(b, []byte(targetkit.OpenCodeAgentsPlaceholder)) { // #nosec G304
		// quiver's own placeholder: OpenCode reads no instructions from it
		add(manifest.TargetOpenCode, claudeMD, false, "OpenCode has quiver's placeholder AGENTS.md; nothing of its own")
	} else if _, err := os.Lstat(ocAgents); err == nil {
		add(manifest.TargetOpenCode, ocAgents, true, "")
	} else {
		add(manifest.TargetOpenCode, claudeMD, false, "OpenCode has no AGENTS.md of its own and reads ~/.claude/CLAUDE.md")
	}

	codexAgents := p.CodexAgentsMD()
	if _, err := os.Lstat(filepath.Join(p.CodexDir(), "AGENTS.override.md")); err == nil {
		if _, err := os.Lstat(codexAgents); err == nil {
			skipped = append(skipped, Skipped{Path: codexAgents, Reason: "Codex reads AGENTS.override.md instead, so import leaves Codex's instructions alone"})
		}
	} else {
		b, err := os.ReadFile(codexAgents) // #nosec G304 -- Codex's global instructions file
		if err == nil && hasQuiverBlock(b) {
			if rest := withoutBlock(b); len(bytes.TrimSpace(rest)) > 0 {
				skipped = append(skipped, Skipped{Path: codexAgents, Reason: "has quiver's block and text of your own around it; move that text into the console by hand"})
			}
			// only quiver's block: already managed
		} else {
			add(manifest.TargetCodex, codexAgents, true, "")
		}
	}
	return files, skipped
}

// readInstructions reads an instructions file; reason is "absent" when there's none, or why it can't be imported.
func readInstructions(path string) ([]byte, string) {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "absent"
	}
	if err != nil {
		return nil, "can't read it: " + plainErr(err)
	}
	if !fi.Mode().IsRegular() {
		return nil, "not a regular file"
	}
	b, err := os.ReadFile(path) // #nosec G304 -- an agent tool's global instructions file
	if err != nil {
		return nil, "can't read it: " + plainErr(err)
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, "empty"
	}
	if !utf8.Valid(b) {
		// The library stores text; another encoding wouldn't come back byte for byte.
		return nil, "not UTF-8; save it as UTF-8 and run import again"
	}
	if hasQuiverBlock(b) || bytes.HasPrefix(b, []byte("<!-- Managed by quiver")) {
		return nil, "already written by quiver"
	}
	return b, ""
}

var markerLine = regexp.MustCompile(`(?m)^[ \t]*<!-- quiver:(begin|end) -->[ \t]*\r?$`)

func hasQuiverBlock(b []byte) bool { return markerLine.Match(b) }

// withoutBlock is b without the lines from quiver's begin marker to its end marker.
func withoutBlock(b []byte) []byte {
	begin := bytes.Index(b, []byte(targetkit.CodexBlockBegin))
	end := bytes.Index(b, []byte(targetkit.CodexBlockEnd))
	if begin < 0 || end < begin {
		return b
	}
	end += len(targetkit.CodexBlockEnd)
	return append(append([]byte(nil), b[:begin]...), b[end:]...)
}

// Fragment is one instruction fragment import creates (or finds in the library).
type Fragment struct {
	Slug     string
	Title    string
	Body     []byte
	Targets  []string // nil: every target
	Position int
	Tools    []string // the tools whose files hold it, in InstructionTools order
}

// fragmentStep is the distance between imported fragments' positions, leaving room to insert between them.
const fragmentStep = 10

// MergeFragments turns each tool's segments into one list of fragments in a common order. A segment that is
// byte-identical in several tools' files (in the same relative order) is one shared fragment; the others are
// limited to their tool. Each tool's fragments, in position order, are exactly its file's segments in order, so
// rendering the profile for that tool gives back its file.
//
// The order is built like a merge of sequences: the first file's segments, then for each next file the longest
// common subsequence with the list so far is shared and the rest is inserted between its neighbours. A tool that
// reads the same file as an earlier one (OpenCode falling back to ~/.claude/CLAUDE.md) shares all of that file's
// fragments without comparing it to itself. Above MaxShareSegments segments in a file, or on the list so far, its
// segments aren't compared and stay that tool's own fragments (notes says so): comparing costs their product in
// time and memory.
func MergeFragments(files []InstructionFile) (frags []Fragment, notes []string) {
	type node struct {
		seg   Segment
		tools []string
	}
	var list []*node
	byPath := map[string][]*node{} // the nodes of each file merged so far, in its order
	for _, tool := range InstructionTools {
		var segs []Segment
		path := ""
		for _, f := range files {
			if f.Tool == tool {
				segs, path = f.Segments, f.Path
			}
		}
		if len(segs) == 0 {
			continue
		}
		if same, ok := byPath[path]; ok && path != "" && len(same) == len(segs) {
			for _, n := range same {
				n.tools = append(n.tools, tool)
			}
			continue
		}
		var pairs [][2]int
		if len(list) > 0 && (len(segs) > MaxShareSegments || len(list) > MaxShareSegments) {
			notes = append(notes, fmt.Sprintf("%s has %d sections; above %d, quiver doesn't look for sections shared with the other tools' files, so its fragments are its own",
				tool, len(segs), MaxShareSegments))
		} else {
			pairs = lcs(segs, list, func(s Segment, n *node) bool { return bytes.Equal(s.Body, n.seg.Body) })
		}
		var mine []*node
		var next []*node
		li, si := 0, 0
		for _, pr := range append(pairs, [2]int{len(segs), len(list)}) {
			for ; si < pr[0]; si++ { // segments of this file before the next shared one
				n := &node{seg: segs[si], tools: []string{tool}}
				next = append(next, n)
				mine = append(mine, n)
			}
			for ; li < pr[1]; li++ { // earlier files' fragments before it
				next = append(next, list[li])
			}
			if pr[0] < len(segs) {
				list[pr[1]].tools = append(list[pr[1]].tools, tool)
				next = append(next, list[pr[1]])
				mine = append(mine, list[pr[1]])
				si, li = pr[0]+1, pr[1]+1
			}
		}
		list = next
		byPath[path] = mine
	}

	out := make([]Fragment, 0, len(list))
	used := map[string]int{}
	for i, n := range list {
		f := Fragment{Title: n.seg.Title, Body: n.seg.Body, Position: (i + 1) * fragmentStep, Tools: n.tools}
		if !slices.Equal(n.tools, InstructionTools) {
			f.Targets, _ = libmanifest.CanonicalTargets(n.tools) // tools are known target names
		}
		base := Slugify(n.seg.Title)
		if f.Targets != nil {
			base = Slugify(n.seg.Title + " " + strings.Join(f.Targets, " "))
		}
		f.Slug = uniqueSlug(base, used)
		out = append(out, f)
	}
	return out, notes
}

// MaxShareSegments is the most sections per file that MergeFragments compares with the other files.
const MaxShareSegments = 2000

// lcs returns the index pairs (into a, into b) of a longest common subsequence, in increasing order.
func lcs[A, B any](a []A, b []B, eq func(A, B) bool) [][2]int {
	n, m := len(a), len(b)
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if eq(a[i], b[j]) {
				dp[i][j] = dp[i+1][j+1] + 1
			} else {
				dp[i][j] = max(dp[i+1][j], dp[i][j+1])
			}
		}
	}
	var out [][2]int
	for i, j := 0, 0; i < n && j < m; {
		switch {
		case eq(a[i], b[j]):
			out = append(out, [2]int{i, j})
			i++
			j++
		case dp[i+1][j] >= dp[i][j+1]:
			i++
		default:
			j++
		}
	}
	return out
}

// Slugify makes a fragment slug from a title: lowercase letters and digits joined by single hyphens, at most 56
// characters (room for a "-NN" suffix), "fragment" when nothing is left.
func Slugify(title string) string {
	// Runs of anything but a-z and 0-9 become one hyphen (a loop, not a regexp: it runs for every fragment).
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
			continue
		}
		dash = true
	}
	s := b.String()
	if len(s) > 56 {
		s = strings.TrimRight(s[:56], "-")
	}
	if s == "" {
		return "fragment"
	}
	return s
}

// uniqueSlug returns base, or base-2, base-3, … when it was used.
func uniqueSlug(base string, used map[string]int) string {
	used[base]++
	if used[base] == 1 {
		return base
	}
	for {
		s := fmt.Sprintf("%s-%d", base, used[base])
		if used[s] == 0 {
			used[s] = 1
			return s
		}
		used[base]++
	}
}
