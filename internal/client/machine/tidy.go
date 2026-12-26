package machine

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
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
//
// A top-level directory (config, data, state, cache; QUIVER_HOME when QUIVER_HOME is set) that is a symlink or
// isn't a real directory is left alone with everything under it: nothing inside the directory it points to is
// touched either.
//
// The caller holds the sync lock; removing sync.lock while holding it is safe enough here: lock attempts are
// non-blocking, so nobody waits on the old file, and nothing can run against an unenrolled machine.
func (d *Deps) TidyAfterUnenroll() (removed []string, err error) {
	var errs []error
	removed = []string{}
	didRemove := func(p string, e error) {
		switch {
		case e == nil:
			removed = append(removed, p)
		case errors.Is(e, fs.ErrNotExist):
		default:
			errs = append(errs, e)
		}
	}

	// The top-level quiver directories: with QUIVER_HOME the one QUIVER_HOME directory; else config, data,
	// state and cache. Each lists the subdirectories and files that live in it (only state has files to tidy).
	p := d.Paths
	type top struct {
		dir     string
		subdirs []string
		files   []string // files tidy may remove (state.json, originals.json, sync.lock)
	}
	tops := []top{
		{dir: p.ConfigDir},
		{dir: p.DataDir, subdirs: []string{p.Skills(), p.Rendered(), p.Secrets(), p.Work()}},
		{dir: p.StateDir,
			subdirs: []string{p.Backups(), p.Logs(), p.Keyring(), filepath.Join(p.StateDir, importer.OriginalsDir)},
			files:   []string{p.StateFile(), filepath.Join(p.StateDir, importer.OriginalsFile), p.Lock()}},
		{dir: p.CacheDir, subdirs: []string{p.BlobStore()}},
	}
	quiverHome := p.QuiverHome != ""
	if quiverHome {
		// All four are the QUIVER_HOME directory: tidy the subdirectories it holds (when it is a real
		// directory), never the directory itself or its marker.
		tops = []top{{dir: p.QuiverHome,
			subdirs: []string{
				p.Skills(), p.Rendered(), p.Secrets(), p.Work(),
				p.Backups(), p.Logs(), p.Keyring(), filepath.Join(p.StateDir, importer.OriginalsDir),
				p.BlobStore(),
			},
			files: []string{p.StateFile(), filepath.Join(p.StateDir, importer.OriginalsFile), p.Lock()}}}
	}

	// Only the top-level directories that are real directories (not symlinks) are tidied; a symlinked one stays
	// with everything under it. With QUIVER_HOME, its own files (state.json, originals.json, sync.lock) live in
	// the QUIVER_HOME directory and are tidied there; the directory itself and its marker are left alone.
	var files, dirs []string
	for _, t := range tops {
		if !realDir(t.dir) {
			continue
		}
		files = append(files, t.files...)
		dirs = append(dirs, t.subdirs...)
		if !quiverHome {
			dirs = append(dirs, t.dir)
		}
	}

	// Files go only when they are regular files and list nothing; a symlink or something that doesn't load is
	// kept (not an error).
	for _, f := range deepestFirst(files) {
		switch f {
		case p.StateFile():
			if st, e := apply.LoadState(f); e == nil && len(st.Items) == 0 && regularFile(f) {
				didRemove(f, fsx.Remove(f))
			}
		case filepath.Join(p.StateDir, importer.OriginalsFile):
			if o, e := importer.LoadOriginals(p.StateDir); e == nil && len(o.Items) == 0 && regularFile(f) {
				didRemove(f, fsx.Remove(f))
			}
		case p.Lock():
			if regularFile(f) {
				didRemove(f, fsx.Remove(f))
			}
		}
	}
	// Directories, deepest first: rmdir only, so a non-empty one stays (not an error); a symlink or a file
	// where a directory should be stays too.
	for _, dir := range deepestFirst(dirs) {
		if !realDir(dir) {
			continue
		}
		switch e := os.Remove(dir); {
		case e == nil:
			didRemove(dir, nil)
		case errors.Is(e, fs.ErrNotExist), isDirNotEmpty(e):
		default:
			errs = append(errs, e)
		}
	}
	return removed, errors.Join(errs...)
}

// deepestFirst returns paths in removal order: the deepest path first (most separators), ties in their
// original order. Duplicates are dropped.
func deepestFirst(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return pathDepth(out[i]) > pathDepth(out[j]) })
	return out
}

// pathDepth is how many separators the cleaned path has.
func pathDepth(path string) int {
	depth := 0
	for _, r := range filepath.Clean(path) {
		if r == filepath.Separator {
			depth++
		}
	}
	return depth
}

// realDir reports whether path is a real directory (not a symlink, not a file).
func realDir(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.IsDir()
}

// regularFile reports whether path is a regular file (not a symlink).
func regularFile(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular()
}

// isDirNotEmpty reports whether err (from removing a directory) is the filesystem's "directory not empty".
func isDirNotEmpty(err error) bool {
	return errors.Is(err, fs.ErrExist) || errors.Is(err, syscall.ENOTEMPTY)
}
