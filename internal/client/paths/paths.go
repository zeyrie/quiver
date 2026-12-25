// Package paths resolves where the CLI keeps its files. Everything comes from two environment variables:
// HOME (where agent tools keep their config) and QUIVER_HOME (quiver's own directory, default $HOME/.quiver).
// Tests and development runs point both at temp directories (see AGENTS.md).
package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/zeyrie/quiver/internal/client/fsx"
)

// Paths is the resolved layout (docs/05-cli-and-sync.md, "Files on the machine").
type Paths struct {
	Home       string // the user's home directory; agent tool paths resolve from here
	QuiverHome string // ~/.quiver
}

// Resolve reads HOME and QUIVER_HOME from getenv (os.Getenv in production).
func Resolve(getenv func(string) string) (Paths, error) {
	home := getenv("HOME")
	if home == "" {
		return Paths{}, errors.New("HOME is not set")
	}
	if !filepath.IsAbs(home) {
		return Paths{}, errors.New("HOME must be an absolute path")
	}
	qh := getenv("QUIVER_HOME")
	if qh == "" {
		qh = filepath.Join(home, ".quiver")
	}
	if !filepath.IsAbs(qh) {
		return Paths{}, errors.New("QUIVER_HOME must be an absolute path")
	}
	home, qh = filepath.Clean(home), filepath.Clean(qh)
	if fsx.Within(qh, home) {
		// Quiver treats QUIVER_HOME as its own (it removes and rebuilds parts of it), so it can't be the home
		// directory or contain it.
		return Paths{}, fmt.Errorf("QUIVER_HOME (%s) can't be your home directory or contain it; use a directory of its own such as %s",
			qh, filepath.Join(home, ".quiver"))
	}
	return Paths{Home: home, QuiverHome: qh}, nil
}

// Config is config.toml: server URL, machine ID, preferences. Never tokens.
func (p Paths) Config() string { return filepath.Join(p.QuiverHome, "config.toml") }

// State is state.json: everything quiver wrote.
func (p Paths) State() string { return filepath.Join(p.QuiverHome, "state.json") }

// Manifest is the last fetched manifest, used offline.
func (p Paths) Manifest() string { return filepath.Join(p.QuiverHome, "manifest.json") }

// Skills is the skill store; each skill is a real directory Skills()/<id>.
func (p Paths) Skills() string { return filepath.Join(p.QuiverHome, "skills") }

// SkillDir is the store directory of one skill.
func (p Paths) SkillDir(id string) string { return filepath.Join(p.Skills(), id) }

// Work holds working copies for `quiver skill edit`.
func (p Paths) Work() string { return filepath.Join(p.QuiverHome, "work") }

// Secrets holds secret files (directory 700, files 600) for tools that need file references.
func (p Paths) Secrets() string { return filepath.Join(p.QuiverHome, "secrets") }

// Rendered holds rendered instructions.
func (p Paths) Rendered() string { return filepath.Join(p.QuiverHome, "rendered") }

// Backups holds one directory per sync with the files quiver replaced or removed.
func (p Paths) Backups() string { return filepath.Join(p.QuiverHome, "backups") }

// Logs holds CLI and agent logs.
func (p Paths) Logs() string { return filepath.Join(p.QuiverHome, "logs") }

// Store is the content-addressed blob cache.
func (p Paths) Store() string { return filepath.Join(p.QuiverHome, "store") }

// Keyring is the file fallback for the Keychain on platforms without one (directory 700, files 600).
func (p Paths) Keyring() string { return filepath.Join(p.QuiverHome, "keyring") }

// Ensure creates the layout with the right permissions. It's safe to run repeatedly.
func (p Paths) Ensure() error {
	dirs := []struct {
		path string
		mode os.FileMode
	}{
		{p.QuiverHome, 0o755},
		{p.Skills(), 0o755},
		{p.Work(), 0o755},
		{p.Rendered(), 0o755},
		{p.Backups(), 0o700},
		{p.Logs(), 0o700},
		{p.Store(), 0o755},
		{p.Secrets(), 0o700},
	}
	for _, d := range dirs {
		if err := fsx.MkdirAll(d.path, d.mode); err != nil {
			return err
		}
	}
	// Directories that hold secret material are tightened even if they existed with looser permissions.
	return fsx.Chmod(p.Secrets(), 0o700)
}
