package fsx

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestGuard(t *testing.T) {
	root := t.TempDir()
	denied := filepath.Join(root, "realhome")
	allowedDir := filepath.Join(denied, "tmp")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	Deny(denied)
	Allow(allowedDir)

	if err := WriteFileAtomic(filepath.Join(denied, ".claude.json"), []byte("x"), 0o644, false); !errors.Is(err, ErrDenied) {
		t.Fatalf("write under denied dir: %v, want ErrDenied", err)
	}
	if err := WriteFileAtomic(filepath.Join(allowedDir, "ok"), []byte("x"), 0o644, false); err != nil {
		t.Fatalf("write under allowed dir: %v", err)
	}
	// A symlink from an allowed place into the denied directory doesn't get around the guard.
	link := filepath.Join(root, "sneaky")
	if err := os.Symlink(denied, link); err != nil {
		t.Fatal(err)
	}
	if err := MkdirAll(filepath.Join(link, "x"), 0o755); !errors.Is(err, ErrDenied) {
		t.Fatalf("write through symlink: %v, want ErrDenied", err)
	}
	if err := WriteFileAtomic(filepath.Join(root, "fine"), []byte("x"), 0o600, true); err != nil {
		t.Fatal(err)
	}
}

func TestWriteFileAtomicReplacesSymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside")
	if err := os.WriteFile(outside, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(link, []byte("new"), 0o644, false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(outside); string(b) != "precious" {
		t.Fatalf("write followed the symlink: outside = %q", b)
	}
	if fi, _ := os.Lstat(link); fi.Mode()&os.ModeSymlink != 0 {
		t.Fatal("symlink wasn't replaced")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}
