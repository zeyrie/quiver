package doctor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/paths"
)

// PermIssue is a quiver file or directory with looser permissions than quiver keeps it.
type PermIssue struct {
	Path string // absolute path
	Mode fs.FileMode
	Want fs.FileMode // 0700 for directories, 0600 for private files
	Dir  bool
}

// Quiver directories and files that must be private (no group or other bits). Not checked by design (they hold
// no secrets): config.toml and manifest.json (0644), the skill store, rendered/, work/ and the cache.
const (
	permDir  fs.FileMode = 0o700
	permFile fs.FileMode = 0o600
)

// CheckPerms looks at quiver's own directories and private files (docs/05, "Files on the machine"): the state
// directory, secrets/, backups/, logs/, keyring/, originals/ and QUIVER_HOME, each only if it exists and
// checked with os.Stat (a symlinked directory is followed, like Paths.Ensure); state.json, import.json,
// originals.json, sync.lock and the QUIVER_HOME marker; and everything under backups/, originals/, keyring/
// and secrets/ recursively (filepath.WalkDir never follows symlinks; symlinks are skipped).
func CheckPerms(p paths.Paths) ([]PermIssue, error) {
	var issues []PermIssue
	seen := map[string]bool{}
	add := func(path string, mode, want fs.FileMode, dir bool) {
		if seen[path] {
			return
		}
		seen[path] = true
		issues = append(issues, PermIssue{Path: path, Mode: mode.Perm(), Want: want, Dir: dir})
	}

	dirs := []string{p.StateDir, p.Secrets(), p.Backups(), p.Logs(), p.Keyring(), filepath.Join(p.StateDir, importer.OriginalsDir)}
	if p.QuiverHome != "" {
		dirs = append(dirs, p.QuiverHome)
	}
	for _, d := range dirs {
		fi, err := os.Stat(d)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			continue // a file where a directory should be is an error Paths.Ensure reports, not a permission issue
		}
		if fi.Mode().Perm()&0o077 != 0 {
			add(filepath.Clean(d), fi.Mode().Perm(), permDir, true)
		}
	}

	files := []string{
		p.StateFile(),
		filepath.Join(p.StateDir, importer.JournalFile),
		filepath.Join(p.StateDir, importer.OriginalsFile),
		p.Lock(),
	}
	if p.QuiverHome != "" {
		files = append(files, filepath.Join(p.QuiverHome, paths.MarkerFile))
	}
	for _, f := range files {
		fi, err := os.Lstat(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if fi.Mode()&fs.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			continue
		}
		if fi.Mode().Perm()&0o077 != 0 {
			add(filepath.Clean(f), fi.Mode().Perm(), permFile, false)
		}
	}

	// Recursively under the private trees: directories 0700, regular files private. Symlinks are skipped (never
	// followed, never chmodded).
	for _, root := range []string{p.Backups(), filepath.Join(p.StateDir, importer.OriginalsDir), p.Keyring(), p.Secrets()} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if path == root {
				return nil // the root itself is in the directories list above
			}
			if d.Type()&fs.ModeSymlink != 0 {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			switch {
			case d.IsDir():
				if info.Mode().Perm()&0o077 != 0 {
					add(filepath.Clean(path), info.Mode().Perm(), permDir, true)
				}
			case info.Mode().IsRegular():
				if info.Mode().Perm()&0o077 != 0 {
					add(filepath.Clean(path), info.Mode().Perm(), permFile, false)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return issues, nil
}

// FixPerms tightens the permissions of issues: each path is Lstat'ed again and skipped if it's now a symlink
// or already fine (never chmod a symlink). Directories become 0700 and files mode &^ 0o077. fsx.Chmod goes
// through the write guard.
func FixPerms(issues []PermIssue) (fixed []PermIssue, errs []error) {
	for _, is := range issues {
		fi, err := os.Lstat(is.Path)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", is.Path, err))
			continue
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			continue
		}
		cur := fi.Mode().Perm()
		if cur&0o077 == 0 {
			continue
		}
		if is.Dir {
			if !fi.IsDir() {
				continue
			}
			if err := fsx.Chmod(is.Path, permDir); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", is.Path, err))
				continue
			}
		} else {
			if !fi.Mode().IsRegular() {
				continue
			}
			if err := fsx.Chmod(is.Path, cur&^0o077); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", is.Path, err))
				continue
			}
		}
		fixed = append(fixed, PermIssue{Path: is.Path, Mode: cur, Want: is.Want, Dir: is.Dir})
	}
	return fixed, errs
}

// PermissionsCheck builds the permissions check: a problem per offending entry, fixable.
func PermissionsCheck(home string, issues []PermIssue) Check {
	c := newCheck(CheckPermissions, "quiver's private files and directories have safe permissions")
	for _, is := range issues {
		want, what := "0600", "quiver keeps it 0600"
		if is.Dir {
			want, what = "0700", "quiver keeps it 0700"
		}
		c.add(Finding{Status: StatusProblem, Kind: KindPermissions, Path: Tilde(home, is.Path),
			Message: fmt.Sprintf("is %04o; %s", is.Mode.Perm(), what),
			Fix:     fmt.Sprintf("quiver doctor --fix sets it to %s", want), Fixable: true})
	}
	if len(issues) > 0 {
		c.Summary = plural(len(issues), "quiver file or directory") + " has looser permissions than quiver keeps"
	}
	return c
}
