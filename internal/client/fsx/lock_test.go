//go:build unix

package fsx

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLockHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sync.lock")
	// Missing: nobody holds it, and it isn't created.
	held, err := LockHeld(path)
	if err != nil || held {
		t.Fatalf("LockHeld(missing) = %v, %v; want false, nil", held, err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("LockHeld created the lock file (Lstat: %v)", err)
	}
	// Held by this process through Lock: LockHeld sees it, without releasing it.
	unlock, err := Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	if held, err := LockHeld(path); err != nil || !held {
		t.Fatalf("LockHeld(held) = %v, %v; want true, nil", held, err)
	}
	// LockHeld's own lock, if it took one, is released at once: Lock still works.
	if _, err := Lock(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("Lock while held = %v, want ErrLocked", err)
	}
	unlock()
	if held, err := LockHeld(path); err != nil || held {
		t.Fatalf("LockHeld(released) = %v, %v; want false, nil", held, err)
	}
	// The file stays after the lock is released: LockHeld still reports it free.
	unlock2, err := Lock(path)
	if err != nil {
		t.Fatalf("Lock after release: %v", err)
	}
	unlock2()
	if held, err := LockHeld(path); err != nil || held {
		t.Fatalf("LockHeld(free) = %v, %v; want false, nil", held, err)
	}
}
