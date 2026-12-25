// Package paths resolves where the CLI keeps its files (docs/05-cli-and-sync.md, "Files on the machine";
// ADR-016). It is the only place these paths are built: every other package asks Paths for a named path.
//
// Quiver's files follow the XDG base directories, on macOS too:
//
//	config  $XDG_CONFIG_HOME/quiver  (default ~/.config/quiver)       config.toml
//	data    $XDG_DATA_HOME/quiver    (default ~/.local/share/quiver)  skills/, rendered/, secrets/
//	state   $XDG_STATE_HOME/quiver   (default ~/.local/state/quiver)  state.json, manifest.json, sync.lock, backups/, keyring/, logs/
//	cache   $XDG_CACHE_HOME/quiver   (default ~/.cache/quiver)        store/, work/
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
	"os"
	"path/filepath"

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
	DataDir   string // skills/, rendered/, secrets/
	StateDir  string // state.json, manifest.json, sync.lock, backups/, keyring/, logs/
	CacheDir  string // store/, work/: safe to delete

	// QuiverHome is the QUIVER_HOME directory when that override is in effect (then all four directories are
	// this one), and "" otherwise.
	QuiverHome string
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
			ConfigDir: xdg(getenv, EnvConfigHome, home, ".config"),
			DataDir:   xdg(getenv, EnvDataHome, home, ".local", "share"),
			StateDir:  xdg(getenv, EnvStateHome, home, ".local", "state"),
			CacheDir:  xdg(getenv, EnvCacheHome, home, ".cache"),
		}
	}
	for _, l := range p.Locations() {
		if fsx.Within(l.Dir, home) {
			// Quiver treats its directories as its own (it removes and rebuilds parts of them), so none of them
			// can be the home directory or contain it.
			if p.QuiverHome != "" {
				return Paths{}, fmt.Errorf("QUIVER_HOME (%s) can't be your home directory or contain it; use a directory of its own such as %s",
					l.Dir, filepath.Join(home, ".local", "share", app))
			}
			return Paths{}, fmt.Errorf("quiver's %s directory (%s) can't be your home directory or contain it; check %s",
				l.Kind, l.Dir, l.Env)
		}
	}
	return p, nil
}

// InOne is the QUIVER_HOME layout: all four kinds of file in dir.
func InOne(home, dir string) Paths {
	dir = filepath.Clean(dir)
	return Paths{Home: filepath.Clean(home), ConfigDir: dir, DataDir: dir, StateDir: dir, CacheDir: dir, QuiverHome: dir}
}

// xdg returns $env/quiver when env holds an absolute path, else home/def.../quiver. Empty and relative values
// are ignored (XDG Base Directory Specification).
func xdg(getenv func(string) string, env, home string, def ...string) string {
	if v := getenv(env); v != "" && filepath.IsAbs(v) {
		return filepath.Join(filepath.Clean(v), app)
	}
	return filepath.Join(append(append([]string{home}, def...), app)...)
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

// Work holds working copies for `quiver skill edit`.
func (p Paths) Work() string { return filepath.Join(p.CacheDir, "work") }

// Ensure creates the layout with the right permissions. It's safe to run repeatedly. The XDG base
// directories themselves (~/.config, ~/.local/share, …) are created 700 if missing, as the XDG spec asks,
// and never changed when they exist.
func (p Paths) Ensure() error {
	dirs := []struct {
		path string
		mode os.FileMode
	}{
		{p.ConfigDir, 0o700},
		{p.DataDir, 0o755},
		{p.Skills(), 0o755},
		{p.Rendered(), 0o755},
		{p.Secrets(), 0o700},
		{p.StateDir, 0o700},
		{p.Backups(), 0o700},
		{p.Logs(), 0o700},
		{p.CacheDir, 0o755},
		{p.BlobStore(), 0o755},
		{p.Work(), 0o755},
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
// created; quiver's own parents never need to be wider).
func ensureDir(dir string, mode os.FileMode) error {
	if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
		return nil
	}
	if parent := filepath.Dir(dir); parent != dir {
		if err := fsx.MkdirAll(parent, 0o700); err != nil {
			return err
		}
	}
	if err := fsx.Mkdir(dir, mode); errors.Is(err, os.ErrExist) {
		return nil
	} else if err != nil {
		return err
	}
	// Mkdir applies the umask; set the mode explicitly.
	return fsx.Chmod(dir, mode)
}
