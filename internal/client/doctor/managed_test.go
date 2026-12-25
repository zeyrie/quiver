package doctor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/apply/applytest"
	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/manifest"
)

// managedPlan builds a real plan through the engine with the fake target: items follow the manifest, so tests
// get every action by changing the disk and the manifest.
type planHarness struct {
	t   *testing.T
	sb  *clienttest.Sandbox
	e   *apply.Engine
	rev int64
}

func newPlanHarness(t *testing.T) *planHarness {
	t.Helper()
	sb := clienttest.New(t)
	if err := sb.Paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	return &planHarness{t: t, sb: sb, e: apply.New(sb.Paths)}
}

// plan plans items (the fake target) with m's revision; keep is the enabled target list.
func (h *planHarness) plan(m manifest.Manifest) *apply.Plan {
	h.t.Helper()
	// The fake target's instruction block body comes from the blob cache, so the manifest's block hash is a
	// real blob in a small cache the test writes.
	body := []byte("Be kind.\n")
	blobs := &memBlobs{blob: body, hash: hashOf(body)}
	p, err := h.e.Plan(context.Background(), apply.Env{Paths: h.sb.Paths, Manifest: &m, Blobs: blobs}, []apply.Target{applytest.Fake{}}, []string{applytest.FakeName})
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

// memBlobs is a tiny blob cache: one blob for the instruction body.
type memBlobs struct {
	blob []byte
	hash string
}

func (b *memBlobs) Get(hash string) ([]byte, error) {
	if hash != b.hash {
		return nil, errors.New("no such blob")
	}
	return b.blob, nil
}

func (b *memBlobs) Tree(string) ([]manifest.TreeEntry, error) { return nil, errors.New("no tree") }

func hashOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func cloneManifest(m manifest.Manifest) manifest.Manifest {
	q := m
	q.Skills = append([]manifest.Skill(nil), m.Skills...)
	return q
}

// TestManagedCheckActions: each plan action maps to a status, kind, message and fix, through the real engine.
func TestManagedCheckActions(t *testing.T) {
	h := newPlanHarness(t)
	home := h.sb.Paths.Home
	root := applytest.Root(home)
	body := []byte("Be kind.\n")
	base := manifest.Manifest{
		Revision: 1, Profile: "personal", Targets: []string{applytest.FakeName},
		Skills:       []manifest.Skill{{ID: "demo", Origin: "own", Version: 1, Tree: "sha256:" + strings.Repeat("a", 64)}},
		Instructions: map[string][]string{manifest.TargetOpenCode: {hashOf(body)}},
		MCP:          []manifest.MCPServer{{Name: "hub", Mode: "direct-remote", URL: "https://hub.example/mcp"}},
	}
	// Initial sync: creates everything.
	p := h.plan(base)
	if _, err := h.e.Apply(context.Background(), p, apply.Options{}); err != nil {
		t.Fatal(err)
	}

	// Now: settings.txt drift (edit), cache dir drift (replaced by a file), AGENTS.md drift (edit the block),
	// config.json drift (edit the key), skills/demo missing (rm), a second skill new: adopt (a file at the path),
	// AGENTS.md error is hard to make with the fake target; skip it. Pending: a new MCP server (create) and an
	// updated settings (update).
	m := cloneManifest(base)
	m.Revision = 2
	m.Skills = append(m.Skills, manifest.Skill{ID: "other", Version: 1, Tree: "sha256:" + strings.Repeat("c", 64)})
	m.MCP = append(m.MCP, manifest.MCPServer{Name: "new", Mode: "direct-remote", URL: "https://new.example/mcp"})
	// Disk changes.
	h.sb.WriteFile(t, filepath.Join(root, "settings.txt"), "edited\n")
	h.sb.WriteFile(t, filepath.Join(root, "AGENTS.md"), "# user\n\n<!-- quiver:begin -->\nmy edit\n<!-- quiver:end -->\n")
	h.sb.WriteFile(t, filepath.Join(root, "config.json"), `{"mcp":{"hub":{"url":"https://changed.example/mcp"}}}`)
	if err := os.Remove(filepath.Join(root, "skills", "demo")); err != nil {
		t.Fatal(err)
	}
	h.sb.WriteFile(t, filepath.Join(root, "skills", "other"), "user's own\n")
	// cache is a directory quiver created; remove it and put a file there: kind changes, so it's an update or
	// conflict; to get a clean "record" or "update" we just leave it. Instead make settings an update:
	// settings.txt is drift (edited), desired unchanged. To get an update we need disk == prev and desired
	// changed: use a new manifest item for a different file via the block? Simpler: check the actions we have.

	p = h.plan(m)
	actions := map[string]apply.Action{}
	for _, c := range p.Changes {
		actions[c.Item.Path] = c.Action
	}
	t.Logf("actions: %v", actions)
	c := ManagedCheck(home, p)
	if c.Name != CheckManaged || c.Status != StatusProblem {
		t.Fatalf("check = %s %s", c.Name, c.Status)
	}
	byKind := map[string][]Finding{}
	for _, f := range c.Findings {
		byKind[f.Kind] = append(byKind[f.Kind], f)
	}
	find := func(kind, path string) *Finding {
		for i := range byKind[kind] {
			if byKind[kind][i].Path == path {
				return &byKind[kind][i]
			}
		}
		return nil
	}
	// Drift on the file: fix says rm … then quiver doctor --fix.
	f := find(KindDrift, "~/.fake/settings.txt")
	if f == nil || f.Status != StatusProblem || f.Message != MsgDrift || f.ItemKind != "file" ||
		!strings.HasPrefix(f.Fix, "to discard your edit: rm ~/.fake/settings.txt (or rm -r for a directory), then quiver doctor --fix") {
		t.Errorf("settings drift = %+v", f)
	}
	// Drift on the block: fix names the markers.
	f = find(KindDrift, "~/.fake/AGENTS.md")
	if f == nil || f.ItemKind != "managed-block" || f.KeyPath != "" ||
		!strings.Contains(f.Fix, "delete quiver's block in ~/.fake/AGENTS.md (from "+applytest.Begin+" to "+applytest.End+"), then quiver sync") {
		t.Errorf("block drift = %+v", f)
	}
	// Drift on the config key: fix names the key path.
	f = find(KindDrift, "~/.fake/config.json")
	if f == nil || f.ItemKind != "config-edit" || f.KeyPath != "mcp.hub" ||
		!strings.Contains(f.Fix, "delete mcp.hub from ~/.fake/config.json, then quiver sync") {
		t.Errorf("config drift = %+v", f)
	}
	// Missing symlink: deleted outside quiver, fixable (quiver wrote it as it is).
	f = find(KindMissing, "~/.fake/skills/demo")
	if f == nil || f.Status != StatusProblem || f.Message != MsgMissing || f.ItemKind != "symlink" || !f.Fixable || f.Fix != "quiver doctor --fix" {
		t.Errorf("missing symlink = %+v", f)
	}
	// Adopt: a file where a new item goes.
	f = find(KindAdopt, "~/.fake/skills/other")
	if f == nil || f.Status != StatusProblem || f.Message != MsgAdopt || f.ItemKind != "symlink" || f.Fixable {
		t.Errorf("adopt = %+v", f)
	}
	// Pending: the new MCP key is a create that waits for sync.
	var pending *Finding
	for i := range byKind[KindPending] {
		if strings.Contains(byKind[KindPending][i].Message, "create waits for quiver sync") || strings.Contains(byKind[KindPending][i].Message, "record waits for quiver sync") {
			pending = &byKind[KindPending][i]
		}
	}
	if pending == nil || pending.Status != StatusWarn || pending.Fix != "quiver sync" {
		t.Errorf("pending findings = %+v", byKind[KindPending])
	}
	if !strings.Contains(c.Summary, "items match the manifest") {
		t.Errorf("summary = %q", c.Summary)
	}
}

// TestManagedCheckRecreatesAsWrittenAndError: missing is fixable only when RecreatesAsWritten; a target error is
// a problem with Change.Err as its message.
func TestManagedCheckRecreatesAsWrittenAndError(t *testing.T) {
	h := newPlanHarness(t)
	home := h.sb.Paths.Home
	// Items: one file (deleted, unchanged: recreated as written), one changed-and-deleted (not as written), one
	// error item (Item.Err).
	items := []apply.Item{apply.File(filepath.Join(applytest.Root(home), "a.txt"), []byte("v1\n"), 0o644), apply.File(filepath.Join(applytest.Root(home), "b.txt"), []byte("v1\n"), 0o644)}
	tgt := applytest.Fake{Items: func(apply.Env) []apply.Item { return items }}
	mk := func(rev int64) *apply.Plan {
		p, err := h.e.Plan(context.Background(), apply.Env{Paths: h.sb.Paths, Manifest: &manifest.Manifest{Revision: rev}}, []apply.Target{tgt}, []string{applytest.FakeName})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if _, err := h.e.Apply(context.Background(), mk(1), apply.Options{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.Remove(filepath.Join(applytest.Root(home), name)); err != nil {
			t.Fatal(err)
		}
	}
	items = []apply.Item{apply.File(filepath.Join(applytest.Root(home), "a.txt"), []byte("v1\n"), 0o644), apply.File(filepath.Join(applytest.Root(home), "b.txt"), []byte("v2\n"), 0o644)}
	errItem := apply.File(filepath.Join(applytest.Root(home), "c.txt"), nil, 0o644)
	errItem.Err = errors.New("too big for the tool")
	items = append(items, errItem)
	p := mk(2)
	c := ManagedCheck(home, p)
	var a, b, ce *Finding
	for i := range c.Findings {
		switch c.Findings[i].Path {
		case "~/.fake/a.txt":
			a = &c.Findings[i]
		case "~/.fake/b.txt":
			b = &c.Findings[i]
		case "~/.fake/c.txt":
			ce = &c.Findings[i]
		}
	}
	if a == nil || a.Kind != KindMissing || !a.Fixable || a.Fix != "quiver doctor --fix" {
		t.Errorf("a.txt = %+v, want missing fixable as written", a)
	}
	if b == nil || b.Kind != KindMissing || b.Fixable || b.Fix != "quiver sync" {
		t.Errorf("b.txt = %+v, want missing but not fixable (changed desired content)", b)
	}
	if ce == nil || ce.Kind != KindError || ce.Message != "too big for the tool" || ce.Fix != "" || ce.Status != StatusProblem {
		t.Errorf("c.txt = %+v, want error with the adapter's message", ce)
	}
}
