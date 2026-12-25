package importer

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/content"
)

// TestOriginalsKeepIsIdempotent: keeping the same original (same path, action and hash) with an intact copy does
// nothing the second time; a different hash is a new original and gets a second entry.
func TestOriginalsKeepIsIdempotent(t *testing.T) {
	state := t.TempDir()
	home := t.TempDir()
	o, err := LoadOriginals(state)
	if err != nil {
		t.Fatalf("LoadOriginals: %v", err)
	}
	path := filepath.Join(home, "CLAUDE.md")
	const content = "my instructions\n"
	src1 := filepath.Join(home, "src1", "CLAUDE.md")
	src2 := filepath.Join(home, "src2", "CLAUDE.md")
	writeFile(t, src1, content)
	writeFile(t, src2, content)
	orig := Original{Path: path, Kind: "file", Action: "retire", Hash: hashOf([]byte(content))}

	if err := o.Keep(orig, src1); err != nil {
		t.Fatalf("first Keep: %v", err)
	}
	if err := o.Keep(orig, src2); err != nil {
		t.Fatalf("second Keep (same original): %v", err)
	}
	if len(o.Items) != 1 {
		t.Fatalf("items after keeping the same original twice = %d, want 1", len(o.Items))
	}
	dirs := entriesUnder(t, filepath.Join(state, OriginalsDir))
	if len(dirs) != 1 {
		t.Errorf("entries under originals/ = %v, want 1", dirs)
	}
	loaded, err := LoadOriginals(state)
	if err != nil {
		t.Fatalf("LoadOriginals: %v", err)
	}
	if len(loaded.Items) != 1 {
		t.Fatalf("loaded items = %+v, want 1", loaded.Items)
	}
	if got := loaded.Items[0].Digest; !strings.HasPrefix(got, "sha256:") || got == "sha256:" {
		t.Errorf("round-tripped Digest = %q, want a non-empty sha256: digest", got)
	}

	const otherContent = "something else\n"
	src3 := filepath.Join(home, "src3", "CLAUDE.md")
	writeFile(t, src3, otherContent)
	origOther := Original{Path: path, Kind: "file", Action: "retire", Hash: hashOf([]byte(otherContent))}
	if err := o.Keep(origOther, src3); err != nil {
		t.Fatalf("Keep with a different hash: %v", err)
	}
	if len(o.Items) != 2 {
		t.Errorf("items after keeping a different content for the same path = %d, want 2", len(o.Items))
	}
	if got := entriesUnder(t, filepath.Join(state, OriginalsDir)); len(got) != 2 {
		t.Errorf("entries under originals/ = %v, want 2", got)
	}
}

// TestOriginalsKeepChecksTheHash: a copy that doesn't match the imported hash is refused, nothing is added to
// the record, and no copy is left under originals/.
func TestOriginalsKeepChecksTheHash(t *testing.T) {
	state := t.TempDir()
	home := t.TempDir()
	o, err := LoadOriginals(state)
	if err != nil {
		t.Fatalf("LoadOriginals: %v", err)
	}
	path := filepath.Join(home, "CLAUDE.md")
	src := filepath.Join(home, "src", "CLAUDE.md")
	writeFile(t, src, "not what was imported\n")
	orig := Original{Path: path, Kind: "file", Action: "retire", Hash: hashOf([]byte("what was imported\n"))}
	err = o.Keep(orig, src)
	if err == nil || !strings.Contains(err.Error(), "doesn't hold what was imported") {
		t.Fatalf("Keep with a wrong hash: err = %v, want one containing %q", err, "doesn't hold what was imported")
	}
	if len(o.Items) != 0 {
		t.Errorf("items = %+v, want none", o.Items)
	}
	if left := entriesUnder(t, filepath.Join(state, OriginalsDir)); len(left) != 0 {
		t.Errorf("entries left under originals/: %v, want none", left)
	}
}

// TestOriginalsRestoreRefusesATamperedCopy: when the stored copy changed after it was kept, Restore refuses it,
// leaves the path absent, and keeps the item in the record and on disk.
func TestOriginalsRestoreRefusesATamperedCopy(t *testing.T) {
	state := t.TempDir()
	home := t.TempDir()
	o, err := LoadOriginals(state)
	if err != nil {
		t.Fatalf("LoadOriginals: %v", err)
	}
	path := filepath.Join(home, "CLAUDE.md")
	const body = "my instructions\n"
	writeFile(t, path, body)
	if err := o.Keep(Original{Path: path, Kind: "file", Action: "retire", Hash: hashOf([]byte(body))}, path); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	stored := filepath.Join(state, OriginalsDir, o.Items[0].Stored)
	writeFile(t, stored, "tampered\n")

	restored, err := o.Restore(nil)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if len(restored) != 1 {
		t.Fatalf("restored = %+v, want 1", restored)
	}
	if r := restored[0]; r.Done || !strings.Contains(r.Reason, "changed since it was kept") {
		t.Errorf("restored = %+v, want not done with a reason it changed since it was kept", r)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("path exists (err = %v), want nothing written at the path", err)
	}
	if len(o.Items) != 1 {
		t.Errorf("item dropped from the record: %+v, want it kept", o.Items)
	}
	onDisk, err := LoadOriginals(state)
	if err != nil {
		t.Fatalf("LoadOriginals: %v", err)
	}
	if len(onDisk.Items) != 1 {
		t.Errorf("on-disk items = %+v, want the item kept on disk", onDisk.Items)
	}
}

// TestOriginalsRestoreRefusesWithoutDigest: an item recorded without a digest can't be checked, so Restore
// refuses it and writes nothing at the path.
func TestOriginalsRestoreRefusesWithoutDigest(t *testing.T) {
	state := t.TempDir()
	home := t.TempDir()
	path := filepath.Join(home, "CLAUDE.md")
	const body = "my instructions\n"
	stored := filepath.Join("copy", "CLAUDE.md")
	writeFile(t, filepath.Join(state, OriginalsDir, stored), body)
	writeFile(t, filepath.Join(state, OriginalsFile), `{
  "version": 1,
  "items": [
    {
      "path": `+strconv.Quote(path)+`,
      "kind": "file",
      "action": "retire",
      "stored": `+strconv.Quote(filepath.ToSlash(stored))+`,
      "hash": `+strconv.Quote(hashOf([]byte(body)))+`,
      "digest": ""
    }
  ]
}
`)
	o, err := LoadOriginals(state)
	if err != nil {
		t.Fatalf("LoadOriginals: %v", err)
	}
	if len(o.Items) != 1 || o.Items[0].Digest != "" {
		t.Fatalf("loaded items = %+v, want 1 with an empty digest", o.Items)
	}

	restored, err := o.Restore(nil)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if len(restored) != 1 {
		t.Fatalf("restored = %+v, want 1", restored)
	}
	if r := restored[0]; r.Done || !strings.Contains(r.Reason, "can't be checked") {
		t.Errorf("restored = %+v, want not done with a reason it can't be checked", r)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("path exists (err = %v), want nothing written at the path", err)
	}
}

// TestOriginalsRestoreChecksASkillsTreeHash: a skill directory kept with its tree hash restores byte for byte
// when the copy still matches both the digest and the tree hash.
func TestOriginalsRestoreChecksASkillsTreeHash(t *testing.T) {
	state := t.TempDir()
	home := t.TempDir()
	o, err := LoadOriginals(state)
	if err != nil {
		t.Fatalf("LoadOriginals: %v", err)
	}
	dir := filepath.Join(home, "skills", "demo")
	const skillMD = "---\nname: demo\n---\nDemo\n"
	const runSh = "#!/bin/sh\necho hi\n"
	writeFile(t, filepath.Join(dir, "SKILL.md"), skillMD)
	writeFile(t, filepath.Join(dir, "scripts", "run.sh"), runSh)
	var ignored []string
	files, _, reason := readSkill(dir, &ignored)
	if reason != "" {
		t.Fatalf("readSkill: %s", reason)
	}
	tree, err := content.BuildTree(files)
	if err != nil {
		t.Fatalf("BuildTree: %v", err)
	}
	h, err := tree.Hash()
	if err != nil {
		t.Fatalf("tree hash: %v", err)
	}
	if err := o.Keep(Original{Path: dir, Kind: "skill", Action: "retire", Hash: h.Prefixed()}, dir); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}

	restored, err := o.Restore(nil)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if len(restored) != 1 {
		t.Fatalf("restored = %+v, want 1", restored)
	}
	if r := restored[0]; !r.Done || r.Reason != "" {
		t.Fatalf("restored = %+v, want restored", r)
	}
	for rel, want := range map[string]string{
		"SKILL.md":       skillMD,
		"scripts/run.sh": runSh,
	} {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("restored %s: %v", rel, err)
			continue
		}
		if string(b) != want {
			t.Errorf("restored %s = %q, want %q", rel, b, want)
		}
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func entriesUnder(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}
