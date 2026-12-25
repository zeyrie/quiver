// Package targettest drives the real target adapters through the apply engine in a fake home, for the
// adapters' end-to-end tests: manifest → plan → apply, with drift, conflict, removal, adopt, the 32 KiB
// limit and the [targets] override.
package targettest

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/zeyrie/gokit/clock"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/blobcache"
	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/config"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/paths"
	"github.com/zeyrie/quiver/internal/client/targets"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// Harness is one fake machine: a sandbox home, a blob cache and the registry of real adapters.
type Harness struct {
	T     *testing.T
	SB    *clienttest.Sandbox
	Blobs *blobcache.Cache
	E     *apply.Engine
	M     *manifest.Manifest
	// LookPath is what target detection sees on PATH; nil = nothing found (detection by directories only).
	LookPath func(string) (string, error)
	// Config is the [targets] override in config.toml (written by SaveConfig).
	Config config.Targets
	rev    int64
}

// New creates a harness with an empty manifest (revision 1, profile "personal").
func New(t *testing.T) *Harness {
	t.Helper()
	return NewLayout(t, clienttest.LayoutDefault)
}

// NewLayout is New with a sandbox layout (clienttest.LayoutXDG puts quiver's directories and OpenCode's
// config under XDG directories outside the fake home).
func NewLayout(t *testing.T, layout clienttest.Layout) *Harness {
	t.Helper()
	sb := clienttest.NewLayout(t, layout)
	if err := sb.Paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	e := apply.New(sb.Paths)
	e.Clock = clock.NewFake(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	h := &Harness{
		T: t, SB: sb, Blobs: blobcache.New(sb.Paths.BlobStore()), E: e,
		M: &manifest.Manifest{Revision: 1, Profile: "personal"},
	}
	return h
}

// Home is a path under the fake home.
func (h *Harness) Home(rel string) string { return filepath.Join(h.SB.Paths.Home, rel) }

// Rel turns one of quiver's own paths (the harness's sandbox keeps them under the fake home) into a path
// relative to the fake home, for Read, Write, Exists and Link.
func (h *Harness) Rel(abs string) string {
	h.T.Helper()
	rel, err := filepath.Rel(h.SB.Paths.Home, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		h.T.Fatalf("%s is not under the fake home %s", abs, h.SB.Paths.Home)
	}
	return rel
}

// RenderedOpenCode is quiver's rendered instructions file for OpenCode, relative to the fake home.
func (h *Harness) RenderedOpenCode() string {
	return h.Rel(filepath.Join(h.SB.Paths.Rendered(), "opencode.md"))
}

// AddSkill puts a skill tree in the blob cache and adds it to the manifest: files maps relative paths to
// content (paths ending in .sh are executable).
func (h *Harness) AddSkill(id string, files map[string]string, exec ...string) {
	h.T.Helper()
	isExec := map[string]bool{}
	for _, e := range exec {
		isExec[e] = true
	}
	var entries []manifest.TreeEntry
	for p, content := range files {
		bl := blobcache.Sum([]byte(content))
		if err := h.Blobs.Put(bl, []byte(content)); err != nil {
			h.T.Fatal(err)
		}
		mode := "0644"
		if isExec[p] || filepath.Ext(p) == ".sh" {
			mode = "0755"
		}
		entries = append(entries, manifest.TreeEntry{Path: p, Mode: mode, Blob: bl})
	}
	tree, err := json.Marshal(entries)
	if err != nil {
		h.T.Fatal(err)
	}
	th := blobcache.Sum(tree)
	if err := h.Blobs.Put(th, tree); err != nil {
		h.T.Fatal(err)
	}
	h.M.Skills = append(h.M.Skills, manifest.Skill{ID: id, Origin: "own", Version: 1, Tree: "sha256:" + th})
}

// DropSkill removes a skill from the manifest.
func (h *Harness) DropSkill(id string) {
	var out []manifest.Skill
	for _, s := range h.M.Skills {
		if s.ID != id {
			out = append(out, s)
		}
	}
	h.M.Skills = out
}

// AddBlob puts content in the blob cache and returns its hash.
func (h *Harness) AddBlob(content string) string {
	bl := blobcache.Sum([]byte(content))
	if err := h.Blobs.Put(bl, []byte(content)); err != nil {
		h.T.Fatal(err)
	}
	return "sha256:" + bl
}

// SetInstructions sets a target's instruction bodies (in order). It doesn't bump the revision: call Rev.
func (h *Harness) SetInstructions(target string, bodies ...string) {
	if h.M.Instructions == nil {
		h.M.Instructions = map[string][]string{}
	}
	hashes := make([]string, 0, len(bodies))
	for _, b := range bodies {
		hashes = append(hashes, h.AddBlob(b))
	}
	h.M.Instructions[target] = hashes
}

// Targets sets the manifest's target list.
func (h *Harness) Targets(names ...string) { h.M.Targets = names }

// Rev bumps the manifest revision and returns it.
func (h *Harness) Rev() int64 {
	h.rev++
	h.M.Revision++
	return h.M.Revision
}

// Install makes a tool look installed in the fake home following the detection rules: a directory that
// counts for the tool (an empty one).
func (h *Harness) Install(tool string) {
	var dir string
	switch tool {
	case "opencode":
		dir = targetkit.For(h.SB.Paths).OpenCodeConfigDir()
	case "claude-code":
		dir = h.Home(".claude")
	case "codex":
		dir = h.Home(".codex")
	case "agents":
		dir = h.Home(".agents")
	default:
		h.T.Fatalf("unknown tool %q", tool)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		h.T.Fatal(err)
	}
}

// SaveConfig writes config.toml with the harness's Config override.
func (h *Harness) SaveConfig() {
	h.T.Helper()
	cfg := config.Config{ServerURL: "https://quiver.example", MachineID: "m-status", Targets: h.Config}
	if err := config.Save(h.SB.Paths.ConfigFile(), cfg); err != nil {
		h.T.Fatal(err)
	}
}

// Decisions resolves the active targets for the manifest. Without a LookPath, no tool binary is found on
// PATH: detection depends only on the fake home's directories.
func (h *Harness) Decisions() []targets.Decision {
	h.T.Helper()
	lookPath := h.LookPath
	if lookPath == nil {
		lookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	}
	return targets.Resolve(h.M, targetkit.For(h.SB.Paths), h.Config, lookPath)
}

// Plan computes the plan for the harness's manifest and machine state, using the resolved targets (or only
// the named ones when only is given).
func (h *Harness) Plan(only ...string) *apply.Plan {
	h.T.Helper()
	return h.plan(only, nil)
}

// PlanEnabled computes the plan with an explicit list of enabled targets (for removals: enabled = nil).
func (h *Harness) PlanEnabled(enabled []string, only ...string) *apply.Plan {
	h.T.Helper()
	return h.plan(only, enabled)
}

func (h *Harness) plan(only []string, enabled []string) *apply.Plan {
	h.T.Helper()
	names := enabled
	if names == nil {
		names = targets.Names(h.Decisions())
	}
	h.E.Only = only
	env := apply.Env{Paths: h.SB.Paths, Manifest: h.M, Blobs: h.Blobs}
	p, err := h.E.Plan(context.Background(), env, targets.All(), names)
	if err != nil {
		h.T.Fatal(err)
	}
	return p
}

// Apply applies a plan and returns the result; item errors are not fatal (tests check them).
func (h *Harness) Apply(p *apply.Plan, opts apply.Options) *apply.Result {
	h.T.Helper()
	res, err := h.E.Apply(context.Background(), p, opts)
	if err != nil {
		h.T.Fatal(err)
	}
	return res
}

// Sync plans and applies with the resolved targets, failing the test on item errors.
func (h *Harness) Sync() *apply.Result {
	h.T.Helper()
	p := h.Plan()
	res := h.Apply(p, apply.Options{AdoptConfirmed: true})
	for _, o := range res.Errors() {
		h.T.Fatalf("item error: %v", o.Err)
	}
	return res
}

// Actions counts the plan's actions by target and action.
func Actions(p *apply.Plan) map[string]map[apply.Action]int {
	out := map[string]map[apply.Action]int{}
	for _, c := range p.Changes {
		if out[c.Target] == nil {
			out[c.Target] = map[apply.Action]int{}
		}
		out[c.Target][c.Action]++
	}
	return out
}

// Find returns the change for path (and key path, when it's a config edit) or nil.
func Find(p *apply.Plan, path, keyPath string) *apply.Change {
	for i := range p.Changes {
		if p.Changes[i].Item.Path == path && (keyPath == "" || p.Changes[i].Item.KeyPath == keyPath) {
			return &p.Changes[i]
		}
	}
	return nil
}

// Write creates or overwrites a file in the fake home.
func (h *Harness) Write(rel, content string) { h.SB.WriteFile(h.T, h.Home(rel), content) }

// Read reads a file in the fake home.
func (h *Harness) Read(rel string) string { return h.SB.ReadFile(h.T, h.Home(rel)) }

// Exists reports whether a path (file, link or dir) exists in the fake home.
func (h *Harness) Exists(rel string) bool {
	_, err := os.Lstat(h.Home(rel))
	return err == nil
}

// Link returns the target of a symlink in the fake home ("", false if it isn't a symlink).
func (h *Harness) Link(rel string) (string, bool) {
	t, err := os.Readlink(h.Home(rel))
	return t, err == nil
}

// State reads state.json.
func (h *Harness) State() *apply.State {
	h.T.Helper()
	st, err := apply.LoadState(h.SB.Paths.StateFile())
	if err != nil {
		h.T.Fatal(err)
	}
	return st
}

// AllowAdopt marks state.json the way `quiver import` does: the next sync may adopt without confirmation.
func (h *Harness) AllowAdopt() {
	h.T.Helper()
	st := h.State()
	st.AdoptAllowed = true
	if err := st.Save(h.SB.Paths.StateFile(), true); err != nil {
		h.T.Fatal(err)
	}
}

// Owner returns the target recorded in state.json for path, or "".
func (h *Harness) Owner(rel string) string {
	abs := h.Home(rel)
	for _, it := range h.State().Items {
		if it.Path == abs {
			return it.Target
		}
	}
	return ""
}

// UpdateGolden is set with -update to rewrite testdata golden files.
var UpdateGolden = flag.Bool("update", false, "rewrite the golden files")

// Golden compares got with testdata/<name>, after replacing quiver's directories with $CONFIG, $DATA,
// $STATE and $CACHE and the sandbox home with $HOME, so the files are stable across runs and sandbox
// layouts. With -update it rewrites the file.
func Golden(t *testing.T, h *Harness, name, got string) {
	t.Helper()
	got = Normalize(h.SB.Paths, got)
	path := filepath.Join("testdata", name)
	if *UpdateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil { // #nosec G306 -- test fixture
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path) // #nosec G304 -- test fixture
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("%s:\n--- got ---\n%s\n--- want ---\n%s\n(re-run with -update to rewrite the golden file)", name, got, want)
	}
}

// Normalize replaces quiver's directories in s with $CONFIG, $DATA, $STATE and $CACHE, and then the home
// directory with $HOME. Longer paths are replaced first, so a directory inside another one keeps its own
// placeholder; with QUIVER_HOME (one directory for all four) every path becomes $CONFIG.
func Normalize(p paths.Paths, s string) string {
	type pair struct{ dir, name string }
	pairs := []pair{{p.ConfigDir, "$CONFIG"}, {p.DataDir, "$DATA"}, {p.StateDir, "$STATE"}, {p.CacheDir, "$CACHE"}}
	sort.SliceStable(pairs, func(i, j int) bool { return len(pairs[i].dir) > len(pairs[j].dir) })
	for _, pr := range pairs {
		if pr.dir != "" {
			s = strings.ReplaceAll(s, pr.dir, pr.name)
		}
	}
	return strings.ReplaceAll(s, p.Home, "$HOME")
}
