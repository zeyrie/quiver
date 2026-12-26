package opencode_test

// QVR-32: the `instructions` entry quiver added stays quiver's after the rendered file's path changes
// (QUIVER_HOME or XDG_DATA_HOME), because state.json records the exact entry: the next sync replaces it, and
// unenroll removes it. A user's entry that only looks like quiver's is never touched.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zeyrie/gokit/clock"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/blobcache"
	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/keychain"
	"github.com/zeyrie/quiver/internal/client/machine"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/paths"
	"github.com/zeyrie/quiver/internal/client/targets"
	"github.com/zeyrie/quiver/internal/client/targets/opencode"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit/targettest"
)

// relocate changes quiver's environment variables (QUIVER_HOME, XDG_DATA_HOME…) the way a user would between two
// runs, and points the harness (paths, engine, blob cache) at the new layout. The engine is new, as in a new process.
func relocate(t *testing.T, h *targettest.Harness, vars map[string]string) {
	t.Helper()
	for k, v := range vars {
		t.Setenv(k, v)
		h.SB.Env[k] = v
	}
	p, err := paths.Resolve(h.SB.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	clk := h.E.Clock
	h.SB.Paths, h.E, h.Blobs = p, apply.New(p), blobcache.New(p.BlobStore())
	h.E.Clock = clk
}

func renderedFile(h *targettest.Harness) string {
	return filepath.Join(h.SB.Paths.Rendered(), "opencode.md")
}

func openCodeConfig(h *targettest.Harness) string {
	return filepath.Join(targetkit.For(h.SB.Paths).OpenCodeConfigDir(), "opencode.json")
}

// configEntries returns the instructions config edit recorded in state.json.
func configEntries(t *testing.T, h *targettest.Harness) []string {
	t.Helper()
	for _, it := range h.State().Items {
		if it.Target == opencode.Name && it.KeyPath == opencode.InstructionsKey {
			return it.Entries
		}
	}
	t.Fatal("the instructions config edit isn't recorded in state.json")
	return nil
}

// userConfig is a config with the user's own entries, two of which only look like quiver's: the default
// rendered path written with ~, and a rendered file in a data directory quiver never used.
func userConfig(h *targettest.Harness) string {
	return `// my config
{
  // keep this comment
  "theme": "dark", // trailing
  "instructions": [
    "~/my-rules.md", // mine
    "~/.local/share/quiver/rendered/opencode.md", // looks like quiver's
    "` + filepath.Join(h.SB.Root, "never-used", "quiver", "rendered", "opencode.md") + `",
  ],
}
`
}

func lookAlikes(h *targettest.Harness) []string {
	return []string{`"~/my-rules.md", // mine`, `"~/.local/share/quiver/rendered/opencode.md", // looks like quiver's`,
		filepath.Join(h.SB.Root, "never-used", "quiver", "rendered", "opencode.md")}
}

func setupSynced(t *testing.T, layout clienttest.Layout) *targettest.Harness {
	t.Helper()
	h := targettest.NewLayout(t, layout)
	h.Install("opencode")
	h.Targets(manifest.TargetOpenCode)
	h.SetInstructions(manifest.TargetOpenCode, "Be kind.\n")
	h.Rev()
	h.SB.WriteFile(t, openCodeConfig(h), userConfig(h))
	h.Sync()
	if got := configEntries(t, h); !slices.Equal(got, []string{renderedFile(h)}) {
		t.Fatalf("recorded entries %q, want the rendered file %s", got, renderedFile(h))
	}
	return h
}

// XDG_DATA_HOME changes while state.json stays: the stale entry is replaced in place, the old rendered file goes,
// and everything else in the config stays byte for byte.
func TestStaleEntryReplacedAfterDataDirChanges(t *testing.T) {
	h := setupSynced(t, clienttest.LayoutXDG)
	cfg := openCodeConfig(h)
	oldRendered := renderedFile(h)
	before := h.SB.ReadFile(t, cfg)

	relocate(t, h, map[string]string{paths.EnvDataHome: filepath.Join(h.SB.Root, "xdg", "data2")})
	newRendered := renderedFile(h)
	if newRendered == oldRendered {
		t.Fatal("the rendered path didn't change")
	}

	// diff and doctor see the stale entry as quiver's: the config edit is an update, and its preview swaps the
	// entries without touching anything else.
	p := h.Plan()
	c := targettest.Find(p, cfg, opencode.InstructionsKey)
	if c == nil || c.Action != apply.ActionUpdate {
		t.Fatalf("config edit after the move: %+v", c)
	}
	_, after, err := h.E.Preview(*c)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(before, oldRendered, newRendered, 1)
	if string(after) != want {
		t.Fatalf("diff preview:\n%s\nwant:\n%s", after, want)
	}
	if r := targettest.Find(p, oldRendered, ""); r == nil || r.Action != apply.ActionRemove {
		t.Fatalf("old rendered file: %+v", r)
	}

	oldContent := h.SB.ReadFile(t, oldRendered)
	res := h.Sync()
	if got := h.SB.ReadFile(t, cfg); got != want {
		t.Fatalf("config after the move:\n%s\nwant:\n%s", got, want)
	}
	// Removed like any file quiver wrote: backed up first.
	if res.BackupDir == "" || h.SB.ReadFile(t, filepath.Join(res.BackupDir, "root"+oldRendered)) != oldContent {
		t.Fatalf("old rendered file not backed up in %q", res.BackupDir)
	}
	for _, s := range lookAlikes(h) {
		if !strings.Contains(want, s) {
			t.Fatalf("test setup: %q not in the config", s)
		}
	}
	if _, err := os.Stat(oldRendered); !os.IsNotExist(err) {
		t.Fatalf("old rendered file left: %v", err)
	}
	if !strings.Contains(h.SB.ReadFile(t, newRendered), "Be kind.") {
		t.Fatal("new rendered file not written")
	}
	if got := configEntries(t, h); !slices.Equal(got, []string{newRendered}) {
		t.Fatalf("recorded entries %q, want %s", got, newRendered)
	}
	if p := h.Plan(); p.Pending() {
		t.Fatalf("plan after the move not clean: %v", targettest.Actions(p))
	}
}

// QUIVER_HOME moves with its contents (state.json included): the entry recorded under the old directory is
// replaced, the moved rendered file's old path is forgotten.
func TestStaleEntryReplacedAfterQuiverHomeMoves(t *testing.T) {
	h := setupSynced(t, clienttest.LayoutQuiverHome)
	cfg := openCodeConfig(h)
	oldHome, oldRendered := h.SB.Env[paths.EnvQuiverHome], renderedFile(h)
	before := h.SB.ReadFile(t, cfg)

	newHome := filepath.Join(h.SB.Root, "moved-quiver-home")
	if err := os.Rename(oldHome, newHome); err != nil {
		t.Fatal(err)
	}
	relocate(t, h, map[string]string{paths.EnvQuiverHome: newHome})
	if got := configEntries(t, h); !slices.Equal(got, []string{oldRendered}) {
		t.Fatalf("moved state.json records %q", got)
	}
	h.Sync()
	want := strings.Replace(before, oldRendered, renderedFile(h), 1)
	if got := h.SB.ReadFile(t, cfg); got != want {
		t.Fatalf("config after QUIVER_HOME moved:\n%s\nwant:\n%s", got, want)
	}
	if got := configEntries(t, h); !slices.Equal(got, []string{renderedFile(h)}) {
		t.Fatalf("recorded entries %q", got)
	}
	if p := h.Plan(); p.Pending() {
		t.Fatalf("plan after the move not clean: %v", targettest.Actions(p))
	}
}

// stripEntries rewrites state.json as a CLI from before QVR-32 wrote it: no "entries" on any item.
func stripEntries(t *testing.T, h *targettest.Harness) {
	t.Helper()
	path := h.SB.Paths.StateFile()
	var raw map[string]any
	if err := json.Unmarshal([]byte(h.SB.ReadFile(t, path)), &raw); err != nil {
		t.Fatal(err)
	}
	stripped := 0
	for _, it := range raw["items"].([]any) {
		m := it.(map[string]any)
		if _, ok := m["entries"]; ok {
			delete(m, "entries")
			stripped++
		}
	}
	if stripped == 0 {
		t.Fatal("state.json had no entries to strip")
	}
	b, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOldStateWithoutEntries(t *testing.T) {
	t.Run("the current entry is still quiver's and gets recorded", func(t *testing.T) {
		h := setupSynced(t, clienttest.LayoutDefault)
		cfg := openCodeConfig(h)
		before := h.SB.ReadFile(t, cfg)
		stripEntries(t, h)

		p := h.Plan()
		if c := targettest.Find(p, cfg, opencode.InstructionsKey); c == nil || c.Action != apply.ActionRecord {
			t.Fatalf("config edit with old state: %+v", c)
		}
		h.Apply(p, apply.Options{})
		if got := h.SB.ReadFile(t, cfg); got != before {
			t.Fatalf("recording changed the config:\n%s", got)
		}
		if got := configEntries(t, h); !slices.Equal(got, []string{renderedFile(h)}) {
			t.Fatalf("recorded entries %q", got)
		}
		if p := h.Plan(); p.Pending() {
			t.Fatalf("plan not clean: %v", targettest.Actions(p))
		}
	})

	t.Run("a path that moved before the upgrade isn't known, nothing fails", func(t *testing.T) {
		h := setupSynced(t, clienttest.LayoutXDG)
		cfg := openCodeConfig(h)
		oldRendered := renderedFile(h)
		stripEntries(t, h)
		relocate(t, h, map[string]string{paths.EnvDataHome: filepath.Join(h.SB.Root, "xdg", "data2")})

		h.Sync() // fails the test on any item error
		got := h.SB.ReadFile(t, cfg)
		// Without a recorded entry the old one can't be told from a user's: it stays, the new one is added.
		if !strings.Contains(got, `"`+oldRendered+`"`) || !strings.Contains(got, `"`+renderedFile(h)+`"`) {
			t.Fatalf("config:\n%s", got)
		}
		// The old rendered file is recorded as quiver's own file, so it's removed rather than failing every sync.
		if _, err := os.Stat(oldRendered); !os.IsNotExist(err) {
			t.Fatalf("old rendered file left: %v", err)
		}
		if p := h.Plan(); p.Pending() {
			t.Fatalf("plan not clean: %v", targettest.Actions(p))
		}
	})
}

// Unenroll after the data directory changed (no sync since): the recorded stale entry goes, the user's entries
// (look-alikes included) and comments stay.
func TestUnenrollRemovesRecordedStaleEntry(t *testing.T) {
	h := setupSynced(t, clienttest.LayoutXDG)
	cfg := openCodeConfig(h)
	oldRendered := renderedFile(h)
	relocate(t, h, map[string]string{paths.EnvDataHome: filepath.Join(h.SB.Root, "xdg", "data2")})

	d := &machine.Deps{Paths: h.SB.Paths, Keychain: keychain.NewMemory(), Targets: targets.All(), Clock: clock.System{},
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound }}
	out, err := d.Unenroll(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if out.Removed == nil || len(out.Removed.Errors()) > 0 {
		t.Fatalf("unenroll: %+v", out.Removed)
	}
	got := h.SB.ReadFile(t, cfg)
	if strings.Contains(got, oldRendered) {
		t.Fatalf("stale entry left after unenroll:\n%s", got)
	}
	for _, s := range append(lookAlikes(h), "// my config", "// keep this comment", `"theme": "dark", // trailing`) {
		if !strings.Contains(got, s) {
			t.Errorf("user's %q lost:\n%s", s, got)
		}
	}
	if _, err := os.Stat(oldRendered); !os.IsNotExist(err) {
		t.Fatalf("old rendered file left: %v", err)
	}
	if n := len(h.State().Items); n != 0 {
		t.Fatalf("state.json still records %d items", n)
	}
}

// addRecordedFile records target writing a file at path (as a stale or tampered state.json could), and writes it.
func addRecordedFile(t *testing.T, h *targettest.Harness, path, content string) {
	t.Helper()
	h.SB.WriteFile(t, path, content)
	st := h.State()
	st.Items = append(st.Items, apply.StateItem{Target: opencode.Name, Kind: apply.KindFile, Path: path, Hash: "sha256:00", Mode: 0o644})
	if err := st.Save(h.SB.Paths.StateFile(), false); err != nil {
		t.Fatal(err)
	}
}

// Only the exact old rendered file becomes writable, never the rest of its directory or a file merely named
// opencode.md: other files recorded there are left alone (planned as errors, not removed).
func TestStaleRootIsOnlyTheRenderedFile(t *testing.T) {
	h := setupSynced(t, clienttest.LayoutXDG)
	oldRendered := renderedFile(h)
	other := filepath.Join(filepath.Dir(oldRendered), "other.txt")
	notRendered := filepath.Join(h.SB.Root, "victim", "opencode.md")
	addRecordedFile(t, h, other, "someone else's\n")
	addRecordedFile(t, h, notRendered, "someone else's\n")
	relocate(t, h, map[string]string{paths.EnvDataHome: filepath.Join(h.SB.Root, "xdg", "data2")})

	p := h.Plan()
	for _, path := range []string{other, notRendered} {
		c := targettest.Find(p, path, "")
		if c == nil || c.Action != apply.ActionError || !strings.Contains(c.Err.Error(), "is outside the paths this target may write") {
			t.Fatalf("%s: %+v", path, c)
		}
	}
	if c := targettest.Find(p, oldRendered, ""); c == nil || c.Action != apply.ActionRemove {
		t.Fatalf("old rendered file: %+v", c)
	}
	h.Apply(p, apply.Options{})
	for _, path := range []string{other, notRendered} {
		if got := h.SB.ReadFile(t, path); got != "someone else's\n" {
			t.Fatalf("%s changed: %q", path, got)
		}
	}
	if _, err := os.Stat(oldRendered); !os.IsNotExist(err) {
		t.Fatalf("old rendered file left: %v", err)
	}
}

// An old rendered directory that is itself a symlink isn't a root: the file behind it is left alone.
func TestStaleRenderedFileBehindSymlinkLeftAlone(t *testing.T) {
	h := setupSynced(t, clienttest.LayoutXDG)
	oldRendered := renderedFile(h)
	oldDir := filepath.Dir(oldRendered)
	elsewhere := filepath.Join(h.SB.Root, "elsewhere", "rendered")
	if err := os.MkdirAll(filepath.Dir(elsewhere), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(oldDir, elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, oldDir); err != nil {
		t.Fatal(err)
	}
	relocate(t, h, map[string]string{paths.EnvDataHome: filepath.Join(h.SB.Root, "xdg", "data2")})

	p := h.Plan()
	if c := targettest.Find(p, oldRendered, ""); c == nil || c.Action != apply.ActionError {
		t.Fatalf("old rendered file behind a symlink: %+v", c)
	}
	h.Apply(p, apply.Options{})
	if !strings.Contains(h.SB.ReadFile(t, filepath.Join(elsewhere, "opencode.md")), "Be kind.") {
		t.Fatal("the file behind the symlink was touched")
	}
	// The config entry is still replaced.
	if got := h.SB.ReadFile(t, openCodeConfig(h)); strings.Contains(got, oldRendered) || !strings.Contains(got, renderedFile(h)) {
		t.Fatalf("config:\n%s", got)
	}
}

// A symlink above the old rendered directory (macOS's /var → /private/var, a linked ~/.local/share) is trusted like
// quiver's other roots: the old file is removed, backed up, on the first sync.
func TestStaleRenderedFileUnderSymlinkedAncestorRemoved(t *testing.T) {
	h := setupSynced(t, clienttest.LayoutXDG)
	oldRendered := renderedFile(h)
	oldContent := h.SB.ReadFile(t, oldRendered)
	dataDir := h.SB.Env[paths.EnvDataHome]
	realData := filepath.Join(h.SB.Root, "real-data")
	if err := os.Rename(dataDir, realData); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realData, dataDir); err != nil {
		t.Fatal(err)
	}
	relocate(t, h, map[string]string{paths.EnvDataHome: filepath.Join(h.SB.Root, "xdg", "data2")})

	res := h.Sync() // fails the test on any item error
	if _, err := os.Lstat(filepath.Join(realData, "quiver", "rendered", "opencode.md")); !os.IsNotExist(err) {
		t.Fatalf("old rendered file left behind the symlinked data dir: %v", err)
	}
	if res.BackupDir == "" || h.SB.ReadFile(t, filepath.Join(res.BackupDir, "root"+oldRendered)) != oldContent {
		t.Fatalf("old rendered file not backed up in %q", res.BackupDir)
	}
	if got := h.SB.ReadFile(t, openCodeConfig(h)); strings.Contains(got, oldRendered) || !strings.Contains(got, renderedFile(h)) {
		t.Fatalf("config:\n%s", got)
	}
	if p := h.Plan(); p.Pending() {
		t.Fatalf("plan not clean: %v", targettest.Actions(p))
	}
}

// A symlink where the old rendered file was is let go of, never deleted (nor what it points to).
func TestStaleRenderedSymlinkForgotten(t *testing.T) {
	h := setupSynced(t, clienttest.LayoutXDG)
	oldRendered := renderedFile(h)
	target := filepath.Join(h.SB.Root, "someone-elses.md")
	h.SB.WriteFile(t, target, "theirs\n")
	if err := os.Remove(oldRendered); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, oldRendered); err != nil {
		t.Fatal(err)
	}
	relocate(t, h, map[string]string{paths.EnvDataHome: filepath.Join(h.SB.Root, "xdg", "data2")})

	p := h.Plan()
	if c := targettest.Find(p, oldRendered, ""); c == nil || c.Action != apply.ActionForget {
		t.Fatalf("symlink at the old rendered path: %+v", c)
	}
	h.Apply(p, apply.Options{})
	if l, err := os.Readlink(oldRendered); err != nil || l != target {
		t.Fatalf("symlink touched: %q %v", l, err)
	}
	if got := h.SB.ReadFile(t, target); got != "theirs\n" {
		t.Fatalf("link target changed: %q", got)
	}
}
