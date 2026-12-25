// Package clienttest gives CLI tests a sandbox: a temp HOME with quiver's directories inside the sandbox
// (cleared XDG variables, an optional QUIVER_HOME or explicit XDG directories), and a guard that fails the
// test if anything is written to the developer's real home or real quiver directories (AGENTS.md: never
// touch this Mac's real agent config while developing).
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

// layoutVars are the variables that decide where quiver's files go besides HOME. The sandbox sets or clears
// every one of them, so nothing from the outer environment can point quiver outside the sandbox.
var layoutVars = []string{
	paths.EnvQuiverHome, paths.EnvConfigHome, paths.EnvDataHome, paths.EnvStateHome, paths.EnvCacheHome,
}

// realEnv is the developer's environment for the layout variables, captured before any test changes it.
var realEnv = func() map[string]string {
	m := map[string]string{}
	for _, k := range layoutVars {
		m[k] = os.Getenv(k)
	}
	return m
}()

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

// guarded are the real directories the write guard denies, and watched the real quiver directories whose
// contents are compared before and after every sandboxed test.
var (
	guarded = protectedDirs(realHomes, realEnv)
	watched = watchedDirs(realHomes, realEnv)
)

// protectedDirs are the directories no test may write under: every real home, the real QUIVER_HOME,
// <base>/quiver for every real absolute XDG base directory (which may be outside the home), and the real
// $XDG_CONFIG_HOME/opencode, where the OpenCode adapter writes when XDG_CONFIG_HOME is set.
func protectedDirs(homes []string, env map[string]string) []string {
	out := append([]string(nil), homes...)
	if qh := env[paths.EnvQuiverHome]; filepath.IsAbs(qh) {
		out = append(out, filepath.Clean(qh))
	}
	if ch := env[paths.EnvConfigHome]; filepath.IsAbs(ch) {
		out = append(out, filepath.Join(filepath.Clean(ch), "opencode"))
	}
	for _, k := range []string{paths.EnvConfigHome, paths.EnvDataHome, paths.EnvStateHome, paths.EnvCacheHome} {
		if v := env[k]; filepath.IsAbs(v) {
			out = append(out, filepath.Join(filepath.Clean(v), "quiver"))
		}
	}
	return dedupe(out)
}

// watchedDirs are the real quiver directories: for every real home, the four XDG defaults (and the legacy
// ~/.quiver, which no code writes any more); the directories the real environment resolves to (XDG values
// or QUIVER_HOME); and <base>/quiver for every real absolute XDG value.
func watchedDirs(homes []string, env map[string]string) []string {
	var out []string
	for _, h := range homes {
		out = append(out, filepath.Join(h, ".quiver"))
		if p, err := paths.Resolve(mapEnv(map[string]string{paths.EnvHome: h})); err == nil {
			for _, l := range p.Locations() {
				out = append(out, l.Dir)
			}
		}
		withReal := map[string]string{paths.EnvHome: h}
		for k, v := range env {
			withReal[k] = v
		}
		if p, err := paths.Resolve(mapEnv(withReal)); err == nil {
			for _, l := range p.Locations() {
				out = append(out, l.Dir)
			}
		}
	}
	// The real $XDG_CONFIG_HOME/opencode is only write-protected, not compared: OpenCode itself may change it
	// while the tests run. Everything else protected is watched.
	realOpenCode := ""
	if ch := env[paths.EnvConfigHome]; filepath.IsAbs(ch) {
		realOpenCode = filepath.Join(filepath.Clean(ch), "opencode")
	}
	for _, d := range protectedDirs(nil, env) {
		if d != realOpenCode {
			out = append(out, d)
		}
	}
	return dedupe(out)
}

func mapEnv(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

var armOnce sync.Once

// Layout says where the sandbox puts quiver's own directories.
type Layout int

// Layouts.
const (
	// LayoutDefault clears QUIVER_HOME and every XDG_*_HOME, so quiver uses the XDG defaults under the fake
	// HOME (~/.config/quiver, ~/.local/share/quiver, ~/.local/state/quiver, ~/.cache/quiver): what a real
	// machine does.
	LayoutDefault Layout = iota
	// LayoutQuiverHome sets QUIVER_HOME to one directory in the sandbox (outside the fake HOME) and clears the
	// XDG variables.
	LayoutQuiverHome
	// LayoutXDG sets the four XDG_*_HOME variables to separate directories in the sandbox, outside the fake
	// HOME, and clears QUIVER_HOME.
	LayoutXDG
)

// Sandbox is a temp home for one test.
type Sandbox struct {
	Root   string // temp root; HOME and quiver's directories are inside it
	Layout Layout
	Paths  paths.Paths
	Env    map[string]string // HOME, QUIVER_KEYCHAIN and the layout variables ("" = unset)
}

// Getenv looks up the sandbox's environment (HOME, QUIVER_HOME, XDG_*_HOME, QUIVER_KEYCHAIN).
func (s *Sandbox) Getenv(k string) string { return s.Env[k] }

// New creates a sandbox with the default layout (see LayoutDefault).
func New(t testing.TB) *Sandbox {
	t.Helper()
	return NewLayout(t, LayoutDefault)
}

// NewLayout creates a sandbox, points HOME and quiver's directories at it for the test (t.Setenv, so the test
// can't be parallel; variables the layout doesn't use are unset), arms the write guard for the real home and
// real quiver directories, and checks at cleanup that the real quiver directories are unchanged.
func NewLayout(t testing.TB, layout Layout) *Sandbox {
	t.Helper()
	root := t.TempDir()
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o750); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{paths.EnvHome: home, "QUIVER_KEYCHAIN": "file"}
	for _, k := range layoutVars {
		env[k] = ""
	}
	switch layout {
	case LayoutDefault:
	case LayoutQuiverHome:
		env[paths.EnvQuiverHome] = filepath.Join(root, "quiver-home")
	case LayoutXDG:
		env[paths.EnvConfigHome] = filepath.Join(root, "xdg", "config")
		env[paths.EnvDataHome] = filepath.Join(root, "xdg", "data")
		env[paths.EnvStateHome] = filepath.Join(root, "xdg", "state")
		env[paths.EnvCacheHome] = filepath.Join(root, "xdg", "cache")
	default:
		t.Fatalf("unknown sandbox layout %d", layout)
	}
	p, err := paths.Resolve(mapEnv(env))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range p.Locations() {
		if !fsx.Within(root, l.Dir) {
			t.Fatalf("sandbox: quiver's %s directory %s is outside the sandbox %s", l.Kind, l.Dir, root)
		}
	}

	// The temp dir may live under a protected directory (TMPDIR inside the home); exempt this sandbox only.
	for _, d := range guarded {
		if fsx.Within(d, root) {
			fsx.Allow(root)
		}
	}
	armOnce.Do(func() {
		for _, d := range guarded {
			fsx.Deny(d)
		}
	})
	if s, ok := t.(interface{ Setenv(k, v string) }); ok {
		for k, v := range env {
			s.Setenv(k, v) // registers the restore of the outer value at cleanup
			if v == "" {
				_ = os.Unsetenv(k) // unset, not just empty, like a machine without the variable
			}
		}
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
			t.Errorf("the real quiver directories changed during the test:\nbefore: %s\nafter:  %s", before, after)
		}
	})
	return &Sandbox{Root: root, Layout: layout, Paths: p, Env: env}
}

// snapshots describes the real quiver directories.
func snapshots() string {
	var parts []string
	for _, d := range watched {
		parts = append(parts, d+"="+snapshot(d))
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
