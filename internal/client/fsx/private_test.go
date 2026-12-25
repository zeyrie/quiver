package fsx

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A private copy is 0600 (directories 0700) whatever the source's modes, records them, and SetPerms gives them
// back on a copy made from it.
func TestCopyTreePrivateAndSetPerms(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(filepath.Join(src, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "scripts", "run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(src, "SKILL.md"), filepath.Join(src, "scripts", "run.sh"), filepath.Join(src, "scripts"), src} {
		fi, _ := os.Stat(p)
		_ = os.Chmod(p, fi.Mode().Perm()) // undo the umask
	}
	if err := os.Chmod(filepath.Join(src, "scripts"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("SKILL.md", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}

	stored := filepath.Join(dir, "stored")
	perms, err := CopyTreePrivate(src, stored)
	if err != nil {
		t.Fatal(err)
	}
	want := Perms{".": 0o755, "SKILL.md": 0o644, "scripts": 0o750, "scripts/run.sh": 0o755}
	if len(perms) != len(want) {
		t.Fatalf("perms = %v, want %v", perms, want)
	}
	for rel, p := range want {
		if perms[rel] != p {
			t.Errorf("perms[%s] = %o, want %o", rel, perms[rel], p)
		}
	}
	for rel, mode := range map[string]os.FileMode{".": 0o700, "SKILL.md": 0o600, "scripts": 0o700, "scripts/run.sh": 0o600} {
		fi, err := os.Stat(filepath.Join(stored, rel))
		if err != nil || fi.Mode().Perm() != mode {
			t.Errorf("stored %s: %v %v, want %o", rel, fi, err, mode)
		}
	}
	if l, err := os.Readlink(filepath.Join(stored, "link")); err != nil || l != "SKILL.md" {
		t.Errorf("link: %q %v", l, err)
	}

	// The record survives JSON as octal strings.
	b, err := json.Marshal(perms)
	if err != nil {
		t.Fatal(err)
	}
	var back Perms
	if err := json.Unmarshal(b, &back); err != nil || back["scripts/run.sh"] != 0o755 {
		t.Fatalf("json %s → %v %v", b, back, err)
	}
	var bad Perms
	if err := json.Unmarshal([]byte(`{"x":"0999"}`), &bad); err == nil {
		t.Fatal("a bad permission was accepted")
	}

	restored := filepath.Join(dir, "restored")
	if err := CopyTree(stored, restored); err != nil {
		t.Fatal(err)
	}
	if err := SetPerms(restored, back); err != nil {
		t.Fatal(err)
	}
	for rel, p := range want {
		fi, err := os.Stat(filepath.Join(restored, rel))
		if err != nil || fi.Mode().Perm() != os.FileMode(p) {
			t.Errorf("restored %s: %v %v, want %o", rel, fi, err, p)
		}
	}
	if err := SetPerms(restored, Perms{"../escape": 0o600}); err == nil {
		t.Fatal("SetPerms followed a record outside the copy")
	}
}
