//go:build unix

package fsx

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestReadRegular(t *testing.T) {
	dir := t.TempDir()
	// A regular file is read; over the limit is ErrTooLarge; missing is fs.ErrNotExist.
	f := filepath.Join(dir, "cfg.json")
	if err := os.WriteFile(f, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadRegular(f, 5)
	if err != nil || string(got) != "hello" {
		t.Fatalf("ReadRegular = %q, %v", got, err)
	}
	if data, err := ReadRegular(f, 4); !errors.Is(err, ErrTooLarge) || len(data) != 4 {
		t.Fatalf("over the limit = %d bytes, %v; want the first 4 bytes and ErrTooLarge", len(data), err)
	}
	if _, err := ReadRegular(filepath.Join(dir, "nope"), 5); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing = %v, want fs.ErrNotExist", err)
	}
	// A symlink to a regular file is followed (dotfile managers link config files).
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(f, link); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadRegular(link, 5); err != nil || string(got) != "hello" {
		t.Fatalf("ReadRegular(symlink) = %q, %v", got, err)
	}
	// A directory isn't a regular file.
	if _, err := ReadRegular(dir, 5); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("directory = %v, want ErrNotRegular", err)
	}
	// A FIFO with no writer returns ErrNotRegular at once, without blocking.
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRegular(fifo, 5); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("FIFO = %v, want ErrNotRegular", err)
	}
}
