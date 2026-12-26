package machine

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/importer"
)

// TidyAfterUnenroll removes what an unenroll leaves empty in quiver's own directories (ADR-016): state.json
// when it lists no items, originals.json when it lists none, sync.lock, and then each of quiver's
// directories that is empty, deepest first. It never removes a directory that holds anything (rmdir only),
// a symlink (a directory linked into a dotfiles repository stays, and so does what it points to), the XDG
// base directories (~/.config, ~/.local/share, …), or the QUIVER_HOME directory and its .quiver-home marker.
// Backups, logs, kept originals and cached blobs stay when they hold files. It returns the paths it removed.
// The caller holds the sync lock; removing sync.lock while holding it is safe enough here: lock attempts are
// non-blocking, so nobody waits on the old file, and nothing can run against an unenrolled machine.
func (d *Deps) TidyAfterUnenroll() (removed []string, err error) {
	var errs []error
	keep := func(e error) {
		if e != nil {
			errs = append(errs, e)
		}
	}
	removed = []string{}
	didRemove := func(p string, e error) {
		switch {
		case e == nil:
			removed = append(removed, p)
		case errors.Is(e, fs.ErrNotExist):
		default:
			keep(e)
		}
	}

	// Files: only what quiver wrote and that lists nothing goes; a symlink or something that doesn't load is
	// kept (not an error).
	if st, e := apply.LoadState(d.Paths.StateFile()); e == nil && len(st.Items) == 0 {
		if fi, e := os.Lstat(d.Paths.StateFile()); e == nil && fi.Mode().IsRegular() {
			didRemove(d.Paths.StateFile(), fsx.Remove(d.Paths.StateFile()))
		}
	}
	originalsFile := filepath.Join(d.Paths.StateDir, importer.OriginalsFile)
	if o, e := importer.LoadOriginals(d.Paths.StateDir); e == nil && len(o.Items) == 0 {
		if fi, e := os.Lstat(originalsFile); e == nil && fi.Mode().IsRegular() {
			didRemove(originalsFile, fsx.Remove(originalsFile))
		}
	}
	if fi, e := os.Lstat(d.Paths.Lock()); e == nil && fi.Mode().IsRegular() {
		didRemove(d.Paths.Lock(), fsx.Remove(d.Paths.Lock()))
	}

	// Directories, deepest first. Only a real directory (never a symlink) is tried, and only with rmdir: a
	// non-empty one stays (not an error), and so does a file where a directory should be.
	rmdir := func(dir string) {
		fi, e := os.Lstat(dir)
		if e != nil || !fi.IsDir() {
			return
		}
		switch e := os.Remove(dir); {
		case e == nil:
			removed = append(removed, dir)
		case errors.Is(e, fs.ErrNotExist), isDirNotEmpty(e):
		default:
			keep(e)
		}
	}
	subdirs := []string{
		d.Paths.Skills(), d.Paths.Rendered(), d.Paths.Secrets(), d.Paths.Work(),
		d.Paths.Backups(), d.Paths.Logs(), d.Paths.Keyring(), filepath.Join(d.Paths.StateDir, importer.OriginalsDir),
		d.Paths.BlobStore(),
	}
	topdirs := []string{d.Paths.DataDir, d.Paths.StateDir, d.Paths.CacheDir, d.Paths.ConfigDir}
	for _, dir := range subdirs {
		rmdir(dir)
	}
	if d.Paths.QuiverHome == "" {
		for _, dir := range topdirs {
			rmdir(dir)
		}
	}
	// With QUIVER_HOME the four top-level directories are the QUIVER_HOME directory: it stays, with its marker.
	return removed, errors.Join(errs...)
}

// isDirNotEmpty reports whether err (from removing a directory) is the filesystem's "directory not empty".
func isDirNotEmpty(err error) bool {
	return errors.Is(err, fs.ErrExist) || errors.Is(err, syscall.ENOTEMPTY)
}
