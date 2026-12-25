package content_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/content"
)

func TestHash(t *testing.T) {
	// SHA-256 of "hello".
	const want = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if got := content.HashBytes([]byte("hello")).String(); got != want {
		t.Errorf("HashBytes(hello) = %s, want %s", got, want)
	}
	h, err := content.ParseHash(strings.ToUpper(want))
	if err != nil || h.String() != want {
		t.Errorf("ParseHash uppercase = %v, %v", h, err)
	}
	if h.Prefixed() != "sha256:"+want {
		t.Errorf("Prefixed = %s", h.Prefixed())
	}
	back, err := content.ParsePrefixed("sha256:" + want)
	if err != nil || back != h {
		t.Errorf("ParsePrefixed = %v, %v", back, err)
	}
	for _, bad := range []string{"", "abc", strings.Repeat("g", 64), want + "00"} {
		if _, err := content.ParseHash(bad); !apperr.IsKind(err, apperr.KindInvalid) {
			t.Errorf("ParseHash(%q) err = %v, want invalid", bad, err)
		}
	}
	if _, err := content.ParsePrefixed(want); err == nil {
		t.Error("ParsePrefixed without prefix should fail")
	}
}

func TestNormalizePath(t *testing.T) {
	valid := map[string]string{
		"SKILL.md":          "SKILL.md",
		"./SKILL.md":        "SKILL.md",
		"./a/./b/../":       "", // trailing slash is invalid; listed below
		"scripts/run.sh":    "scripts/run.sh",
		"references/a b.md": "references/a b.md",
	}
	for in, want := range valid {
		got, err := content.NormalizePath(in)
		if want == "" {
			if err == nil {
				t.Errorf("NormalizePath(%q) = %q, want an error", in, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("NormalizePath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	invalid := []string{
		"", "/etc/passwd", "../secret", "a/../b", "a//b", "a\\b", "a/", ".", "./", "a/./b", "SKILL.md\x00",
	}
	for _, in := range invalid {
		_, err := content.NormalizePath(in)
		if err == nil {
			t.Errorf("NormalizePath(%q) succeeded, want error", in)
			continue
		}
		if !apperr.IsKind(err, apperr.KindInvalid) {
			t.Errorf("NormalizePath(%q) = %v, want invalid", in, err)
		}
	}
}

func TestNormalizePathRejectsInvalidUTF8AndControls(t *testing.T) {
	for _, in := range []string{
		"bad\xff.md",
		"a\x01b.md",
		"a\tb.md",
		"a\nb.md",
		"a\x7fb.md",
		"SKILL.md\x00",
		"C1\u0085.md",
	} {
		_, err := content.NormalizePath(in)
		e, ok := apperr.As(err)
		if !ok || e.Code != content.CodeUnsafePath {
			t.Errorf("NormalizePath(%q) err = %v, want %s", in, err, content.CodeUnsafePath)
		}
	}
}

func TestNormalizePathRejectsFormatCharacters(t *testing.T) {
	for _, in := range []string{
		"evil\u202Egpj.sh", // right-to-left override
		"a\u200Bb.md",      // zero-width space
		"a\u200Db.md",      // zero-width joiner
		"\uFEFFSKILL.md",   // byte order mark
		"a\u2066b.md",      // left-to-right isolate
		"a\u00ADb.md",      // soft hyphen
	} {
		_, err := content.NormalizePath(in)
		e, ok := apperr.As(err)
		if !ok || e.Code != content.CodeUnsafePath {
			t.Errorf("NormalizePath(%q) err = %v, want %s", in, err, content.CodeUnsafePath)
		}
	}
	// Ordinary non-ASCII names are fine.
	for _, in := range []string{"café.md", "日本語/説明.md", "émoji-🙂.md"} {
		if _, err := content.NormalizePath(in); err != nil {
			t.Errorf("NormalizePath(%q) = %v", in, err)
		}
	}
}

// Full case folding catches collisions that lowercasing misses.
func TestBuildTreeFoldsCase(t *testing.T) {
	skillMD := content.File{Path: "SKILL.md", Data: []byte("# skill\n")}
	for _, pair := range [][2]string{
		{"straße.md", "STRASSE.md"}, // ß folds to ss
		{"σ.md", "ς.md"},            // final sigma folds to sigma
		{"ǅ.md", "ǆ.md"},            // titlecase digraph
	} {
		_, err := content.BuildTree([]content.File{skillMD, {Path: pair[0], Data: []byte("a")}, {Path: pair[1], Data: []byte("b")}})
		e, ok := apperr.As(err)
		if !ok || e.Code != content.CodeDuplicatePath {
			t.Errorf("BuildTree(%q, %q) err = %v, want %s", pair[0], pair[1], err, content.CodeDuplicatePath)
		}
		tree := content.Tree{
			{Path: "SKILL.md", Mode: content.ModeRegular, Blob: strings.Repeat("a", 64)},
			{Path: pair[0], Mode: content.ModeRegular, Blob: strings.Repeat("b", 64)},
			{Path: pair[1], Mode: content.ModeRegular, Blob: strings.Repeat("c", 64)},
		}
		if _, err := tree.CanonicalJSON(); !apperr.IsCode(err, content.CodeDuplicatePath) {
			t.Errorf("tree with %q and %q: err = %v, want %s", pair[0], pair[1], err, content.CodeDuplicatePath)
		}
	}
}

func TestBuildTreeRejectsFoldedCollisions(t *testing.T) {
	skillMD := content.File{Path: "SKILL.md", Data: []byte("# skill\n")}
	tests := []struct {
		name  string
		files []content.File
		code  string
		want  string
	}{
		{
			name:  "case-only collision",
			files: []content.File{skillMD, {Path: "skill.md", Data: []byte("x")}},
			code:  content.CodeDuplicatePath,
			want:  "case",
		},
		{
			name:  "NFC and NFD collision",
			files: []content.File{skillMD, {Path: "caf\u00e9.md", Data: []byte("x")}, {Path: "cafe\u0301.md", Data: []byte("y")}},
			code:  content.CodeDuplicatePath,
			want:  "Unicode normalization",
		},
		{
			name:  "folded file and directory conflict",
			files: []content.File{skillMD, {Path: "Docs", Data: []byte("x")}, {Path: "docs/a.md", Data: []byte("y")}},
			code:  content.CodePathConflict,
			want:  "directory",
		},
		{
			name:  "invalid UTF-8 path",
			files: []content.File{skillMD, {Path: "bad\xff.md", Data: []byte("x")}},
			code:  content.CodeUnsafePath,
			want:  "UTF-8",
		},
		{
			name:  "control character path",
			files: []content.File{skillMD, {Path: "a\x01b.md", Data: []byte("x")}},
			code:  content.CodeUnsafePath,
			want:  "control",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := content.BuildTree(tt.files)
			if err == nil {
				t.Fatal("BuildTree succeeded, want error")
			}
			e, ok := apperr.As(err)
			if !ok || e.Code != tt.code {
				t.Fatalf("err = %v, want code %s", err, tt.code)
			}
			if !strings.Contains(e.Message, tt.want) {
				t.Errorf("message %q doesn't mention %q", e.Message, tt.want)
			}
		})
	}
}

func TestTreeValidatedRejectsFoldedCollisionsAndBadPaths(t *testing.T) {
	blob := content.HashBytes([]byte("x")).String()
	tree := content.Tree{
		{Path: "SKILL.md", Mode: content.ModeRegular, Blob: blob},
		{Path: "skill.md", Mode: content.ModeRegular, Blob: blob},
	}
	_, err := tree.CanonicalJSON()
	if e, ok := apperr.As(err); !ok || e.Code != content.CodeDuplicatePath {
		t.Errorf("CanonicalJSON err = %v, want %s", err, content.CodeDuplicatePath)
	}
	bad := content.Tree{
		{Path: "SKILL.md", Mode: content.ModeRegular, Blob: blob},
		{Path: "bad\xff.md", Mode: content.ModeRegular, Blob: blob},
	}
	_, err = bad.CanonicalJSON()
	if e, ok := apperr.As(err); !ok || e.Code != content.CodeInvalidTree {
		t.Errorf("CanonicalJSON err = %v, want %s", err, content.CodeInvalidTree)
	}
}

func TestBuildTreeIsSortedAndCanonical(t *testing.T) {
	files := []content.File{
		{Path: "scripts/run.sh", Data: []byte("#!/bin/sh\necho hi\n"), Mode: content.ModeExecutable},
		{Path: "SKILL.md", Data: []byte("---\nname: demo\ndescription: A demo\n---\n# Demo\n")},
		{Path: "references/a.md", Data: []byte("ref")},
	}
	tree, err := content.BuildTree(files)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree) != 3 || tree[0].Path != "SKILL.md" || tree[1].Path != "references/a.md" || tree[2].Path != "scripts/run.sh" {
		t.Fatalf("tree order = %+v", tree)
	}
	if tree[0].Mode != "0644" || tree[2].Mode != "0755" {
		t.Errorf("modes = %s, %s", tree[0].Mode, tree[2].Mode)
	}
	if tree[1].Blob != content.HashBytes([]byte("ref")).String() {
		t.Errorf("blob = %s", tree[1].Blob)
	}
	canonical, err := tree.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	// Exact canonical JSON: array of objects, fields path, mode, blob, sorted.
	want := `[{"path":"SKILL.md","mode":"0644","blob":"` + tree[0].Blob + `"},` +
		`{"path":"references/a.md","mode":"0644","blob":"` + tree[1].Blob + `"},` +
		`{"path":"scripts/run.sh","mode":"0755","blob":"` + tree[2].Blob + `"}]`
	if string(canonical) != want {
		t.Errorf("canonical JSON\n got: %s\nwant: %s", canonical, want)
	}
	hash, err := tree.Hash()
	if err != nil || hash != content.HashBytes(canonical) {
		t.Errorf("Hash = %s, %v; want hash of canonical JSON", hash, err)
	}
	// Build order of input must not change the tree or its hash.
	reversed := []content.File{files[2], files[1], files[0]}
	tree2, err := content.BuildTree(reversed)
	if err != nil {
		t.Fatal(err)
	}
	if hash2, _ := tree2.Hash(); hash2 != hash {
		t.Errorf("hash depends on input order: %s vs %s", hash2, hash)
	}
	// Round trip through ParseTree.
	parsed, err := content.ParseTree(canonical)
	if err != nil {
		t.Fatalf("ParseTree: %v", err)
	}
	if h, _ := parsed.Hash(); h != hash {
		t.Errorf("parsed hash = %s, want %s", h, hash)
	}
	// Hash changes when content or mode changes.
	changed, _ := content.BuildTree([]content.File{
		{Path: "scripts/run.sh", Data: []byte("#!/bin/sh\necho hi\n")},
		files[1],
		files[2],
	})
	if h, _ := changed.Hash(); h == hash {
		t.Error("hash didn't change when a file mode changed")
	}
}

func TestParseTreeRejectsNonCanonical(t *testing.T) {
	files := []content.File{{Path: "SKILL.md", Data: []byte("x")}, {Path: "b.md", Data: []byte("y")}}
	tree, err := content.BuildTree(files)
	if err != nil {
		t.Fatal(err)
	}
	canonical, _ := tree.CanonicalJSON()
	tests := map[string][]byte{
		"not JSON":       []byte("nope"),
		"not an array":   []byte(`{"path":"SKILL.md"}`),
		"unsorted":       []byte(`[{"path":"b.md","mode":"0644","blob":"` + tree[1].Blob + `"},{"path":"SKILL.md","mode":"0644","blob":"` + tree[0].Blob + `"}]`),
		"pretty printed": bytes.ReplaceAll(canonical, []byte("{"), []byte("{ ")),
		"unknown field":  []byte(`[{"path":"SKILL.md","mode":"0644","blob":"` + tree[0].Blob + `","x":1}]`),
		"missing SKILL":  []byte(`[{"path":"b.md","mode":"0644","blob":"` + tree[1].Blob + `"}]`),
		"uppercase hash": bytes.Replace(canonical, []byte(tree[0].Blob), []byte(strings.ToUpper(tree[0].Blob)), 1),
		"bad mode":       bytes.Replace(canonical, []byte("0644"), []byte("0777"), 1),
		"trailing data":  append(bytes.Clone(canonical), []byte("[]")...),
		"unsafe path":    bytes.Replace(canonical, []byte("b.md"), []byte("../b.md"), 1),
	}
	for name, data := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := content.ParseTree(data); err == nil {
				t.Error("ParseTree accepted invalid input")
			}
		})
	}
}

func TestBuildTreeEnforcesLimitsAndSafety(t *testing.T) {
	skillMD := content.File{Path: "SKILL.md", Data: []byte("# skill\n")}
	tests := []struct {
		name  string
		files []content.File
		code  string
		want  string
	}{
		{
			name:  "no files",
			files: nil,
			code:  content.CodeMissingSkillMD,
			want:  "SKILL.md",
		},
		{
			name:  "SKILL.md not at root",
			files: []content.File{{Path: "nested/SKILL.md", Data: []byte("x")}},
			code:  content.CodeMissingSkillMD,
			want:  "SKILL.md",
		},
		{
			name:  "duplicate path",
			files: []content.File{skillMD, {Path: "./SKILL.md", Data: []byte("y")}},
			code:  content.CodeDuplicatePath,
			want:  "duplicate path",
		},
		{
			name:  "file and directory with same name",
			files: []content.File{skillMD, {Path: "a", Data: []byte("x")}, {Path: "a/b.md", Data: []byte("y")}},
			code:  content.CodePathConflict,
			want:  "directory",
		},
		{
			name:  "unsafe path",
			files: []content.File{skillMD, {Path: "../escape", Data: []byte("x")}},
			code:  content.CodeUnsafePath,
			want:  "..",
		},
		{
			name:  "absolute path",
			files: []content.File{skillMD, {Path: "/etc/passwd", Data: []byte("x")}},
			code:  content.CodeUnsafePath,
			want:  "absolute",
		},
		{
			name:  "backslash",
			files: []content.File{skillMD, {Path: "a\\b", Data: []byte("x")}},
			code:  content.CodeUnsafePath,
			want:  "backslash",
		},
		{
			name:  "invalid mode",
			files: []content.File{skillMD, {Path: "run.sh", Data: []byte("x"), Mode: "0777"}},
			code:  content.CodeInvalidMode,
			want:  "mode",
		},
		{
			name:  "file too large",
			files: []content.File{skillMD, {Path: "big.bin", Data: make([]byte, content.MaxFileSize+1)}},
			code:  content.CodeFileTooLarge,
			want:  "5 MB",
		},
		{
			name:  "too many files",
			files: manyFiles(content.MaxFiles + 1),
			code:  content.CodeTooManyFiles,
			want:  "1000 files",
		},
		{
			name:  "skill too large",
			files: bigSkill(content.MaxSkillSize),
			code:  content.CodeSkillTooLarge,
			want:  "50 MB",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := content.BuildTree(tt.files)
			if err == nil {
				t.Fatal("BuildTree succeeded, want error")
			}
			e, ok := apperr.As(err)
			if !ok || e.Kind != apperr.KindInvalid || e.Code != tt.code {
				t.Errorf("err = %v, want invalid code %s", err, tt.code)
			}
			if !strings.Contains(e.Message, tt.want) {
				t.Errorf("message %q doesn't mention %q", e.Message, tt.want)
			}
		})
	}
	// Exactly 1000 files and exactly 5 MB is fine.
	fine := manyFiles(content.MaxFiles)
	if _, err := content.BuildTree(fine); err != nil {
		t.Errorf("%d files rejected: %v", content.MaxFiles, err)
	}
	exact := []content.File{skillMD, {Path: "big.bin", Data: make([]byte, content.MaxFileSize)}}
	if _, err := content.BuildTree(exact); err != nil {
		t.Errorf("file of exactly 5 MB rejected: %v", err)
	}
}

func manyFiles(n int) []content.File {
	files := make([]content.File, 0, n)
	files = append(files, content.File{Path: "SKILL.md", Data: []byte("# skill\n")})
	for i := len(files); i < n; i++ {
		files = append(files, content.File{Path: "references/" + strings.Repeat("a", 1) + "/" + itoa(i) + ".md", Data: []byte("x")})
	}
	return files
}

func itoa(n int) string {
	// Small local helper; strconv is not worth another import for tests.
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func bigSkill(limit int) []content.File {
	files := []content.File{{Path: "SKILL.md", Data: []byte("# skill\n")}}
	chunk := make([]byte, content.MaxFileSize)
	for i := 0; len(files)*content.MaxFileSize <= limit; i++ {
		files = append(files, content.File{Path: "part-" + itoa(i) + ".bin", Data: chunk})
	}
	return files
}

func TestFilesReadsBlobsInOrder(t *testing.T) {
	files := []content.File{
		{Path: "SKILL.md", Data: []byte("md")},
		{Path: "run.sh", Data: []byte("run"), Mode: content.ModeExecutable},
	}
	tree, err := content.BuildTree(files)
	if err != nil {
		t.Fatal(err)
	}
	blobs := map[content.Hash][]byte{}
	for _, f := range files {
		blobs[content.HashBytes(f.Data)] = f.Data
	}
	got, err := tree.Files(func(h content.Hash) ([]byte, error) { return blobs[h], nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Path != "SKILL.md" || got[1].Path != "run.sh" || got[1].Mode != "0755" || string(got[1].Data) != "run" {
		t.Errorf("Files = %+v", got)
	}
	hashes, err := tree.BlobHashes()
	if err != nil || len(hashes) != 2 {
		t.Errorf("BlobHashes = %v, %v", hashes, err)
	}
}

// tarEntry describes one tar header for building test archives.
type tarEntry struct {
	name       string
	typeflag   byte
	mode       int64
	linkname   string
	data       []byte
	format     tar.Format
	paxRecords map[string]string
}

func makeTarGz(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{
			Name:       e.name,
			Typeflag:   tf,
			Mode:       mode,
			Size:       int64(len(e.data)),
			Linkname:   e.linkname,
			Format:     e.format,
			PAXRecords: e.paxRecords,
		}
		if tf == tar.TypeDir || tf == tar.TypeSymlink || tf == tar.TypeLink || tf == tar.TypeChar || tf == tar.TypeBlock || tf == tar.TypeFifo || tf == tar.TypeXGlobalHeader || tf == tar.TypeXHeader {
			hdr.Size = 0
		}
		if tf == tar.TypeXGlobalHeader || tf == tar.TypeXHeader {
			// tar.Writer allows only Name and PAXRecords on a PAX header.
			hdr.Mode = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if len(e.data) > 0 {
			if _, err := tw.Write(e.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestImportAndExportTarGz(t *testing.T) {
	md := []byte("---\nname: demo\ndescription: Demo skill\n---\n# Demo\n")
	archive := makeTarGz(t,
		tarEntry{name: "./", typeflag: tar.TypeDir, mode: 0o755},
		tarEntry{name: "./SKILL.md", data: md},
		tarEntry{name: "./scripts/", typeflag: tar.TypeDir, mode: 0o755},
		tarEntry{name: "./scripts/run.sh", mode: 0o755, data: []byte("#!/bin/sh\n")},
	)
	files, err := content.ImportTarGz(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	tree, err := content.BuildTree(files)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree) != 2 || tree[0].Path != "SKILL.md" || tree[1].Path != "scripts/run.sh" || tree[1].Mode != "0755" {
		t.Fatalf("tree = %+v", tree)
	}

	blobs := map[content.Hash][]byte{}
	for _, f := range files {
		blobs[content.HashBytes(f.Data)] = f.Data
	}
	var out1, out2 bytes.Buffer
	if err := content.ExportTarGz(&out1, tree, func(h content.Hash) ([]byte, error) { return blobs[h], nil }); err != nil {
		t.Fatal(err)
	}
	if err := content.ExportTarGz(&out2, tree, func(h content.Hash) ([]byte, error) { return blobs[h], nil }); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out1.Bytes(), out2.Bytes()) {
		t.Error("export is not deterministic")
	}
	// Export -> import -> build gives the same tree.
	back, err := content.ImportTarGz(&out1)
	if err != nil {
		t.Fatal(err)
	}
	tree2, err := content.BuildTree(back)
	if err != nil {
		t.Fatal(err)
	}
	h1, _ := tree.Hash()
	h2, _ := tree2.Hash()
	if h1 != h2 {
		t.Errorf("round trip tree hash %s != %s", h2, h1)
	}
}

func TestImportTarGzSafety(t *testing.T) {
	tests := []struct {
		name    string
		entries []tarEntry
		code    string
	}{
		{
			name:    "symlink",
			entries: []tarEntry{{name: "SKILL.md", data: []byte("x")}, {name: "link", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"}},
			code:    content.CodeUnsafePath,
		},
		{
			name:    "hard link",
			entries: []tarEntry{{name: "SKILL.md", data: []byte("x")}, {name: "link", typeflag: tar.TypeLink, linkname: "SKILL.md"}},
			code:    content.CodeUnsafePath,
		},
		{
			name:    "character device",
			entries: []tarEntry{{name: "SKILL.md", data: []byte("x")}, {name: "dev", typeflag: tar.TypeChar}},
			code:    content.CodeUnsafePath,
		},
		{
			name:    "fifo",
			entries: []tarEntry{{name: "SKILL.md", data: []byte("x")}, {name: "pipe", typeflag: tar.TypeFifo}},
			code:    content.CodeUnsafePath,
		},
		{
			name:    "absolute path",
			entries: []tarEntry{{name: "/SKILL.md", data: []byte("x")}},
			code:    content.CodeUnsafePath,
		},
		{
			name:    "dotdot path",
			entries: []tarEntry{{name: "../SKILL.md", data: []byte("x")}},
			code:    content.CodeUnsafePath,
		},
		{
			name:    "backslash path",
			entries: []tarEntry{{name: "a\\b/SKILL.md", data: []byte("x")}},
			code:    content.CodeUnsafePath,
		},
		{
			name:    "duplicate after cleaning",
			entries: []tarEntry{{name: "SKILL.md", data: []byte("x")}, {name: "./SKILL.md", data: []byte("y")}},
			code:    content.CodeDuplicatePath,
		},
		{
			name:    "missing SKILL.md",
			entries: []tarEntry{{name: "README.md", data: []byte("x")}},
			code:    content.CodeMissingSkillMD,
		},
		{
			name:    "file too large",
			entries: []tarEntry{{name: "SKILL.md", data: []byte("x")}, {name: "big.bin", data: make([]byte, content.MaxFileSize+1)}},
			code:    content.CodeFileTooLarge,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files, err := content.ImportTarGz(bytes.NewReader(makeTarGz(t, tt.entries...)))
			if err == nil {
				_, err = content.BuildTree(files)
			}
			if err == nil {
				t.Fatal("archive accepted, want error")
			}
			e, ok := apperr.As(err)
			if !ok || e.Code != tt.code {
				t.Errorf("err = %v, want code %s", err, tt.code)
			}
		})
	}
	// Not a gzip archive.
	if _, err := content.ImportTarGz(strings.NewReader("not gzip")); !apperr.IsKind(err, apperr.KindInvalid) {
		t.Errorf("non-gzip err = %v", err)
	}
}

func TestImportTarGzHardening(t *testing.T) {
	md := []byte("---\nname: demo\ndescription: Demo\n---\n")
	t.Run("case-only collision", func(t *testing.T) {
		archive := makeTarGz(t,
			tarEntry{name: "SKILL.md", data: md},
			tarEntry{name: "skill.md", data: []byte("other")},
		)
		files, err := content.ImportTarGz(bytes.NewReader(archive))
		if err == nil {
			_, err = content.BuildTree(files)
		}
		if e, ok := apperr.As(err); !ok || e.Code != content.CodeDuplicatePath {
			t.Errorf("err = %v, want %s", err, content.CodeDuplicatePath)
		}
	})
	t.Run("invalid UTF-8 name", func(t *testing.T) {
		archive := makeTarGz(t,
			tarEntry{name: "SKILL.md", data: md},
			tarEntry{name: "bad\xff.md", format: tar.FormatGNU, data: []byte("x")},
		)
		files, err := content.ImportTarGz(bytes.NewReader(archive))
		if err == nil {
			_, err = content.BuildTree(files)
		}
		if e, ok := apperr.As(err); !ok || e.Code != content.CodeUnsafePath {
			t.Errorf("err = %v, want %s", err, content.CodeUnsafePath)
		}
	})
	t.Run("many directory entries", func(t *testing.T) {
		entries := make([]tarEntry, 0, 2*content.MaxFiles+2)
		for i := 0; i <= 2*content.MaxFiles; i++ {
			entries = append(entries, tarEntry{name: "d" + itoa(i) + "/", typeflag: tar.TypeDir})
		}
		entries = append(entries, tarEntry{name: "SKILL.md", data: md})
		_, err := content.ImportTarGz(bytes.NewReader(makeTarGz(t, entries...)))
		if e, ok := apperr.As(err); !ok || e.Code != content.CodeTooManyFiles {
			t.Errorf("err = %v, want %s", err, content.CodeTooManyFiles)
		}
	})
	t.Run("decompressed size limit", func(t *testing.T) {
		limit := content.MaxSkillSize + 2*content.MaxFiles*4096
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		// PAX global headers are skipped, but their records still go through the decompression limiter.
		const chunk = 1024 * 1024
		record := strings.Repeat("a", chunk-1024)
		for range limit/chunk + 3 {
			hdr := &tar.Header{
				Name:       "pax_global_header",
				Typeflag:   tar.TypeXGlobalHeader,
				PAXRecords: map[string]string{"comment": record},
				Format:     tar.FormatPAX,
			}
			if err := tw.WriteHeader(hdr); err != nil {
				t.Fatal(err)
			}
		}
		skill := &tar.Header{Name: "SKILL.md", Mode: 0o644, Size: int64(len(md)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(skill); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(md); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		_, err := content.ImportTarGz(bytes.NewReader(buf.Bytes()))
		if e, ok := apperr.As(err); !ok || e.Code != content.CodeSkillTooLarge {
			t.Errorf("err = %v, want %s", err, content.CodeSkillTooLarge)
		}
	})
	t.Run("git archive style", func(t *testing.T) {
		archive := makeTarGz(t,
			tarEntry{
				name:       "pax_global_header",
				typeflag:   tar.TypeXGlobalHeader,
				format:     tar.FormatPAX,
				paxRecords: map[string]string{"comment": strings.Repeat("a", 40)},
			},
			tarEntry{name: "SKILL.md", data: md},
			tarEntry{name: "scripts/run.sh", mode: 0o755, data: []byte("#!/bin/sh\n")},
		)
		files, err := content.ImportTarGz(bytes.NewReader(archive))
		if err != nil {
			t.Fatal(err)
		}
		tree, err := content.BuildTree(files)
		if err != nil {
			t.Fatal(err)
		}
		if len(tree) != 2 || tree[0].Path != "SKILL.md" || tree[1].Path != "scripts/run.sh" || tree[1].Mode != content.ModeExecutable {
			t.Fatalf("tree = %+v", tree)
		}
	})
}

func TestFrontmatterRejectsUnrepresentableValues(t *testing.T) {
	tests := map[string]string{
		"NUL byte":                 "---\nname: de\x00mo\ndescription: x\n---\nbody\n",
		"NaN":                      "---\nname: demo\ndescription: x\nvalue: .nan\n---\nbody\n",
		"Inf":                      "---\nname: demo\ndescription: x\nvalue: .inf\n---\nbody\n",
		"non-string top-level key": "---\n1: x\n---\nbody\n",
		"non-string nested key":    "---\nname: demo\nmeta:\n  1: x\n---\nbody\n",
	}
	for name, skillMD := range tests {
		t.Run(name, func(t *testing.T) {
			fm, warnings := content.AnalyzeSkill([]byte(skillMD), "demo")
			if len(warnings) != 1 || warnings[0].Code != content.WarnFrontmatterInvalid {
				t.Errorf("warnings = %+v, want one %s", warnings, content.WarnFrontmatterInvalid)
			}
			if got := string(fm.JSON()); got != "{}" {
				t.Errorf("fm.JSON() = %s, want {}", got)
			}
			if fm.Fields != nil {
				t.Errorf("fm.Fields = %v, want nil", fm.Fields)
			}
		})
	}
}

func TestFrontmatterAndWarnings(t *testing.T) {
	tests := []struct {
		name        string
		skillMD     string
		slug        string
		description string
		wantCodes   []string
	}{
		{
			name:      "no frontmatter",
			skillMD:   "# Just markdown\n",
			slug:      "demo",
			wantCodes: []string{content.WarnMissingDescription},
		},
		{
			name:      "missing description",
			skillMD:   "---\nname: demo\n---\n# Demo\n",
			slug:      "demo",
			wantCodes: []string{content.WarnMissingDescription},
		},
		{
			name:        "complete",
			skillMD:     "---\nname: demo\ndescription: Does things\nwhen_to_use: Always\n---\n# Demo\n",
			slug:        "demo",
			description: "Does things",
		},
		{
			name:        "multiline and quoted",
			skillMD:     "---\nname: \"demo\"\ndescription: |\n  Line one\n  line two\n---\nbody\n",
			slug:        "demo",
			description: "Line one\nline two\n",
		},
		{
			name:        "crlf",
			skillMD:     "---\r\nname: demo\r\ndescription: Win\r\n---\r\nbody\r\n",
			slug:        "demo",
			description: "Win",
		},
		{
			name:        "bom",
			skillMD:     "\xef\xbb\xbf---\nname: demo\ndescription: BOM\n---\nbody\n",
			slug:        "demo",
			description: "BOM",
		},
		{
			name:      "unclosed delimiter is not frontmatter",
			skillMD:   "---\nname: demo\ndescription: x\n",
			slug:      "demo",
			wantCodes: []string{content.WarnMissingDescription},
		},
		{
			name:      "invalid YAML",
			skillMD:   "---\nname: [unclosed\n---\nbody\n",
			slug:      "demo",
			wantCodes: []string{content.WarnFrontmatterInvalid},
		},
		{
			name:        "name mismatch",
			skillMD:     "---\nname: Other Name\ndescription: Does things\n---\nbody\n",
			slug:        "demo",
			description: "Does things",
			wantCodes:   []string{content.WarnNameMismatch},
		},
		{
			name:        "exactly 1536 characters is fine",
			skillMD:     "---\nname: demo\ndescription: " + strings.Repeat("a", 1536) + "\n---\n",
			slug:        "demo",
			description: strings.Repeat("a", 1536),
		},
		{
			name:        "description and when_to_use over 1536",
			skillMD:     "---\nname: demo\ndescription: " + strings.Repeat("a", 1000) + "\nwhen_to_use: " + strings.Repeat("b", 537) + "\n---\n",
			slug:        "demo",
			description: strings.Repeat("a", 1000),
			wantCodes:   []string{content.WarnDescriptionTooLong},
		},
		{
			name:        "characters not bytes",
			skillMD:     "---\nname: demo\ndescription: " + strings.Repeat("é", 1536) + "\n---\n",
			slug:        "demo",
			description: strings.Repeat("é", 1536),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := []byte(tt.skillMD)
			before := bytes.Clone(original)
			fm, warnings := content.AnalyzeSkill(original, tt.slug)
			if !bytes.Equal(original, before) {
				t.Error("AnalyzeSkill modified the input bytes")
			}
			if fm.Description != tt.description {
				t.Errorf("description = %q, want %q", fm.Description, tt.description)
			}
			var codes []string
			for _, w := range warnings {
				codes = append(codes, w.Code)
			}
			if strings.Join(codes, ",") != strings.Join(tt.wantCodes, ",") {
				t.Errorf("warnings = %v, want %v", codes, tt.wantCodes)
			}
		})
	}
}

func TestFrontmatterJSON(t *testing.T) {
	fm, present, err := content.ParseFrontmatter([]byte("---\nname: demo\ndescription: Hi\ncustom:\n  nested: true\n---\nbody\n"))
	if err != nil || !present {
		t.Fatalf("ParseFrontmatter = %v, %v, %v", fm, present, err)
	}
	var fields map[string]any
	if err := json.Unmarshal(fm.JSON(), &fields); err != nil {
		t.Fatal(err)
	}
	if fields["name"] != "demo" || fields["description"] != "Hi" {
		t.Errorf("fields = %v", fields)
	}
	if nested, ok := fields["custom"].(map[string]any); !ok || nested["nested"] != true {
		t.Errorf("nested fields lost: %v", fields["custom"])
	}
	empty, present, err := content.ParseFrontmatter([]byte("# no frontmatter"))
	if err != nil || present || len(empty.JSON()) != 2 || string(empty.JSON()) != "{}" {
		t.Errorf("empty = %+v, present=%v, err=%v, JSON=%s", empty, present, err, empty.JSON())
	}
}

func TestSkillMD(t *testing.T) {
	files := []content.File{{Path: "./SKILL.md", Data: []byte("md")}, {Path: "a.md", Data: []byte("a")}}
	md, ok := content.SkillMD(files)
	if !ok || string(md) != "md" {
		t.Errorf("SkillMD = %q, %v", md, ok)
	}
	if _, ok := content.SkillMD([]content.File{{Path: "nested/SKILL.md", Data: []byte("x")}}); ok {
		t.Error("nested SKILL.md should not count as the root SKILL.md")
	}
}

// ensure errors.As works on wrapped errors the way the API expects.
func TestErrorsAreAppErrors(t *testing.T) {
	_, err := content.BuildTree(nil)
	var e *apperr.Error
	if !errors.As(err, &e) || e.Kind != apperr.KindInvalid {
		t.Errorf("err = %v", err)
	}
}
