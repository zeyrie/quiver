// Package clienttest gives CLI tests a sandbox: a temp HOME and QUIVER_HOME, and a guard that fails the test if
// anything is written to the developer's real home directory (AGENTS.md: never touch this Mac's real agent
// config while developing).
package clienttest

import (
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/paths"
)

// realHomes are the developer's home directories, captured before any test changes HOME: $HOME and the
// account's home from the user database (they differ when HOME was already overridden).
var realHomes = func() []string {
	var out []string
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		out = append(out, h)
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" && (len(out) == 0 || u.HomeDir != out[0]) {
		out = append(out, u.HomeDir)
	}
	return out
}()

var armOnce sync.Once

// Sandbox is a temp home for one test.
type Sandbox struct {
	Root  string // temp root; HOME and QUIVER_HOME are inside it
	Paths paths.Paths
	Env   map[string]string
}

// Getenv looks up the sandbox's environment (HOME, QUIVER_HOME).
func (s *Sandbox) Getenv(k string) string { return s.Env[k] }

// New creates a sandbox, points HOME and QUIVER_HOME at it for the test (t.Setenv, so the test can't be
// parallel), arms the write guard for the real home and checks at cleanup that the real ~/.quiver is unchanged.
func New(t testing.TB) *Sandbox {
	t.Helper()
	root := t.TempDir()
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	home := filepath.Join(root, "home")
	qh := filepath.Join(home, ".quiver")
	if err := os.MkdirAll(home, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, h := range realHomes {
		if fsx.Within(h, root) {
			fsx.Allow(root)
		}
	}
	armOnce.Do(func() {
		for _, h := range realHomes {
			fsx.Deny(h)
		}
	})
	if s, ok := t.(interface{ Setenv(k, v string) }); ok {
		s.Setenv("HOME", home)
		s.Setenv("QUIVER_HOME", qh)
		s.Setenv("QUIVER_KEYCHAIN", "file")
	}
	before := snapshots()
	t.Cleanup(func() {
		// The skill store is read-only; make it removable for t.TempDir's cleanup (which runs after this).
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o700) // #nosec G302 G122 -- test temp dir
			}
			return nil
		})
	})
	t.Cleanup(func() {
		if after := snapshots(); after != before {
			t.Errorf("the real ~/.quiver changed during the test:\nbefore: %s\nafter:  %s", before, after)
		}
	})
	return &Sandbox{
		Root:  root,
		Paths: paths.Paths{Home: home, QuiverHome: qh},
		Env:   map[string]string{"HOME": home, "QUIVER_HOME": qh},
	}
}

// snapshots describes the real ~/.quiver of every real home.
func snapshots() string {
	var parts []string
	for _, h := range realHomes {
		parts = append(parts, snapshot(filepath.Join(h, ".quiver")))
	}
	return strings.Join(parts, "|")
}

// snapshot describes a directory tree by names, sizes and modification times.
func snapshot(dir string) string {
	var parts []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		parts = append(parts, fmt.Sprintf("%s:%d:%d", p, info.Size(), info.ModTime().UnixNano()))
		return nil
	})
	if err != nil || len(parts) == 0 {
		return "absent"
	}
	sort.Strings(parts)
	return strings.Join(parts, ";")
}

// WriteFile writes a file in the sandbox, creating parent directories (a test convenience).
func (s *Sandbox) WriteFile(t testing.TB, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil { // #nosec G306 -- test file
		t.Fatal(err)
	}
}

// ReadFile reads a file in the sandbox, failing the test if it's missing.
func (s *Sandbox) ReadFile(t testing.TB, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) // #nosec G304 -- test file
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
