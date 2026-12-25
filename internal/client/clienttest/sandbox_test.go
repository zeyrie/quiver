package clienttest

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/paths"
)

// outside sets every layout variable in the "outer" environment to directories in a temp dir outside any
// sandbox, as a developer's shell might, and returns that dir.
func outside(t *testing.T) string {
	t.Helper()
	out := t.TempDir()
	t.Setenv(paths.EnvConfigHome, filepath.Join(out, "config"))
	t.Setenv(paths.EnvDataHome, filepath.Join(out, "data"))
	t.Setenv(paths.EnvStateHome, filepath.Join(out, "state"))
	t.Setenv(paths.EnvCacheHome, filepath.Join(out, "cache"))
	return out
}

func assertEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("something was written outside the sandbox, in %s: %v", dir, entries)
	}
}

// writeEverything creates quiver's layout and writes a file in every directory, resolving paths from the
// process environment exactly as the CLI does.
func writeEverything(t *testing.T) paths.Paths {
	t.Helper()
	p, err := paths.Resolve(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{p.ConfigFile(), p.StateFile(), p.Manifest(), filepath.Join(p.Rendered(), "x.md"), filepath.Join(p.BlobStore(), "b")} {
		if err := fsx.WriteFileAtomic(f, []byte("x"), 0o600, false); err != nil {
			t.Fatal(err)
		}
	}
	unlock, err := fsx.Lock(p.Lock())
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	return p
}

func TestOuterXDGCantLeak(t *testing.T) {
	for _, layout := range []Layout{LayoutDefault, LayoutQuiverHome, LayoutXDG} {
		t.Run(layoutName(layout), func(t *testing.T) {
			out := outside(t)
			t.Setenv(paths.EnvQuiverHome, filepath.Join(out, "qh"))
			sb := NewLayout(t, layout)

			p := writeEverything(t)
			if p != sb.Paths {
				t.Fatalf("the process environment resolves to %+v, the sandbox says %+v", p, sb.Paths)
			}
			for _, l := range p.Locations() {
				if !fsx.Within(sb.Root, l.Dir) {
					t.Errorf("%s directory %s is outside the sandbox", l.Kind, l.Dir)
				}
			}
			assertEmpty(t, out)
		})
	}
}

func layoutName(l Layout) string {
	return map[Layout]string{LayoutDefault: "default", LayoutQuiverHome: "quiver-home", LayoutXDG: "xdg"}[l]
}

func TestLayoutEnvironment(t *testing.T) {
	outside(t)
	t.Setenv(paths.EnvQuiverHome, "/somewhere/else")

	t.Run("default", func(t *testing.T) {
		sb := New(t)
		for _, k := range layoutVars {
			if v, ok := os.LookupEnv(k); ok {
				t.Errorf("%s is still set (%q); the default layout unsets it", k, v)
			}
			if sb.Getenv(k) != "" {
				t.Errorf("sandbox Getenv(%s) = %q", k, sb.Getenv(k))
			}
		}
		home := sb.Paths.Home
		want := [4]string{
			filepath.Join(home, ".config", "quiver"), filepath.Join(home, ".local", "share", "quiver"),
			filepath.Join(home, ".local", "state", "quiver"), filepath.Join(home, ".cache", "quiver"),
		}
		if got := [4]string{sb.Paths.ConfigDir, sb.Paths.DataDir, sb.Paths.StateDir, sb.Paths.CacheDir}; got != want {
			t.Fatalf("dirs = %v, want %v", got, want)
		}
		if os.Getenv("HOME") != home {
			t.Fatal("HOME isn't the sandbox home")
		}
	})
	t.Run("quiver-home", func(t *testing.T) {
		sb := NewLayout(t, LayoutQuiverHome)
		if os.Getenv(paths.EnvQuiverHome) != sb.Paths.QuiverHome || sb.Paths.QuiverHome == "" || fsx.Within(sb.Paths.Home, sb.Paths.QuiverHome) {
			t.Fatalf("QUIVER_HOME = %q, paths %+v", os.Getenv(paths.EnvQuiverHome), sb.Paths)
		}
		if _, ok := os.LookupEnv(paths.EnvDataHome); ok {
			t.Fatal("XDG_DATA_HOME still set")
		}
	})
	t.Run("xdg", func(t *testing.T) {
		sb := NewLayout(t, LayoutXDG)
		if _, ok := os.LookupEnv(paths.EnvQuiverHome); ok {
			t.Fatal("QUIVER_HOME still set")
		}
		for _, l := range sb.Paths.Locations() {
			if fsx.Within(sb.Paths.Home, l.Dir) || !fsx.Within(sb.Root, l.Dir) {
				t.Errorf("%s directory %s should be in the sandbox but outside its home", l.Kind, l.Dir)
			}
			if os.Getenv(l.Env) == "" {
				t.Errorf("%s not set", l.Env)
			}
		}
	})
}

func TestProtectedAndWatchedDirs(t *testing.T) {
	homes := []string{"/Users/dev", "/var/home/dev"}
	env := map[string]string{
		paths.EnvQuiverHome: "/opt/qh",
		paths.EnvConfigHome: "/dots/config",
		paths.EnvDataHome:   "relative/data", // ignored, as quiver ignores it
		paths.EnvStateHome:  "",
		paths.EnvCacheHome:  "/fast/cache",
	}
	prot := protectedDirs(homes, env)
	for _, want := range []string{"/Users/dev", "/var/home/dev", "/opt/qh", "/dots/config/quiver", "/fast/cache/quiver", "/dots/config/opencode"} {
		if !slices.Contains(prot, want) {
			t.Errorf("protected dirs %v miss %s", prot, want)
		}
	}
	for _, d := range prot {
		if !filepath.IsAbs(d) {
			t.Errorf("relative protected dir %q", d)
		}
	}
	watch := watchedDirs(homes, env)
	for _, h := range homes {
		for _, rel := range []string{".quiver", ".config/quiver", ".local/share/quiver", ".local/state/quiver", ".cache/quiver"} {
			if !slices.Contains(watch, filepath.Join(h, rel)) {
				t.Errorf("watched dirs miss %s", filepath.Join(h, rel))
			}
		}
	}
	for _, want := range []string{"/opt/qh", "/dots/config/quiver", "/fast/cache/quiver"} {
		if !slices.Contains(watch, want) {
			t.Errorf("watched dirs %v miss %s", watch, want)
		}
	}

	// The real OpenCode config is write-protected but not compared (OpenCode may change it meanwhile); only
	// that exact directory is left out, not anything else named opencode.
	if slices.Contains(watch, "/dots/config/opencode") {
		t.Error("the real OpenCode config dir is watched")
	}
	if w := watchedDirs(nil, map[string]string{paths.EnvQuiverHome: "/work/opencode", paths.EnvConfigHome: "/dots/config"}); !slices.Contains(w, "/work/opencode") {
		t.Errorf("a QUIVER_HOME named opencode isn't watched: %v", w)
	}

	// Without QUIVER_HOME, the directories the real XDG values resolve to are watched.
	delete(env, paths.EnvQuiverHome)
	watch = watchedDirs(homes, env)
	for _, want := range []string{"/dots/config/quiver", "/Users/dev/.local/share/quiver", "/fast/cache/quiver"} {
		if !slices.Contains(watch, want) {
			t.Errorf("watched dirs %v miss %s", watch, want)
		}
	}
}

// The guard refuses writes into the developer's real quiver directories, wherever the real XDG variables
// point. fsx.Check only decides; nothing is written.
func TestGuardDeniesRealDirs(t *testing.T) {
	New(t) // arms the guard
	if len(guarded) == 0 {
		t.Skip("no real home found")
	}
	var probes []string
	for _, h := range realHomes {
		for _, rel := range []string{".config/quiver", ".local/share/quiver", ".local/state/quiver", ".cache/quiver", ".quiver"} {
			probes = append(probes, filepath.Join(h, rel, "probe"))
		}
	}
	for _, k := range []string{paths.EnvConfigHome, paths.EnvDataHome, paths.EnvStateHome, paths.EnvCacheHome} {
		if v := realEnv[k]; filepath.IsAbs(v) {
			probes = append(probes, filepath.Join(v, "quiver", "probe"))
		}
	}
	if qh := realEnv[paths.EnvQuiverHome]; filepath.IsAbs(qh) {
		probes = append(probes, filepath.Join(qh, "probe"))
	}
	// The real OpenCode config: ~/.config/opencode, and $XDG_CONFIG_HOME/opencode wherever it points.
	for _, h := range realHomes {
		probes = append(probes, filepath.Join(h, ".config", "opencode", "opencode.json"))
	}
	if ch := realEnv[paths.EnvConfigHome]; filepath.IsAbs(ch) {
		probes = append(probes, filepath.Join(ch, "opencode", "opencode.json"))
	}
	for _, p := range probes {
		if err := fsx.Check(p); !errors.Is(err, fsx.ErrDenied) {
			t.Errorf("guard allows a write to %s (err %v)", p, err)
		}
	}
}

// The before/after comparison notices a file appearing in a watched directory.
func TestSnapshotNoticesNewFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "quiver")
	before := snapshot(dir)
	if before != "absent" {
		t.Fatalf("snapshot of a missing dir = %q", before)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if snapshot(dir) == before {
		t.Fatal("snapshot didn't change after a file appeared")
	}
}
