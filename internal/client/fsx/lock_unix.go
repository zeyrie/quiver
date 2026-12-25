//go:build unix

package fsx

import (
	"errors"
	"io/fs"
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
	return lockFile(f)
}

// LockHeld reports whether another process holds the lock on path. It never creates the file: a missing lock
// file means nobody holds it (false, nil). An existing file is locked non-blocking and released at once, so
// the lock isn't held between the check and the answer.
func LockHeld(path string) (bool, error) {
	if err := Check(path); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0) // #nosec G304 -- quiver's own lock file
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	unlock, err := lockFile(f)
	if errors.Is(err, ErrLocked) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	unlock()
	return false, nil
}

// lockFile takes an exclusive, non-blocking flock on the open file f; ErrLocked when another process holds it.
func lockFile(f *os.File) (func(), error) {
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
