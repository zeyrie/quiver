//go:build unix

package fsx

import (
	"errors"
	"os"
	"syscall"
)

// ErrLocked means another quiver process holds the lock.
var ErrLocked = errors.New("another quiver sync is running")

// Lock takes an exclusive, non-blocking lock on path (created if needed). Call the returned function to
// release it. The lock goes away with the process, so a crash never leaves it stuck.
func Lock(path string) (func(), error) {
	if err := Check(path); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- quiver's own lock file
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { // #nosec G115 -- fd fits
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) // #nosec G115 -- fd fits
		_ = f.Close()
	}, nil
}
