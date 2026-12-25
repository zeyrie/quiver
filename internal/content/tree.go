package content

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/zeyrie/quiver/internal/apperr"
)

// Error codes for content validation, so clients can branch on them.
const (
	CodeUnsafePath         = "unsafe_path"
	CodeDuplicatePath      = "duplicate_path"
	CodePathConflict       = "path_conflict"
	CodeInvalidMode        = "invalid_mode"
	CodeFileTooLarge       = "file_too_large"
	CodeSkillTooLarge      = "skill_too_large"
	CodeTooManyFiles       = "too_many_files"
	CodeMissingSkillMD     = "missing_skill_md"
	CodeInvalidArchive     = "invalid_archive"
	CodeInvalidTree        = "invalid_tree"
	CodeInvalidHash        = "invalid_hash"
	CodeInvalidFrontmatter = "invalid_frontmatter"
)

// Limits for one skill tree. They keep a skill small enough to store in Postgres and to sync quickly
// (ADR-004).
const (
	// MaxFileSize is the largest a single file in a skill may be (5 MiB).
	MaxFileSize = 5 * 1024 * 1024
	// MaxSkillSize is the largest a whole skill's files may be together (50 MiB).
	MaxSkillSize = 50 * 1024 * 1024
	// MaxFiles is the most files a skill may contain.
	MaxFiles = 1000
)

// File modes a skill tree may use.
const (
	ModeRegular    = "0644"
	ModeExecutable = "0755"
)

func invalid(code, field, msg string) error {
	return &apperr.Error{Kind: apperr.KindInvalid, Code: code, Field: field, Message: msg}
}

// File is one file of a skill before it is stored.
type File struct {
	// Path is a relative slash-separated path, e.g. "SKILL.md" or "scripts/run.sh".
	Path string
	// Data is the file's bytes.
	Data []byte
	// Mode is ModeRegular or ModeExecutable. Empty means ModeRegular.
	Mode string
}

// Entry is one file in a stored tree. Blob is the file's SHA-256 as lowercase hex.
type Entry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Blob string `json:"blob"`
}

// Tree is a skill's file list, sorted by Path. Its canonical JSON form is what gets stored as a blob, and the
// tree's hash is the SHA-256 of that JSON.
type Tree []Entry

// BuildTree validates files and returns the tree describing them. It enforces the safety rules (relative,
// clean UTF-8 paths without control characters; no backslashes; no duplicates, including paths that differ only
// in case or Unicode normalization; no file that is also a directory), the limits (5 MiB per file, 50 MiB per
// skill, 1000 files) and that SKILL.md is present at the root.
func BuildTree(files []File) (Tree, error) {
	if len(files) == 0 {
		return nil, invalid(CodeMissingSkillMD, "files", "a skill must contain SKILL.md at its root")
	}
	if len(files) > MaxFiles {
		return nil, invalid(CodeTooManyFiles, "files", fmt.Sprintf("a skill may contain at most %d files, not %d", MaxFiles, len(files)))
	}
	seen := make(map[string]struct{}, len(files))
	folded := make(map[string]string, len(files))
	entries := make(Tree, 0, len(files))
	var total int64
	hasSkillMD := false
	for _, f := range files {
		path, err := NormalizePath(f.Path)
		if err != nil {
			return nil, err
		}
		mode, err := normalizeMode(f.Mode)
		if err != nil {
			return nil, err
		}
		if len(f.Data) > MaxFileSize {
			return nil, invalid(CodeFileTooLarge, "files",
				fmt.Sprintf("%s is %d bytes; a file in a skill may be at most %d bytes (5 MB)", path, len(f.Data), MaxFileSize))
		}
		total += int64(len(f.Data))
		if total > MaxSkillSize {
			return nil, invalid(CodeSkillTooLarge, "files",
				fmt.Sprintf("the skill is larger than %d bytes (50 MB)", MaxSkillSize))
		}
		if _, dup := seen[path]; dup {
			return nil, invalid(CodeDuplicatePath, "files", fmt.Sprintf("duplicate path %q", path))
		}
		key := foldedPathKey(path)
		if prev, dup := folded[key]; dup {
			return nil, invalid(CodeDuplicatePath, "files",
				fmt.Sprintf("paths %q and %q differ only in case or Unicode normalization; macOS would write them to the same file", prev, path))
		}
		seen[path] = struct{}{}
		folded[key] = path
		if path == "SKILL.md" {
			hasSkillMD = true
		}
		entries = append(entries, Entry{Path: path, Mode: mode, Blob: HashBytes(f.Data).String()})
	}
	if !hasSkillMD {
		return nil, invalid(CodeMissingSkillMD, "files", "a skill must contain SKILL.md at its root")
	}
	if err := checkPathConflicts(folded); err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, nil
}

// foldedPathKey is the key two paths would share on a case-insensitive, normalization-insensitive filesystem
// such as macOS's default APFS.
// It is Unicode case folding (golang.org/x/text/cases, full folding) of the NFC form. A Caser keeps state, so
// each call makes its own.
func foldedPathKey(path string) string {
	return cases.Fold().String(norm.NFC.String(path))
}

// checkPathConflicts rejects a tree where a file is also a directory (e.g. "a" and "a/b"), including when the
// two only collide after case folding or Unicode normalization (e.g. "Docs" and "docs/a.md"). The map is keyed
// by folded paths and maps each to its raw path.
func checkPathConflicts(paths map[string]string) error {
	for folded := range paths {
		for i := 0; i < len(folded); i++ {
			if folded[i] != '/' {
				continue
			}
			if dir, conflict := paths[folded[:i]]; conflict {
				return invalid(CodePathConflict, "files",
					fmt.Sprintf("path %q is a file and also a directory of another path", dir))
			}
		}
	}
	return nil
}

// NormalizePath checks that p is a safe relative path and returns its canonical form without a leading "./".
// Absolute paths, "..", empty names, backslashes, empty segments, invalid UTF-8, format characters (Unicode
// category Cf, e.g. bidi controls and zero-width characters), control characters (including
// NUL) are rejected.
func NormalizePath(p string) (string, error) {
	if p == "" {
		return "", invalid(CodeUnsafePath, "path", "a path may not be empty")
	}
	if !utf8.ValidString(p) {
		return "", invalid(CodeUnsafePath, "path", fmt.Sprintf("path %q is not valid UTF-8", p))
	}
	if strings.ContainsRune(p, '\\') {
		return "", invalid(CodeUnsafePath, "path", fmt.Sprintf("path %q contains a backslash", p))
	}
	if strings.ContainsRune(p, 0) {
		return "", invalid(CodeUnsafePath, "path", "a path may not contain a NUL byte")
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return "", invalid(CodeUnsafePath, "path", fmt.Sprintf("path %q contains a control character", p))
		}
		// Format characters (Cf) are invisible: bidi overrides like U+202E can make "evil\u202Egpj.sh" look
		// like "evilhs.jpg", and zero-width characters make two different paths look the same.
		if unicode.Is(unicode.Cf, r) {
			return "", invalid(CodeUnsafePath, "path", fmt.Sprintf("path %q contains an invisible format character", p))
		}
	}
	for strings.HasPrefix(p, "./") {
		p = strings.TrimPrefix(p, "./")
	}
	if p == "" || p == "." {
		return "", invalid(CodeUnsafePath, "path", "a path may not be empty or \".\"")
	}
	if strings.HasPrefix(p, "/") {
		return "", invalid(CodeUnsafePath, "path", fmt.Sprintf("path %q is absolute", p))
	}
	if strings.HasSuffix(p, "/") {
		return "", invalid(CodeUnsafePath, "path", fmt.Sprintf("path %q names a directory, not a file", p))
	}
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "":
			return "", invalid(CodeUnsafePath, "path", fmt.Sprintf("path %q has an empty segment", p))
		case ".", "..":
			return "", invalid(CodeUnsafePath, "path", fmt.Sprintf("path %q has a %q segment", p, seg))
		}
	}
	return p, nil
}

func normalizeMode(mode string) (string, error) {
	switch mode {
	case "", ModeRegular:
		return ModeRegular, nil
	case ModeExecutable:
		return ModeExecutable, nil
	default:
		return "", invalid(CodeInvalidMode, "mode", fmt.Sprintf("mode %q is not allowed; use %q or %q", mode, ModeRegular, ModeExecutable))
	}
}

// CanonicalJSON returns the tree's canonical JSON: a JSON array of objects with keys in the order path, mode,
// blob; sorted by raw path bytes (Go string comparison); with no whitespace; using Go encoding/json string
// escaping with HTML escaping disabled (so <, >, & are literal, while U+2028 and U+2029 are escaped as
// \u2028 and \u2029; invalid UTF-8 cannot occur because paths are validated). It validates the entries first.
func (t Tree) CanonicalJSON() ([]byte, error) {
	sorted, err := t.validated()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(sorted); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Hash returns the SHA-256 of the tree's canonical JSON.
func (t Tree) Hash() (Hash, error) {
	b, err := t.CanonicalJSON()
	if err != nil {
		return Hash{}, err
	}
	return HashBytes(b), nil
}

// validated returns a sorted copy of t after checking every entry (safe unique paths, allowed modes, hex
// blob hashes, SKILL.md present, limits on count).
func (t Tree) validated() (Tree, error) {
	if len(t) == 0 {
		return nil, invalid(CodeMissingSkillMD, "tree", "a tree must contain SKILL.md at its root")
	}
	if len(t) > MaxFiles {
		return nil, invalid(CodeTooManyFiles, "tree", fmt.Sprintf("a skill may contain at most %d files, not %d", MaxFiles, len(t)))
	}
	out := make(Tree, 0, len(t))
	seen := make(map[string]struct{}, len(t))
	folded := make(map[string]string, len(t))
	for _, e := range t {
		path, err := NormalizePath(e.Path)
		if err != nil || path != e.Path {
			return nil, invalid(CodeInvalidTree, "tree", fmt.Sprintf("tree path %q is not a clean relative path", e.Path))
		}
		if e.Mode != ModeRegular && e.Mode != ModeExecutable {
			return nil, invalid(CodeInvalidTree, "tree", fmt.Sprintf("tree path %q has invalid mode %q", e.Path, e.Mode))
		}
		if _, err := ParseHash(e.Blob); err != nil || strings.ToLower(e.Blob) != e.Blob {
			return nil, invalid(CodeInvalidTree, "tree", fmt.Sprintf("tree path %q has an invalid blob hash", e.Path))
		}
		if _, dup := seen[path]; dup {
			return nil, invalid(CodeInvalidTree, "tree", fmt.Sprintf("duplicate path %q", path))
		}
		key := foldedPathKey(path)
		if prev, dup := folded[key]; dup {
			return nil, invalid(CodeDuplicatePath, "tree",
				fmt.Sprintf("paths %q and %q differ only in case or Unicode normalization; macOS would write them to the same file", prev, path))
		}
		seen[path] = struct{}{}
		folded[key] = path
		out = append(out, e)
	}
	if _, ok := seen["SKILL.md"]; !ok {
		return nil, invalid(CodeMissingSkillMD, "tree", "a tree must contain SKILL.md at its root")
	}
	if err := checkPathConflicts(folded); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// ParseTree parses canonical tree JSON (a stored tree blob). It requires the bytes to be exactly canonical:
// sorted by path, lowercase hex hashes, allowed modes and a SKILL.md at the root.
func ParseTree(data []byte) (Tree, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var tree Tree
	if err := dec.Decode(&tree); err != nil {
		return nil, invalid(CodeInvalidTree, "tree", "tree is not valid JSON: "+err.Error())
	}
	if dec.More() {
		return nil, invalid(CodeInvalidTree, "tree", "tree has trailing data")
	}
	canonical, err := tree.CanonicalJSON()
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(canonical, data) {
		return nil, invalid(CodeInvalidTree, "tree", "tree JSON is not canonical")
	}
	return tree, nil
}

// BlobHashes returns the distinct file blob hashes a tree refers to, in path order.
func (t Tree) BlobHashes() ([]Hash, error) {
	sorted, err := t.validated()
	if err != nil {
		return nil, err
	}
	seen := make(map[Hash]struct{}, len(sorted))
	hashes := make([]Hash, 0, len(sorted))
	for _, e := range sorted {
		h, err := ParseHash(e.Blob)
		if err != nil {
			return nil, err
		}
		if _, ok := seen[h]; ok {
			continue
		}
		seen[h] = struct{}{}
		hashes = append(hashes, h)
	}
	return hashes, nil
}

// Entries returns a copy of the tree sorted by path.
func (t Tree) Entries() Tree {
	out := slices.Clone(t)
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// Files returns the tree's files with their bytes read through read, in path order.
func (t Tree) Files(read func(Hash) ([]byte, error)) ([]File, error) {
	sorted, err := t.validated()
	if err != nil {
		return nil, err
	}
	files := make([]File, 0, len(sorted))
	for _, e := range sorted {
		h, err := ParseHash(e.Blob)
		if err != nil {
			return nil, err
		}
		data, err := read(h)
		if err != nil {
			return nil, fmt.Errorf("read blob %s for %s: %w", e.Blob, e.Path, err)
		}
		files = append(files, File{Path: e.Path, Data: data, Mode: e.Mode})
	}
	return files, nil
}
