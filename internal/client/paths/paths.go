// Package paths resolves where the CLI keeps its files (docs/05-cli-and-sync.md, "Files on the machine";
// ADR-016). It is the only place these paths are built: every other package asks Paths for a named path.
//
// Quiver's files follow the XDG base directories, on macOS too:
//
//	config  $XDG_CONFIG_HOME/quiver  (default ~/.config/quiver)       config.toml
//	data    $XDG_DATA_HOME/quiver    (default ~/.local/share/quiver)  skills/, rendered/, secrets/, work/
//	state   $XDG_STATE_HOME/quiver   (default ~/.local/state/quiver)  state.json, manifest.json, sync.lock, backups/, keyring/, logs/
//	cache   $XDG_CACHE_HOME/quiver   (default ~/.cache/quiver)        store/
//
// XDG values that are empty or relative are ignored, as the XDG spec says. QUIVER_HOME overrides all four:
// everything then lives in that one directory with the same relative layout (for tests and trials).
//
// HOME is where agent tools keep their config. Tests and development runs point HOME (and QUIVER_HOME or the
// XDG variables) at temp directories (see AGENTS.md).
package paths

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zeyrie/quiver/internal/client/fsx"
)

// Environment variables that decide the layout.
const (
	EnvHome       = "HOME"
	EnvQuiverHome = "QUIVER_HOME"
	EnvConfigHome = "XDG_CONFIG_HOME"
	EnvDataHome   = "XDG_DATA_HOME"
	EnvStateHome  = "XDG_STATE_HOME"
	EnvCacheHome  = "XDG_CACHE_HOME"
)

// app is the directory name quiver uses under each XDG base directory.
const app = "quiver"

// Kind is one of the four kinds of directory.
type Kind string

// The four kinds, in the order status prints them.
const (
	KindConfig Kind = "config"
	KindData   Kind = "data"
	KindState  Kind = "state"
	KindCache  Kind = "cache"
)

// Paths is the resolved layout.
type Paths struct {
	Home string // the user's home directory; agent tool paths resolve from here

	ConfigDir string // config.toml
	DataDir   string // skills/, rendered/, secrets/, work/
	StateDir  string // state.json, manifest.json, sync.lock, backups/, keyring/, logs/
	CacheDir  string // store/: safe to delete

	// QuiverHome is the QUIVER_HOME directory when that override is in effect (then all four directories are
	// this one), and "" otherwise.
	QuiverHome string

	// XDGConfigHome is the user's XDG config base directory: $XDG_CONFIG_HOME when it's absolute, else
	// ~/.config. Agent tools that follow XDG (OpenCode) keep their config there. QUIVER_HOME doesn't change it:
	// it only moves quiver's own files.
	XDGConfigHome string
}

// Resolve reads HOME, QUIVER_HOME and the XDG base directory variables from getenv (os.Getenv in
// production).
func Resolve(getenv func(string) string) (Paths, error) {
	home := getenv(EnvHome)
	if home == "" {
		return Paths{}, errors.New("HOME is not set")
	}
	if !filepath.IsAbs(home) {
		return Paths{}, errors.New("HOME must be an absolute path")
	}
	home = filepath.Clean(home)

	var p Paths
	if qh := getenv(EnvQuiverHome); qh != "" {
		if !filepath.IsAbs(qh) {
			return Paths{}, errors.New("QUIVER_HOME must be an absolute path")
		}
		p = InOne(home, qh)
	} else {
		p = Paths{
			Home:      home,
			ConfigDir: filepath.Join(xdgBase(getenv, EnvConfigHome, home, ".config"), app),
			DataDir:   filepath.Join(xdgBase(getenv, EnvDataHome, home, ".local", "share"), app),
			StateDir:  filepath.Join(xdgBase(getenv, EnvStateHome, home, ".local", "state"), app),
			CacheDir:  filepath.Join(xdgBase(getenv, EnvCacheHome, home, ".cache"), app),
		}
	}
	p.XDGConfigHome = xdgBase(getenv, EnvConfigHome, home, ".config")
	for _, l := range p.Locations() {
		if containsHome(l.Dir, home) {
			// Quiver treats its directories as its own (it removes and rebuilds parts of them), so none of them
			// can be the home directory or contain it.
			linked := ""
			if fsx.ResolveExisting(l.Dir) != l.Dir {
				linked = " or where the directory links to (" + fsx.ResolveExisting(l.Dir) + ")"
			}
			if p.QuiverHome != "" {
				return Paths{}, fmt.Errorf("QUIVER_HOME (%s) is your home directory or contains it; unset QUIVER_HOME, "+
					"or set it to a new, empty directory such as %s; check QUIVER_HOME%s", l.Dir,
					filepath.Join(home, "quiver-test"), linked)
			}
			return Paths{}, fmt.Errorf("quiver's %s directory (%s) is your home directory or contains it; check %s%s",
				l.Kind, l.Dir, l.Env, linked)
		}
	}
	return p, nil
}

// Ignored lists the XDG variables in getenv that are set but ignored because they aren't absolute paths
// (relative, or starting with ~, which the shell didn't expand), as one warning each. With QUIVER_HOME set the
// variables don't matter for quiver's files, so only XDG_CONFIG_HOME (used for agent tools' config) is checked.
func Ignored(getenv func(string) string) []string {
	vars := []string{EnvConfigHome, EnvDataHome, EnvStateHome, EnvCacheHome}
	if getenv(EnvQuiverHome) != "" {
		vars = vars[:1]
	}
	var out []string
	for _, k := range vars {
		if v := getenv(k); v != "" && !filepath.IsAbs(v) {
			out = append(out, fmt.Sprintf("ignoring %s=%q: it isn't an absolute path (XDG spec), so the default is used", k, v))
		}
	}
	return out
}

// containsHome reports whether dir is the home directory or one of its ancestors, comparing real directories
// (symlinks, letter case on case-insensitive file systems, /var vs /private/var), not just path text.
func containsHome(dir, home string) bool {
	if fsx.Within(dir, home) {
		return true
	}
	if fsx.Within(fsx.ResolveExisting(dir), fsx.ResolveExisting(home)) {
		return true
	}
	di, err := os.Stat(dir)
	if err != nil {
		// A directory that doesn't exist can't be an existing home or contain it.
		return false
	}
	// Walk up from home (as written, and with its symlinks resolved) comparing each step with dir.
	for _, start := range []string{home, fsx.ResolveExisting(home)} {
		for cur := start; ; {
			if hi, err := os.Stat(cur); err == nil && os.SameFile(di, hi) {
				return true
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}
	return false
}

// InOne is the QUIVER_HOME layout: all four kinds of file in dir.
func InOne(home, dir string) Paths {
	dir, home = filepath.Clean(dir), filepath.Clean(home)
	return Paths{
		Home: home, ConfigDir: dir, DataDir: dir, StateDir: dir, CacheDir: dir, QuiverHome: dir,
		XDGConfigHome: filepath.Join(home, ".config"),
	}
}

// xdgBase returns $env when it holds an absolute path, else home/def... Empty and relative values are ignored
// (XDG Base Directory Specification).
func xdgBase(getenv func(string) string, env, home string, def ...string) string {
	if v := getenv(env); v != "" && filepath.IsAbs(v) {
		return filepath.Clean(v)
	}
	return filepath.Join(append([]string{home}, def...)...)
}

// Location is one of the four directories, for status output.
type Location struct {
	Kind Kind
	Dir  string
	Env  string // the variable that overrides it (QUIVER_HOME overrides all)
}

// Locations lists the four directories in a fixed order: config, data, state, cache.
func (p Paths) Locations() []Location {
	return []Location{
		{KindConfig, p.ConfigDir, EnvConfigHome},
		{KindData, p.DataDir, EnvDataHome},
		{KindState, p.StateDir, EnvStateHome},
		{KindCache, p.CacheDir, EnvCacheHome},
	}
}

// --- config ---------------------------------------------------------------------------------------------

// ConfigFile is config.toml: server URL, machine ID, preferences. Never tokens.
func (p Paths) ConfigFile() string { return filepath.Join(p.ConfigDir, "config.toml") }

// --- data -----------------------------------------------------------------------------------------------

// Skills is the skill store; each skill is a real directory Skills()/<id>. Agent tools symlink to it.
func (p Paths) Skills() string { return filepath.Join(p.DataDir, "skills") }

// SkillDir is the store directory of one skill.
func (p Paths) SkillDir(id string) string { return filepath.Join(p.Skills(), id) }

// Rendered holds rendered instructions (e.g. opencode.md).
func (p Paths) Rendered() string { return filepath.Join(p.DataDir, "rendered") }

// Secrets holds secret files (directory 700, files 600) for tools that need file references (phase 4).
func (p Paths) Secrets() string { return filepath.Join(p.DataDir, "secrets") }

// Work holds working copies for `quiver skill edit`. They can hold unpublished edits, so they're data, not
// cache.
func (p Paths) Work() string { return filepath.Join(p.DataDir, "work") }

// --- state ----------------------------------------------------------------------------------------------

// StateFile is state.json: everything quiver wrote.
func (p Paths) StateFile() string { return filepath.Join(p.StateDir, "state.json") }

// Manifest is the last fetched manifest, used offline.
func (p Paths) Manifest() string { return filepath.Join(p.StateDir, "manifest.json") }

// Lock is the lock file that serialises commands that change the machine.
func (p Paths) Lock() string { return filepath.Join(p.StateDir, "sync.lock") }

// Backups holds one directory per sync with the files quiver replaced or removed.
func (p Paths) Backups() string { return filepath.Join(p.StateDir, "backups") }

// Keyring is the file fallback for the keychain (QUIVER_KEYCHAIN=file, or platforms without one): one file
// per account, 600, in a 700 directory. It's machine-specific, so it lives in state, never in config.
func (p Paths) Keyring() string { return filepath.Join(p.StateDir, "keyring") }

// Logs holds CLI and agent logs.
func (p Paths) Logs() string { return filepath.Join(p.StateDir, "logs") }

// --- cache ----------------------------------------------------------------------------------------------

// BlobStore is the content-addressed blob cache.
func (p Paths) BlobStore() string { return filepath.Join(p.CacheDir, "store") }

// MarkerFile is the marker quiver writes into a QUIVER_HOME it owns. Only a QUIVER_HOME that is empty or holds
// this marker (a regular file) is used; the XDG directories always end in /quiver and need none.
const MarkerFile = ".quiver-home"

// markerContent is the marker's content: a format version and a one-line explanation.
const markerContent = "quiver-home 1: quiver owns this directory (QUIVER_HOME) and may change or delete anything in it.\n"

// ErrNotQuiverHome means QUIVER_HOME points at an existing directory quiver didn't make.
var ErrNotQuiverHome = errors.New("QUIVER_HOME is a directory quiver didn't make")

// validMarker reports whether data is a marker quiver wrote: the current content, any version of the
// "quiver-home N:" line, or a prefix of the current content (a concurrent run is still writing it, or a crash
// interrupted the write; quiver created it with O_EXCL in an empty directory either way).
func validMarker(data string) bool {
	if strings.HasPrefix(markerContent, data) {
		return true
	}
	var v int
	_, err := fmt.Sscanf(data, "quiver-home %d:", &v)
	return err == nil && v > 0
}

// claimQuiverHome makes sure dir is a QUIVER_HOME quiver owns, before anything else is created in it: it
// creates dir (700) if missing, writes the marker into an empty dir, accepts a dir holding a valid marker, and
// refuses anything else (a directory with other files, a marker that's a symlink or not quiver's). The marker
// is created with O_EXCL, so concurrent runs agree: one writes it, the others find it.
func claimQuiverHome(dir string) error {
	if err := ensureDir(dir, 0o700); err != nil {
		return err
	}
	marker := filepath.Join(dir, MarkerFile)
	refuse := func(why string) error {
		return fmt.Errorf("%w: %s %s. Set QUIVER_HOME to a new or empty directory, or unset it to use the XDG "+
			"directories", ErrNotQuiverHome, dir, why)
	}
	for attempt := 0; ; attempt++ {
		switch fi, err := os.Lstat(marker); {
		case err == nil:
			if !fi.Mode().IsRegular() {
				return refuse("has a " + MarkerFile + " that isn't a regular file")
			}
			data, err := os.ReadFile(marker) // #nosec G304 -- quiver's marker
			if err != nil {
				return err
			}
			if !validMarker(string(data)) {
				return refuse("has a " + MarkerFile + " quiver didn't write")
			}
			return nil
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		if len(entries) > 0 {
			if attempt < 2 && slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == MarkerFile }) {
				continue // another run wrote the marker after our Lstat: check it
			}
			return refuse("isn't empty and has no " + MarkerFile + " marker, so quiver didn't make it")
		}
		err = fsx.CreateExclusive(marker, []byte(markerContent), 0o600)
		if err == nil {
			return nil
		}
		if !errors.Is(err, fs.ErrExist) || attempt >= 2 {
			return err
		}
		// Another run created it between our checks: look at what's there now.
	}
}

// Ensure creates the layout with the right permissions. It's safe to run repeatedly. The XDG base
// directories themselves (~/.config, ~/.local/share, …) are created 700 if missing, as the XDG spec asks,
// and never changed when they exist. With QUIVER_HOME, claimQuiverHome runs first: an existing directory is
// used only when it's empty or holds quiver's marker.
func (p Paths) Ensure() error {
	if p.QuiverHome != "" {
		if err := claimQuiverHome(p.QuiverHome); err != nil {
			return err
		}
	}
	dirs := []struct {
		path string
		mode os.FileMode
	}{
		{p.ConfigDir, 0o700},
		{p.DataDir, 0o755},
		{p.Skills(), 0o755},
		{p.Rendered(), 0o755},
		{p.Secrets(), 0o700},
		{p.Work(), 0o755},
		{p.StateDir, 0o700},
		{p.Backups(), 0o700},
		{p.Logs(), 0o700},
		{p.CacheDir, 0o755},
		{p.BlobStore(), 0o755},
	}
	for _, d := range dirs {
		if err := ensureDir(d.path, d.mode); err != nil {
			return err
		}
	}
	// Directories that hold private material are tightened even if they existed with looser permissions:
	// state (state.json, backups of the user's files, the keyring) and secrets. With QUIVER_HOME the state
	// directory is that whole directory.
	for _, d := range []string{p.StateDir, p.Backups(), p.Logs(), p.Secrets()} {
		if err := fsx.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// ensureDir creates dir with mode, and any missing parents 700 (the XDG base directories must be 700 when
// created; quiver's own parents never need to be wider). Something other than a directory at dir is an
// error. A symlink to a directory counts as a directory (e.g. ~/.config/quiver linked into a dotfiles repo).
func ensureDir(dir string, mode os.FileMode) error {
	if fi, err := os.Stat(dir); err == nil {
		if !fi.IsDir() {
			return notDir(dir)
		}
		return nil
	}
	if parent := filepath.Dir(dir); parent != dir {
		if err := fsx.MkdirAll(parent, 0o700); err != nil {
			return err
		}
	}
	if err := fsx.Mkdir(dir, mode); errors.Is(err, fs.ErrExist) {
		// Lost a race, or a dangling symlink or another kind of file is there.
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return notDir(dir)
		}
		return nil
	} else if err != nil {
		return err
	}
	// Mkdir applies the umask; set the mode explicitly.
	return fsx.Chmod(dir, mode)
}

func notDir(dir string) error {
	return fmt.Errorf("%s exists but isn't a directory; quiver needs a directory there (move the file away)", dir)
}
