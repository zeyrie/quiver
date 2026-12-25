package paths

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
		{p.Work(), "/h/u/.local/share/quiver/work"},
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

// realTemp is a temp dir with its symlinks resolved (on macOS t.TempDir is under /var, a link to /private/var).
func realTemp(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func mkdir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func symlink(t *testing.T, target, link string) string {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}

// The home check compares real directories, not path text: a symlink to HOME, a case variant on a
// case-insensitive file system, /var vs /private/var and a link to a directory containing HOME are refused.
func TestResolveRefusesHomeByRealDirectory(t *testing.T) {
	root := realTemp(t)
	home := mkdir(t, filepath.Join(root, "Home"))
	refuse := func(name string, m map[string]string) {
		t.Helper()
		m["HOME"] = home
		if p, err := Resolve(env(m)); err == nil {
			t.Errorf("%s: accepted %v → %+v", name, m, p)
		}
	}
	refuse("symlink to HOME", map[string]string{"QUIVER_HOME": symlink(t, home, filepath.Join(root, "link-to-home"))})
	refuse("symlink to HOME's parent", map[string]string{"QUIVER_HOME": symlink(t, root, filepath.Join(root, "link-to-root"))})
	refuse("symlink inside the path", map[string]string{"QUIVER_HOME": filepath.Join(root, "link-to-root", "Home")})
	if fi, err := os.Stat(filepath.Join(root, "HOME")); err == nil && fi.IsDir() {
		refuse("case variant", map[string]string{"QUIVER_HOME": filepath.Join(root, "HOME")})
		refuse("case variant of the parent", map[string]string{"QUIVER_HOME": strings.ToUpper(root)})
	} else {
		t.Log("temp file system is case-sensitive; case variants not tested")
	}
	// The unresolved temp path (e.g. /var/… vs /private/var/…) of the home itself.
	if raw := t.TempDir(); raw != realTemp(t) {
		rawHome := mkdir(t, filepath.Join(raw, "h"))
		if r, _ := filepath.EvalSymlinks(rawHome); r != rawHome {
			if _, err := Resolve(env(map[string]string{"HOME": r, "QUIVER_HOME": rawHome})); err == nil {
				t.Error("accepted QUIVER_HOME spelled through /var while HOME is /private/var")
			}
		}
	}
	// An XDG directory that resolves to the home: HOME named quiver, XDG_DATA_HOME a link to its parent.
	qhome := mkdir(t, filepath.Join(root, "x", "quiver"))
	link := symlink(t, filepath.Join(root, "x"), filepath.Join(root, "link-to-x"))
	_, err := Resolve(env(map[string]string{"HOME": qhome, "XDG_DATA_HOME": link}))
	if err == nil || !strings.Contains(err.Error(), "XDG_DATA_HOME") {
		t.Errorf("XDG_DATA_HOME resolving to HOME: %v", err)
	}
	// A directory of its own (even through a symlink) is fine.
	own := mkdir(t, filepath.Join(root, "own"))
	if _, err := Resolve(env(map[string]string{"HOME": home, "QUIVER_HOME": symlink(t, own, filepath.Join(root, "link-to-own"))})); err != nil {
		t.Errorf("refused a symlink to a directory of its own: %v", err)
	}
}

func TestQuiverHomeErrorSuggestsUnsetOrNewDir(t *testing.T) {
	_, err := Resolve(env(map[string]string{"HOME": "/h/u", "QUIVER_HOME": "/h"}))
	if err == nil || !strings.Contains(err.Error(), "unset QUIVER_HOME") || !strings.Contains(err.Error(), "/h/u/quiver-test") ||
		strings.Contains(err.Error(), ".local/share") {
		t.Fatalf("error: %v", err)
	}
}

// dirState describes a directory tree: every entry's path, mode and (for files) content, links' targets.
func dirState(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s %v", p, fi.Mode())
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			l, _ := os.Readlink(p)
			fmt.Fprintf(&b, " -> %s", l)
		case fi.Mode().IsRegular():
			data, _ := os.ReadFile(p) // #nosec G304 -- test file
			fmt.Fprintf(&b, " %q", data)
		}
		b.WriteString("\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		mkdir(t, filepath.Dir(path))
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil { // #nosec G306 -- test file
			t.Fatal(err)
		}
	}
}

// A QUIVER_HOME that isn't empty and has no marker is refused and left exactly as it was: lookalike names
// (the review's repro a) and a user's own state.json (repro b) included.
func TestEnsureRefusesDirectoriesQuiverDidntMake(t *testing.T) {
	cases := map[string]map[string]string{
		"lookalike names (config.toml, secrets/)": {"config.toml": "mine = true\n", "secrets/mine": "s3cret\n"},
		"someone's state.json plus another file":  {"state.json": `{"x":1}`, "notes.txt": "hi\n"},
		"only a state.json":                       {"state.json": `{"x":1}`},
		"someone else's files":                    {"notes.txt": "hi\n", "Photos/a.jpg": "jpg"},
		"a marker quiver didn't write":            {MarkerFile: "not quiver's\n"},
		// The review's repros: a partial or empty marker proves nothing.
		"empty marker and another file":      {MarkerFile: "", "notes.txt": "hi\n"},
		"partial marker and secrets/":        {MarkerFile: "q", "secrets/mine": "s3cret\n"},
		"marker cut short and secrets/":      {MarkerFile: "quiver-home 1: quiver ow", "secrets/mine": "s3cret\n"},
		"lone empty marker":                  {MarkerFile: ""},
		"marker without its newline":         {MarkerFile: strings.TrimSuffix(markerContent, "\n")},
		"marker with version 0":              {MarkerFile: "quiver-home 0: x\n"},
		"marker with a second line":          {MarkerFile: markerContent + "more\n"},
		"marker too large":                   {MarkerFile: "quiver-home 1: " + strings.Repeat("x", 5000) + "\n"},
		"only a temp marker and a user file": {markerTmpPrefix + "abc": markerContent, "notes.txt": "hi\n"},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			qh := mkdir(t, filepath.Join(root, "qh"))
			writeFiles(t, qh, files)
			if err := os.Chmod(qh, 0o755); err != nil {
				t.Fatal(err)
			}
			before := dirState(t, qh)
			err := InOne(root, qh).Ensure()
			if !errors.Is(err, ErrNotQuiverHome) || !strings.Contains(err.Error(), "new or empty directory") {
				t.Fatalf("Ensure = %v, want ErrNotQuiverHome", err)
			}
			if _, hasMarker := files[MarkerFile]; hasMarker && !strings.Contains(err.Error(),
				"the .quiver-home marker is incomplete or not quiver's; if quiver made this directory, delete the marker or the directory") {
				t.Errorf("error doesn't explain the marker: %v", err)
			}
			if after := dirState(t, qh); after != before {
				t.Fatalf("the directory changed:\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

func TestEnsureWritesMarkerAndAcceptsIt(t *testing.T) {
	for _, existing := range []bool{false, true} {
		root := t.TempDir()
		qh := filepath.Join(root, "qh")
		if existing {
			mkdir(t, qh) // empty
		}
		if err := InOne(root, qh).Ensure(); err != nil {
			t.Fatalf("existing=%v: %v", existing, err)
		}
		marker := filepath.Join(qh, MarkerFile)
		fi, err := os.Lstat(marker)
		if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
			t.Fatalf("existing=%v: marker %v %v, want a 600 file", existing, fi, err)
		}
		if data, _ := os.ReadFile(marker); string(data) != markerContent || !strings.HasPrefix(string(data), "quiver-home 1:") {
			t.Fatalf("marker content %q", data)
		}
		if got := mode(t, qh); got != 0o700 {
			t.Fatalf("existing=%v: QUIVER_HOME mode %v, want 700", existing, got)
		}
		// Later runs (quiver's layout, no state.json yet, plus files of its own) are accepted by the marker.
		writeFiles(t, qh, map[string]string{"config.toml": "x", "anything-quiver-adds-later": "y"})
		if err := InOne(root, qh).Ensure(); err != nil {
			t.Fatalf("existing=%v: second Ensure: %v", existing, err)
		}
	}
	// Another format version's complete line is quiver's.
	root := t.TempDir()
	qh := mkdir(t, filepath.Join(root, "qh"))
	writeFiles(t, qh, map[string]string{MarkerFile: "quiver-home 2: newer\n", "state.json": "{}"})
	if err := InOne(root, qh).Ensure(); err != nil {
		t.Errorf("version 2 marker refused: %v", err)
	}
}

// A leftover marker temp file (a crash while claiming) doesn't make the directory non-empty; the claim
// succeeds and removes it. Temp files that aren't regular files are left alone.
func TestEnsureIgnoresAndRemovesStaleMarkerTemps(t *testing.T) {
	root := t.TempDir()
	qh := mkdir(t, filepath.Join(root, "qh"))
	stale := filepath.Join(qh, markerTmpPrefix+"leftover")
	writeFiles(t, qh, map[string]string{markerTmpPrefix + "leftover": "quiver-ho"})
	if err := InOne(root, qh).Ensure(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale temp file left: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(qh, MarkerFile)); string(data) != markerContent {
		t.Fatalf("marker %q", data)
	}
	// Later: a stale temp file next to a valid marker is removed too; a directory with that name isn't touched.
	writeFiles(t, qh, map[string]string{markerTmpPrefix + "again": "x"})
	mkdir(t, filepath.Join(qh, markerTmpPrefix+"dir"))
	if err := InOne(root, qh).Ensure(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(qh, markerTmpPrefix+"again")); !os.IsNotExist(err) {
		t.Fatal("stale temp file next to the marker left")
	}
	if _, err := os.Lstat(filepath.Join(qh, markerTmpPrefix+"dir")); err != nil {
		t.Fatal("removed a directory named like a temp file")
	}
}

func TestEnsureRefusesSymlinkMarker(t *testing.T) {
	root := t.TempDir()
	elsewhere := filepath.Join(root, "elsewhere")
	writeFiles(t, root, map[string]string{"elsewhere": markerContent})
	qh := mkdir(t, filepath.Join(root, "qh"))
	symlink(t, elsewhere, filepath.Join(qh, MarkerFile))
	before := dirState(t, qh)
	if err := InOne(root, qh).Ensure(); !errors.Is(err, ErrNotQuiverHome) || !strings.Contains(err.Error(), "isn't a regular file") {
		t.Fatalf("Ensure = %v", err)
	}
	if after := dirState(t, qh); after != before {
		t.Fatalf("the directory changed:\n%s\n%s", before, after)
	}
	// A dangling symlink as the marker too.
	qh2 := mkdir(t, filepath.Join(root, "qh2"))
	symlink(t, filepath.Join(root, "missing"), filepath.Join(qh2, MarkerFile))
	if err := InOne(root, qh2).Ensure(); !errors.Is(err, ErrNotQuiverHome) {
		t.Fatalf("dangling marker link: %v", err)
	}
}

func TestEnsureConcurrentClaims(t *testing.T) {
	for range 20 {
		root := t.TempDir()
		qh := mkdir(t, filepath.Join(root, "qh"))
		const n = 4
		errs := make(chan error, n)
		var start sync.WaitGroup
		start.Add(1)
		for range n {
			go func() {
				start.Wait()
				errs <- InOne(root, qh).Ensure()
			}()
		}
		// A watcher reads the marker the whole time: whenever it exists, it's complete.
		done := make(chan struct{})
		seen := make(chan string, 1)
		go func() {
			defer close(seen)
			for {
				select {
				case <-done:
					return
				default:
				}
				if data, err := os.ReadFile(filepath.Join(qh, MarkerFile)); err == nil && string(data) != markerContent {
					seen <- string(data)
					return
				}
			}
		}()
		start.Done()
		for range n {
			if err := <-errs; err != nil {
				t.Fatalf("concurrent Ensure: %v", err)
			}
		}
		close(done)
		if bad, ok := <-seen; ok {
			t.Fatalf("saw an incomplete marker during the claims: %q", bad)
		}
		entries, err := os.ReadDir(qh)
		if err != nil {
			t.Fatal(err)
		}
		markers := 0
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), MarkerFile) {
				markers++ // the marker, or a temp file left behind (there must be none)
			}
		}
		if markers != 1 {
			t.Fatalf("%d marker files: %v", markers, entries)
		}
		if data, _ := os.ReadFile(filepath.Join(qh, MarkerFile)); string(data) != markerContent {
			t.Fatalf("marker content %q", data)
		}
	}
}

// The XDG directories need no marker: they always end in /quiver.
func TestXDGDirsHaveNoMarker(t *testing.T) {
	root := t.TempDir()
	p, err := Resolve(env(map[string]string{"HOME": root}))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	for _, l := range p.Locations() {
		if _, err := os.Lstat(filepath.Join(l.Dir, MarkerFile)); !os.IsNotExist(err) {
			t.Errorf("marker in %s", l.Dir)
		}
	}
}

func TestSymlinkedDirErrorNamesTheLink(t *testing.T) {
	root := realTemp(t)
	qhome := mkdir(t, filepath.Join(root, "x", "quiver"))
	link := symlink(t, filepath.Join(root, "x"), filepath.Join(root, "link-to-x"))
	_, err := Resolve(env(map[string]string{"HOME": qhome, "XDG_CONFIG_HOME": link}))
	if err == nil || !strings.Contains(err.Error(), "check XDG_CONFIG_HOME or where the directory links to") {
		t.Fatalf("error: %v", err)
	}
	_, err = Resolve(env(map[string]string{"HOME": qhome, "QUIVER_HOME": filepath.Join(link, "quiver")}))
	if err == nil || !strings.Contains(err.Error(), "check QUIVER_HOME or where the directory links to") {
		t.Fatalf("QUIVER_HOME error: %v", err)
	}
	// Not a link: no such hint.
	_, err = Resolve(env(map[string]string{"HOME": qhome, "XDG_CONFIG_HOME": filepath.Join(root, "x")}))
	if err == nil || strings.Contains(err.Error(), "links to") {
		t.Fatalf("plain dir error: %v", err)
	}
}

func TestEnsureRefusesFileWhereDirectoryGoes(t *testing.T) {
	root := t.TempDir()
	p, err := Resolve(env(map[string]string{"HOME": root}))
	if err != nil {
		t.Fatal(err)
	}
	mkdir(t, filepath.Dir(p.ConfigDir))
	if err := os.WriteFile(p.ConfigDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.Ensure(); err == nil || !strings.Contains(err.Error(), "isn't a directory") {
		t.Fatalf("Ensure with a file at %s: %v", p.ConfigDir, err)
	}
	// The same through ensureDir's race path (Mkdir says it exists): a dangling symlink.
	dangling := symlink(t, filepath.Join(root, "missing"), filepath.Join(root, "dangling"))
	if err := ensureDir(dangling, 0o755); err == nil || !strings.Contains(err.Error(), "isn't a directory") {
		t.Fatalf("ensureDir on a dangling symlink: %v", err)
	}
	// A symlink to a directory (a dotfiles repo) is fine.
	target := mkdir(t, filepath.Join(root, "dotfiles", "quiver"))
	if err := ensureDir(symlink(t, target, filepath.Join(root, "linked")), 0o700); err != nil {
		t.Fatalf("symlink to a directory: %v", err)
	}
}

func TestIgnored(t *testing.T) {
	w := Ignored(env(map[string]string{
		"HOME": "/h/u", "XDG_CONFIG_HOME": "~/.config", "XDG_DATA_HOME": "rel", "XDG_STATE_HOME": "", "XDG_CACHE_HOME": "/abs",
	}))
	if len(w) != 2 || !strings.Contains(w[0], `XDG_CONFIG_HOME="~/.config"`) || !strings.Contains(w[1], `XDG_DATA_HOME="rel"`) {
		t.Fatalf("warnings: %q", w)
	}
	// With QUIVER_HOME only XDG_CONFIG_HOME matters (agent tools' config).
	w = Ignored(env(map[string]string{"HOME": "/h/u", "QUIVER_HOME": "/q", "XDG_CONFIG_HOME": "rel", "XDG_DATA_HOME": "rel"}))
	if len(w) != 1 || !strings.Contains(w[0], "XDG_CONFIG_HOME") {
		t.Fatalf("warnings with QUIVER_HOME: %q", w)
	}
	if w := Ignored(env(map[string]string{"HOME": "/h/u"})); len(w) != 0 {
		t.Fatalf("warnings without XDG: %q", w)
	}
}

func TestXDGConfigHome(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"HOME": "/h/u"}, "/h/u/.config"},
		{map[string]string{"HOME": "/h/u", "XDG_CONFIG_HOME": "/dots/cfg/"}, "/dots/cfg"},
		{map[string]string{"HOME": "/h/u", "XDG_CONFIG_HOME": "~/cfg"}, "/h/u/.config"},
		// QUIVER_HOME moves quiver's files only, not where agent tools keep config.
		{map[string]string{"HOME": "/h/u", "QUIVER_HOME": "/q", "XDG_CONFIG_HOME": "/dots/cfg"}, "/dots/cfg"},
		{map[string]string{"HOME": "/h/u", "QUIVER_HOME": "/q"}, "/h/u/.config"},
	} {
		p, err := Resolve(env(c.env))
		if err != nil || p.XDGConfigHome != c.want {
			t.Errorf("%v: XDGConfigHome = %q (%v), want %q", c.env, p.XDGConfigHome, err, c.want)
		}
	}
}
