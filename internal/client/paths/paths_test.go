package paths

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func dirs(p Paths) [4]string { return [4]string{p.ConfigDir, p.DataDir, p.StateDir, p.CacheDir} }

func TestResolveDefaults(t *testing.T) {
	p, err := Resolve(env(map[string]string{"HOME": "/h/u/"}))
	if err != nil {
		t.Fatal(err)
	}
	want := [4]string{"/h/u/.config/quiver", "/h/u/.local/share/quiver", "/h/u/.local/state/quiver", "/h/u/.cache/quiver"}
	if dirs(p) != want || p.Home != "/h/u" || p.QuiverHome != "" {
		t.Fatalf("defaults: %+v", p)
	}
}

func TestResolveXDG(t *testing.T) {
	p, err := Resolve(env(map[string]string{
		"HOME": "/h/u", "XDG_CONFIG_HOME": "/x/conf/", "XDG_DATA_HOME": "/x/data", "XDG_STATE_HOME": "/y/state",
		"XDG_CACHE_HOME": "/z/cache",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := [4]string{"/x/conf/quiver", "/x/data/quiver", "/y/state/quiver", "/z/cache/quiver"}
	if dirs(p) != want || p.QuiverHome != "" {
		t.Fatalf("xdg: %+v", p)
	}
}

func TestResolveXDGRelativeOrEmptyIgnored(t *testing.T) {
	p, err := Resolve(env(map[string]string{
		"HOME": "/h/u", "XDG_CONFIG_HOME": "", "XDG_DATA_HOME": "rel/data", "XDG_STATE_HOME": "./state",
		"XDG_CACHE_HOME": "~/.cache",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := [4]string{"/h/u/.config/quiver", "/h/u/.local/share/quiver", "/h/u/.local/state/quiver", "/h/u/.cache/quiver"}
	if dirs(p) != want {
		t.Fatalf("relative XDG values were used: %+v", p)
	}
}

func TestResolveQuiverHomeOverridesXDG(t *testing.T) {
	p, err := Resolve(env(map[string]string{
		"HOME": "/h/u", "QUIVER_HOME": "/data/qv/", "XDG_CONFIG_HOME": "/x/conf", "XDG_DATA_HOME": "/x/data",
		"XDG_STATE_HOME": "/x/state", "XDG_CACHE_HOME": "/x/cache",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if dirs(p) != [4]string{"/data/qv", "/data/qv", "/data/qv", "/data/qv"} || p.QuiverHome != "/data/qv" {
		t.Fatalf("QUIVER_HOME: %+v", p)
	}
	// The relative layout inside QUIVER_HOME is the old single-folder one.
	for _, c := range [][2]string{
		{p.ConfigFile(), "/data/qv/config.toml"}, {p.SkillDir("x"), "/data/qv/skills/x"},
		{p.Rendered(), "/data/qv/rendered"}, {p.Secrets(), "/data/qv/secrets"}, {p.StateFile(), "/data/qv/state.json"},
		{p.Manifest(), "/data/qv/manifest.json"}, {p.Lock(), "/data/qv/sync.lock"}, {p.Backups(), "/data/qv/backups"},
		{p.Keyring(), "/data/qv/keyring"}, {p.Logs(), "/data/qv/logs"}, {p.BlobStore(), "/data/qv/store"},
		{p.Work(), "/data/qv/work"},
	} {
		if c[0] != c[1] {
			t.Errorf("got %s, want %s", c[0], c[1])
		}
	}
}

func TestResolveNamedPaths(t *testing.T) {
	p, err := Resolve(env(map[string]string{"HOME": "/h/u"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{
		{p.ConfigFile(), "/h/u/.config/quiver/config.toml"},
		{p.Skills(), "/h/u/.local/share/quiver/skills"},
		{p.SkillDir("x"), "/h/u/.local/share/quiver/skills/x"},
		{p.Rendered(), "/h/u/.local/share/quiver/rendered"},
		{p.Secrets(), "/h/u/.local/share/quiver/secrets"},
		{p.StateFile(), "/h/u/.local/state/quiver/state.json"},
		{p.Manifest(), "/h/u/.local/state/quiver/manifest.json"},
		{p.Lock(), "/h/u/.local/state/quiver/sync.lock"},
		{p.Backups(), "/h/u/.local/state/quiver/backups"},
		{p.Keyring(), "/h/u/.local/state/quiver/keyring"},
		{p.Logs(), "/h/u/.local/state/quiver/logs"},
		{p.BlobStore(), "/h/u/.cache/quiver/store"},
		{p.Work(), "/h/u/.cache/quiver/work"},
	} {
		if c[0] != c[1] {
			t.Errorf("got %s, want %s", c[0], c[1])
		}
	}
	locs := p.Locations()
	if len(locs) != 4 || locs[0].Kind != KindConfig || locs[1].Kind != KindData || locs[2].Kind != KindState || locs[3].Kind != KindCache {
		t.Fatalf("locations: %+v", locs)
	}
}

func TestResolveErrors(t *testing.T) {
	bad := []map[string]string{
		{},
		{"HOME": "relative"},
		{"HOME": "/h/u", "QUIVER_HOME": "rel"},
		{"HOME": "/h/u", "QUIVER_HOME": "/h/u"},
		{"HOME": "/h/u", "QUIVER_HOME": "/h/u/"},
		{"HOME": "/h/u", "QUIVER_HOME": "/h"},
		{"HOME": "/h/u", "QUIVER_HOME": "/"},
		// An XDG directory that would contain the home (home under .../quiver).
		{"HOME": "/x/quiver/u", "XDG_DATA_HOME": "/x"},
	}
	for _, m := range bad {
		if _, err := Resolve(env(m)); err == nil {
			t.Errorf("accepted %v", m)
		}
	}
	_, err := Resolve(env(map[string]string{"HOME": "/x/quiver/u", "XDG_STATE_HOME": "/x"}))
	if err == nil || !strings.Contains(err.Error(), "XDG_STATE_HOME") {
		t.Errorf("error doesn't name the variable: %v", err)
	}
}

func mode(t *testing.T, dir string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestEnsure(t *testing.T) {
	root := t.TempDir()
	p, err := Resolve(env(map[string]string{"HOME": root}))
	if err != nil {
		t.Fatal(err)
	}
	// Pre-existing private directories with loose permissions are tightened.
	if err := os.MkdirAll(p.Secrets(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.StateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := p.Ensure(); err != nil {
			t.Fatal(err)
		}
	}
	for dir, want := range map[string]os.FileMode{
		p.ConfigDir: 0o700, p.DataDir: 0o755, p.Skills(): 0o755, p.Rendered(): 0o755, p.Secrets(): 0o700,
		p.StateDir: 0o700, p.Backups(): 0o700, p.Logs(): 0o700, p.CacheDir: 0o755, p.BlobStore(): 0o755,
		p.Work(): 0o755,
		// XDG base directories quiver had to create are 700 (XDG spec).
		filepath.Join(root, ".config"): 0o700, filepath.Join(root, ".cache"): 0o700,
	} {
		if got := mode(t, dir); got != want {
			t.Errorf("%s: %v, want %v", dir, got, want)
		}
	}
}

func TestEnsureLeavesExistingBaseDirs(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "xdg-data")
	if err := os.Mkdir(base, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := Resolve(env(map[string]string{"HOME": root, "XDG_DATA_HOME": base}))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	if got := mode(t, base); got != 0o755 {
		t.Fatalf("existing XDG_DATA_HOME changed to %v", got)
	}
}

func TestEnsureQuiverHomeIsPrivate(t *testing.T) {
	root := t.TempDir()
	p := InOne(root, filepath.Join(root, "qh"))
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	// One directory for all four kinds holds state, so it's 700.
	if got := mode(t, p.QuiverHome); got != 0o700 {
		t.Fatalf("QUIVER_HOME mode %v", got)
	}
}
