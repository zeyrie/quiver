// Package fsx holds the CLI's filesystem writes: atomic file writes, and a process-wide guard that tests arm so
// that any write under a denied directory (the developer's real home) fails instead of touching real config.
//
// Every package in internal/client that changes the disk goes through these functions, so the guard covers
// all of them.
package fsx

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

var (
	guardMu sync.RWMutex
	denied  []string
	allowed []string
)

// ErrDenied is returned for writes the guard refuses.
var ErrDenied = errors.New("write refused by the test guard")

// Deny makes every later write under dir fail, except writes under a directory passed to Allow. Tests call it
// with the real home directory; production code never does.
func Deny(dir string) {
	guardMu.Lock()
	defer guardMu.Unlock()
	denied = append(denied, clean(dir))
}

// Allow exempts dir from Deny (for temp directories that happen to live under a denied one).
func Allow(dir string) {
	guardMu.Lock()
	defer guardMu.Unlock()
	allowed = append(allowed, clean(dir))
}

func clean(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Clean(p)
}

// Check reports whether a write to path is allowed by the guard.
func Check(path string) error {
	guardMu.RLock()
	defer guardMu.RUnlock()
	if len(denied) == 0 {
		return nil
	}
	p := resolveExisting(path)
	for _, a := range allowed {
		if Within(a, p) {
			return nil
		}
	}
	for _, d := range denied {
		if Within(d, p) {
			return fmt.Errorf("%w: %s", ErrDenied, path)
		}
	}
	return nil
}

// ResolveExisting resolves symlinks in the longest existing prefix of p (the rest is joined on unchanged).
func ResolveExisting(p string) string { return resolveExisting(p) }

// resolveExisting resolves symlinks in the longest existing prefix of p, so a write through a symlink into a
// denied directory is caught too.
func resolveExisting(p string) string {
	p = filepath.Clean(p)
	rest := ""
	for cur := p; ; {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// Within reports whether p is root or inside it (lexically).
func Within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// WriteFileAtomic writes data to path through a temp file in the same directory and a rename, so readers see
// either the old or the new content. With sync, the file is flushed to disk before the rename. The final
// path component is never followed: a symlink at path is replaced, not written through.
func WriteFileAtomic(path string, data []byte, mode fs.FileMode, sync bool) error {
	if err := Check(path); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".quiver-tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if sync {
		if err := tmp.Sync(); err != nil {
			return err
		}
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	ok = true
	if sync {
		syncDir(dir)
	}
	return nil
}

// CreateExclusive creates path with data and mode, failing (with an error matching fs.ErrExist) when anything
// is already there, including a symlink: O_CREATE|O_EXCL never follows one. The file is flushed to disk.
// Concurrent callers can rely on exactly one of them creating it.
func CreateExclusive(path string, data []byte, mode fs.FileMode) error {
	if err := Check(path); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode) // #nosec G304 -- quiver's own file
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(path)
		return werr
	}
	syncDir(filepath.Dir(path))
	return nil
}

// SyncDir flushes a directory's entries to disk (after creating or renaming files in it).
func SyncDir(dir string) { syncDir(dir) }

func syncDir(dir string) {
	d, err := os.Open(dir) // #nosec G304 -- our own directory
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

// MkdirAll creates dir and its parents.
func MkdirAll(dir string, mode fs.FileMode) error {
	if err := Check(dir); err != nil {
		return err
	}
	return os.MkdirAll(dir, mode)
}

// Mkdir creates one directory.
func Mkdir(dir string, mode fs.FileMode) error {
	if err := Check(dir); err != nil {
		return err
	}
	return os.Mkdir(dir, mode)
}

// Remove removes a file, a symlink (not its target) or an empty directory.
func Remove(path string) error {
	if err := Check(path); err != nil {
		return err
	}
	return os.Remove(path)
}

// RemoveAll removes path and everything below it. Read-only directories inside it are made writable first.
func RemoveAll(path string) error {
	if err := Check(path); err != nil {
		return err
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			if info, e := d.Info(); e == nil && info.Mode().Perm()&0o200 == 0 {
				_ = os.Chmod(p, info.Mode().Perm()|0o700) // #nosec G302 G122 -- directory, owner only; quiver's own tree
			}
		}
		return nil
	})
	return os.RemoveAll(path)
}

// Symlink creates newname pointing at target.
func Symlink(target, newname string) error {
	if err := Check(newname); err != nil {
		return err
	}
	return os.Symlink(target, newname)
}

// SymlinkAtomic points newname at target, replacing whatever is at newname (a file or a symlink) atomically.
func SymlinkAtomic(target, newname string) error {
	if err := Check(newname); err != nil {
		return err
	}
	dir := filepath.Dir(newname)
	var tmp string
	for i := 0; ; i++ {
		tmp = filepath.Join(dir, fmt.Sprintf(".%s.quiver-tmp-link-%s", filepath.Base(newname), rand.Text()[:12]))
		err := os.Symlink(target, tmp)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrExist) || i >= 5 {
			return err
		}
	}
	if err := os.Rename(tmp, newname); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	syncDir(dir)
	return nil
}

// Link creates newname as a hard link to oldname. It fails (matching fs.ErrExist) when anything is at
// newname, so it publishes a complete file atomically and exclusively.
func Link(oldname, newname string) error {
	if err := Check(newname); err != nil {
		return err
	}
	return os.Link(oldname, newname)
}

// Rename moves oldpath to newpath.
func Rename(oldpath, newpath string) error {
	if err := Check(newpath); err != nil {
		return err
	}
	if err := Check(oldpath); err != nil {
		return err
	}
	return os.Rename(oldpath, newpath)
}

// Chmod changes path's permissions.
func Chmod(path string, mode fs.FileMode) error {
	if err := Check(path); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

// CopyTree copies src (a file, symlink or directory) to dst, keeping symlinks as symlinks and permissions as
// they are (directories get owner write so the copy can be filled). Every file and directory of the copy is
// flushed to disk before it returns, so a backup survives a crash right after the original is replaced.
func CopyTree(src, dst string) error {
	if err := copyTree(src, dst); err != nil {
		return err
	}
	syncDir(filepath.Dir(dst))
	return nil
}

func copyTree(src, dst string) error {
	if err := Check(dst); err != nil {
		return err
	}
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		t, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(t, dst)
	case info.IsDir():
		if err := os.MkdirAll(dst, 0o700); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyTree(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		syncDir(dst)
		return nil
	case info.Mode().IsRegular():
		data, err := os.ReadFile(src) // #nosec G304 -- backing up a path quiver manages
		if err != nil {
			return err
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm()|0o200) // #nosec G302 G304 G703 -- backup copy
		if err != nil {
			return err
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		return os.Chmod(dst, info.Mode().Perm()) // #nosec G302 -- keeps the original permissions
	default:
		return fmt.Errorf("can't copy %s: not a file, directory or symlink", src)
	}
}
