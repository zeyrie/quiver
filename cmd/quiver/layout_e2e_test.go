package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// layoutProfile publishes a profile for the real targets (a skill and instructions) and installs OpenCode
// and Claude Code in the fake home, with a user's file that sync adopts (so a backup is made).
func (c *cli) layoutProfile() {
	c.t.Helper()
	c.allTargets = true
	c.sb.WriteFile(c.t, c.openCodeConfig(), "{\n  \"theme\": \"dark\"\n}\n")
	c.sb.WriteFile(c.t, c.home(".claude/rules/quiver.md"), "# a file the user had here before quiver\n")
	tree := c.srv.AddTree(map[string]string{"SKILL.md": "---\nname: demo\ndescription: d\n---\nBody\n"})
	c.srv.SetManifest(manifest.Manifest{
		Revision: 1,
		Profile:  "personal",
		Targets:  []string{manifest.TargetOpenCode, manifest.TargetClaudeCode},
		Skills:   []manifest.Skill{{ID: "demo", Origin: "own", Version: 1, Tree: tree}},
		Instructions: map[string][]string{
			manifest.TargetOpenCode:   {c.srv.AddBlob([]byte("Be kind.\n"))},
			manifest.TargetClaudeCode: {c.srv.AddBlob([]byte("Be kind.\n"))},
		},
	})
}

// openCodeConfig is OpenCode's global config file for the sandbox's layout ($XDG_CONFIG_HOME/opencode when
// the layout sets XDG_CONFIG_HOME, else ~/.config/opencode).
func (c *cli) openCodeConfig() string {
	return filepath.Join(targetkit.For(c.sb.Paths).OpenCodeConfigDir(), "opencode.json")
}

// mustExist fails unless every path exists (files, dirs or links; links aren't followed).
func mustExist(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("missing %s: %v", p, err)
		}
	}
}

// nonEmptyDir fails unless dir has at least one entry.
func nonEmptyDir(t *testing.T, dir string) {
	t.Helper()
	if entries, err := os.ReadDir(dir); err != nil || len(entries) == 0 {
		t.Errorf("%s is empty or missing (%v)", dir, err)
	}
}

// syncAndCheck enrolls, syncs (adopting the user's file, so a backup is made) and checks where every kind of
// file landed, given the four expected directories.
func syncAndCheck(t *testing.T, c *cli, config, data, state, cache string) {
	t.Helper()
	c.layoutProfile()
	c.srv.ApproveAfterPolls = 1
	out := c.mustRun("enroll", c.srv.URL, "--label", "test")
	if !strings.Contains(out, "Wrote the server URL and machine ID to ") || !strings.Contains(out, "config.toml") {
		t.Errorf("enroll doesn't say where config was written:\n%s", out)
	}
	out = c.mustRun("sync", "--yes", "--adopt")
	if !strings.Contains(out, "Reported revision 1") || !strings.Contains(out, "Backed up") {
		t.Fatalf("sync:\n%s", out)
	}

	// config
	mustExist(t, filepath.Join(config, "config.toml"))
	// data: the skill store the agent tools link to, and the rendered instructions
	store := filepath.Join(data, "skills", "demo")
	mustExist(t, filepath.Join(store, "SKILL.md"), filepath.Join(data, "rendered", "opencode.md"))
	if link, err := os.Readlink(c.home(".claude/skills/demo")); err != nil || link != store {
		t.Errorf("claude skill link → %q (%v), want %s", link, err, store)
	}
	if got := c.sb.ReadFile(t, c.home(".claude/skills/demo/SKILL.md")); !strings.Contains(got, "name: demo") {
		t.Errorf("SKILL.md through the link: %q", got)
	}
	if oc := c.sb.ReadFile(t, c.openCodeConfig()); !strings.Contains(oc, filepath.Join(data, "rendered", "opencode.md")) {
		t.Errorf("opencode.json doesn't point at the data dir:\n%s", oc)
	}
	// state: state.json, the cached manifest, the lock and the backup of the adopted file
	mustExist(t, filepath.Join(state, "state.json"), filepath.Join(state, "manifest.json"), filepath.Join(state, "sync.lock"))
	nonEmptyDir(t, filepath.Join(state, "backups"))
	// cache: the blob store
	nonEmptyDir(t, filepath.Join(cache, "store"))
	for _, private := range []string{state, filepath.Join(state, "backups"), filepath.Join(data, "secrets")} {
		if fi, err := os.Stat(private); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: mode %v (%v), want 700", private, fi.Mode().Perm(), err)
		}
	}

	// A second sync is clean: nothing depends on the directories being one.
	if out := c.mustRun("sync", "--yes"); !strings.Contains(out, "Nothing to change") {
		t.Errorf("second sync:\n%s", out)
	}

	// status prints the four locations.
	var st struct {
		Locations  map[string]string `json:"locations"`
		QuiverHome string            `json:"quiver_home"`
	}
	if err := json.Unmarshal([]byte(c.mustRun("status", "--json")), &st); err != nil {
		t.Fatal(err)
	}
	if st.Locations["config"] != config || st.Locations["data"] != data || st.Locations["state"] != state || st.Locations["cache"] != cache {
		t.Errorf("status --json locations: %v", st.Locations)
	}
	if want := c.sb.Paths.QuiverHome; st.QuiverHome != want {
		t.Errorf("status --json quiver_home = %q, want %q", st.QuiverHome, want)
	}

	// unenroll removes everything quiver wrote for the agent tools; the backups stay.
	c.mustRun("unenroll", "--yes")
	if _, err := os.Lstat(store); !os.IsNotExist(err) {
		t.Errorf("skill store left after unenroll")
	}
	if _, err := os.Lstat(filepath.Join(config, "config.toml")); !os.IsNotExist(err) {
		t.Errorf("config.toml left after unenroll")
	}
	nonEmptyDir(t, filepath.Join(state, "backups"))
}

// TestDefaultLocations runs the CLI the way a real machine does: no QUIVER_HOME and no XDG variables, only
// HOME (the sandbox's). The CLI reads the process environment, and the outer environment had XDG variables
// pointing elsewhere: nothing may land there.
func TestDefaultLocations(t *testing.T) {
	outer := t.TempDir()
	for _, k := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "QUIVER_HOME"} {
		t.Setenv(k, filepath.Join(outer, k))
	}
	c := newCLILayout(t, clienttest.LayoutDefault)
	c.getenv = os.Getenv
	for _, k := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "QUIVER_HOME"} {
		if _, ok := os.LookupEnv(k); ok {
			t.Fatalf("%s is set inside the sandbox", k)
		}
	}
	home := c.sb.Paths.Home
	syncAndCheck(t, c,
		filepath.Join(home, ".config", "quiver"), filepath.Join(home, ".local", "share", "quiver"),
		filepath.Join(home, ".local", "state", "quiver"), filepath.Join(home, ".cache", "quiver"))

	out := c.mustRun("status")
	for _, want := range []string{"Files:", "config ~/.config/quiver", "data   ~/.local/share/quiver", "state  ~/.local/state/quiver", "cache  ~/.cache/quiver"} {
		if !strings.Contains(out, want) {
			t.Errorf("status is missing %q:\n%s", want, out)
		}
	}
	if entries, err := os.ReadDir(outer); err != nil || len(entries) != 0 {
		t.Fatalf("files landed in the outer XDG directories: %v %v", entries, err)
	}
}

// TestQuiverHomeLocations: QUIVER_HOME puts all four kinds in one directory, with the single-folder layout.
func TestQuiverHomeLocations(t *testing.T) {
	c := newCLILayout(t, clienttest.LayoutQuiverHome)
	qh := c.sb.Paths.QuiverHome
	syncAndCheck(t, c, qh, qh, qh, qh)
	if out := c.mustRun("status"); !strings.Contains(out, "Files:    all in "+qh+" (QUIVER_HOME)") {
		t.Errorf("status doesn't say QUIVER_HOME is in effect:\n%s", out)
	}
	for _, d := range []string{".config/quiver", ".local/share/quiver", ".local/state/quiver", ".cache/quiver"} {
		if _, err := os.Lstat(c.home(d)); !os.IsNotExist(err) {
			t.Errorf("%s created although QUIVER_HOME is set", d)
		}
	}
}

// TestXDGLocations: the four XDG variables point at four separate directories outside HOME. Backups, the
// lock, the store links and atomic writes work across them, and OpenCode's config follows XDG_CONFIG_HOME.
// It runs once more with the file keychain (QUIVER_KEYCHAIN=file), which keeps its files in state/keyring.
func TestXDGLocations(t *testing.T) {
	for _, fileKeychain := range []bool{false, true} {
		name := map[bool]string{false: "memory-keychain", true: "file-keychain"}[fileKeychain]
		t.Run(name, func(t *testing.T) {
			c := newCLILayout(t, clienttest.LayoutXDG)
			c.getenv = os.Getenv
			c.fileKeychain = fileKeychain
			p := c.sb.Paths
			for _, l := range p.Locations() {
				if fsx.Within(p.Home, l.Dir) {
					t.Fatalf("%s directory %s is under HOME; this test needs it outside", l.Kind, l.Dir)
				}
			}
			if fsx.Within(p.Home, c.openCodeConfig()) {
				t.Fatalf("OpenCode config %s is under HOME; XDG_CONFIG_HOME should move it", c.openCodeConfig())
			}
			syncAndCheck(t, c, p.ConfigDir, p.DataDir, p.StateDir, p.CacheDir)
			for _, d := range []string{".config/quiver", ".config/opencode", ".local/share/quiver", ".local/state/quiver", ".cache/quiver"} {
				if _, err := os.Lstat(c.home(d)); !os.IsNotExist(err) {
					t.Errorf("~/%s created although XDG variables are set", d)
				}
			}
		})
	}
}

// TestFileKeychainInState: with QUIVER_KEYCHAIN=file the machine key and token are files in
// <state>/keyring: the directory 700, every file 600, and the token never appears in output.
func TestFileKeychainInState(t *testing.T) {
	c := newCLILayout(t, clienttest.LayoutXDG)
	c.getenv = os.Getenv
	c.fileKeychain = true
	c.profile(1, "Be kind.\n")
	c.srv.ApproveAfterPolls = 1
	out := c.mustRun("enroll", c.srv.URL, "--label", "test")
	keyring := c.sb.Paths.Keyring()
	if !fsx.Within(c.sb.Paths.StateDir, keyring) {
		t.Fatalf("keyring %s isn't in the state dir %s", keyring, c.sb.Paths.StateDir)
	}
	if !strings.Contains(out, "a file readable only by you in "+keyring) {
		t.Errorf("enroll doesn't name the keyring:\n%s", out)
	}
	fi, err := os.Stat(keyring)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("keyring dir: %v %v, want 700", fi, err)
	}
	entries, err := os.ReadDir(keyring)
	if err != nil || len(entries) < 2 {
		t.Fatalf("keyring entries: %v %v, want the machine key and token", entries, err)
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			t.Errorf("keyring file %s: %v %v, want a 600 file", e.Name(), info.Mode(), err)
		}
	}
	c.mustRun("sync", "--yes")
	if strings.Contains(c.outputs.String(), c.srv.Token) {
		t.Fatal("the machine token appeared in the CLI's output")
	}
	for _, d := range []string{c.sb.Paths.ConfigDir, c.sb.Paths.DataDir, c.sb.Paths.CacheDir} {
		if _, err := os.Stat(filepath.Join(d, "keyring")); !os.IsNotExist(err) {
			t.Errorf("keyring created in %s", d)
		}
	}
}

// TestIgnoredXDGWarning: an XDG variable that isn't absolute (relative, or ~ the shell didn't expand) is
// ignored with one warning on stderr per run, and never in --json output.
func TestIgnoredXDGWarning(t *testing.T) {
	c := newCLI(t)
	t.Setenv("XDG_DATA_HOME", "~/.local/share")
	t.Setenv("XDG_STATE_HOME", "relative/state")
	c.getenv = os.Getenv

	out, errOut, code := c.run("status")
	if code != 0 {
		t.Fatalf("status exited %d: %s", code, errOut)
	}
	for _, v := range []string{"XDG_DATA_HOME", "XDG_STATE_HOME"} {
		if n := strings.Count(errOut, "Warning: ignoring "+v+"="); n != 1 {
			t.Errorf("%s warned %d times on stderr, want once:\n%s", v, n, errOut)
		}
	}
	if strings.Contains(out, "ignoring") {
		t.Errorf("warning on stdout:\n%s", out)
	}
	if !strings.Contains(out, "data   ~/.local/share/quiver") || !strings.Contains(out, "state  ~/.local/state/quiver") {
		t.Errorf("the defaults weren't used:\n%s", out)
	}

	out, errOut, code = c.run("status", "--json")
	if code != 0 || strings.Contains(out, "ignoring") || strings.Contains(errOut, "ignoring") {
		t.Fatalf("--json: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("--json output isn't JSON: %v\n%s", err, out)
	}
}
