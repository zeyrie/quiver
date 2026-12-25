package apply_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/apply/applytest"
	"github.com/zeyrie/quiver/internal/client/blobcache"
	"github.com/zeyrie/quiver/internal/client/manifest"
)

// B1: the directory-permission pass never touches directories outside the roots or behind symlinks.
func TestDirModesRespectRootsAndSymlinks(t *testing.T) {
	h := newHarness(t)
	outside := filepath.Join(h.sb.Root, "outside")
	if err := os.MkdirAll(filepath.Join(outside, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(h.root(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, h.p("escape")); err != nil {
		t.Fatal(err)
	}
	h.items = []apply.Item{
		apply.Dir(h.p("escape/sub"), 0o500),
		apply.Dir(outside, 0o500),
	}
	p := h.plan()
	for _, c := range p.Changes {
		if c.Action != apply.ActionError {
			t.Fatalf("%s planned as %s", c.Item.Path, c.Action)
		}
	}
	if _, err := h.e.Apply(context.Background(), p, apply.Options{AdoptConfirmed: true}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{outside, filepath.Join(outside, "sub")} {
		if fi, _ := os.Stat(d); fi.Mode().Perm() != 0o755 {
			t.Errorf("%s was chmodded to %v", d, fi.Mode().Perm())
		}
	}
}

// B2: a block body containing a marker line is refused.
func TestBlockBodyWithMarkersIsRefused(t *testing.T) {
	h := newHarness(t)
	path := h.p("AGENTS.md")
	h.items = []apply.Item{apply.Block(path, "<!-- b -->", "<!-- e -->", []byte("a\n<!-- e -->\nleak\n"))}
	c := only(t, h.plan())
	if c.Action != apply.ActionError || !strings.Contains(c.Err.Error(), "marker") {
		t.Fatalf("action %s, err %v", c.Action, c.Err)
	}
	h.items = []apply.Item{apply.Block(path, "<!-- b -->", "<!-- e -->", []byte("  <!-- b -->  \n"))}
	if c := only(t, h.plan()); c.Action != apply.ActionError {
		t.Fatalf("begin marker in body: %s", c.Action)
	}
}

// A directory that was already there is used, never chmodded, and never removed.
func TestExistingDirIsUsedNotOwned(t *testing.T) {
	h := newHarness(t)
	if err := os.MkdirAll(h.p("shared"), 0o750); err != nil {
		t.Fatal(err)
	}
	h.items = []apply.Item{apply.Dir(h.p("shared"), 0o555), apply.Dir(h.p("mine"), 0o700)}
	p := h.plan()
	if got := actions(p); got[0] != apply.ActionRecord || got[1] != apply.ActionCreate {
		t.Fatalf("actions %v", got)
	}
	h.apply(p, apply.Options{})
	if fi, _ := os.Stat(h.p("shared")); fi.Mode().Perm() != 0o750 {
		t.Fatalf("existing dir chmodded to %v", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(h.p("mine")); fi.Mode().Perm() != 0o700 {
		t.Fatalf("created dir mode %v", fi.Mode().Perm())
	}
	h.items = nil
	res := h.sync()
	if _, err := os.Stat(h.p("shared")); err != nil {
		t.Fatal("removed a directory quiver didn't create")
	}
	if _, err := os.Stat(h.p("mine")); !os.IsNotExist(err) {
		t.Fatal("didn't remove the empty directory quiver created")
	}
	if len(h.state().Items) != 0 {
		t.Fatalf("state %+v", h.state().Items)
	}
	_ = res
}

// Whole-path items are re-read just before writing.
func TestWholePathReReadBeforeWrite(t *testing.T) {
	h := newHarness(t)
	h.items = []apply.Item{apply.File(h.p("a"), []byte("v1"), 0o644)}
	h.sync()

	// Edited while the prompt was open, and the desired content changed: re-planned as a conflict, so the
	// edit is backed up instead of overwritten unseen.
	h.items = []apply.Item{apply.File(h.p("a"), []byte("v2"), 0o644)}
	p := h.plan()
	if c := only(t, p); c.Action != apply.ActionUpdate {
		t.Fatalf("plan %s", c.Action)
	}
	apply.SetBeforeWrite(h.e, func(apply.Change) { h.sb.WriteFile(t, h.p("a"), "edited meanwhile") })
	res, err := h.e.Apply(context.Background(), p, apply.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if o := res.Outcomes[0]; o.Change.Action != apply.ActionConflict || !o.Done {
		t.Fatalf("re-planned to %s (done %v)", o.Change.Action, o.Done)
	}
	backups, _ := filepath.Glob(filepath.Join(h.sb.Paths.Backups(), "*", "home", ".fake", "a"))
	if len(backups) != 1 || h.sb.ReadFile(t, backups[0]) != "edited meanwhile" {
		t.Fatalf("the edit made meanwhile wasn't backed up: %v", backups)
	}

	// A path that appeared since planning becomes adopt and is skipped without confirmation.
	h2 := newHarness(t)
	h2.items = []apply.Item{apply.File(h2.p("new"), []byte("quiver"), 0o644)}
	p = h2.plan()
	if c := only(t, p); c.Action != apply.ActionCreate {
		t.Fatalf("plan %s", c.Action)
	}
	apply.SetBeforeWrite(h2.e, func(apply.Change) { h2.sb.WriteFile(t, h2.p("new"), "user's") })
	res, err = h2.e.Apply(context.Background(), p, apply.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := h2.sb.ReadFile(t, h2.p("new")); got != "user's" {
		t.Fatalf("overwrote a file that appeared after planning: %q", got)
	}
	if len(res.Skipped()) != 1 {
		t.Fatalf("outcomes %+v", res.Outcomes)
	}
}

// An edit made after planning, to a file whose desired content didn't change, is kept as drift.
func TestEditAfterPlanBecomesDrift(t *testing.T) {
	h := newHarness(t)
	h.items = []apply.Item{apply.File(h.p("a"), []byte("v1"), 0o644), apply.File(h.p("b"), []byte("b1"), 0o644)}
	h.sync()
	h.items = []apply.Item{apply.File(h.p("a"), []byte("v1"), 0o644), apply.File(h.p("b"), []byte("b2"), 0o644)}
	// Delete a, so the plan recreates it; the user puts their own version back while the prompt is open.
	_ = os.Remove(h.p("a"))
	p := h.plan()
	if p.Changes[0].Action != apply.ActionCreate {
		t.Fatalf("plan %v", actions(p))
	}
	apply.SetBeforeWrite(h.e, func(c apply.Change) {
		if c.Item.Path == h.p("a") {
			h.sb.WriteFile(t, h.p("a"), "mine")
		}
	})
	res, err := h.e.Apply(context.Background(), p, apply.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.sb.ReadFile(t, h.p("a")); got != "mine" {
		t.Fatalf("edit made after planning overwritten: %q", got)
	}
	if res.Outcomes[0].Change.Action != apply.ActionDrift {
		t.Fatalf("re-planned to %s", res.Outcomes[0].Change.Action)
	}
}

func TestUnknownTargetIsLeftAlone(t *testing.T) {
	h := newHarness(t)
	h.items = []apply.Item{apply.File(h.p("a"), []byte("a"), 0o644)}
	h.sync()
	// A later CLI without the "fake" target.
	p, err := h.e.Plan(context.Background(), h.env(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := only(t, p)
	if c.Action != apply.ActionLeave || !strings.Contains(c.Note, "doesn't know") {
		t.Fatalf("%s %q", c.Action, c.Note)
	}
	res := h.apply(p, apply.Options{})
	if len(res.Errors()) != 0 {
		t.Fatal("unknown target counted as an error")
	}
	if _, err := os.Stat(h.p("a")); err != nil {
		t.Fatal("file of an unknown target removed")
	}
	if len(h.state().Items) != 1 {
		t.Fatal("record of an unknown target dropped")
	}
}

func TestFileBecomesDirIsAnUpdate(t *testing.T) {
	h := newHarness(t)
	h.items = []apply.Item{apply.File(h.p("x"), []byte("file"), 0o644)}
	h.sync()
	h.items = []apply.Item{apply.Dir(h.p("x"), 0o755)}
	p := h.plan()
	if c := only(t, p); c.Action != apply.ActionUpdate {
		t.Fatalf("plan %s", c.Action)
	}
	res := h.apply(p, apply.Options{})
	if fi, err := os.Stat(h.p("x")); err != nil || !fi.IsDir() {
		t.Fatal("not a directory")
	}
	if res.BackupDir == "" {
		t.Fatal("the replaced file wasn't backed up")
	}
}

func TestFileFromBlob(t *testing.T) {
	h := newHarness(t)
	c := blobcache.New(h.sb.Paths.Store())
	content := []byte("from the cache\n")
	sum := blobcache.Sum(content)
	if err := c.Put(sum, content); err != nil {
		t.Fatal(err)
	}
	env := apply.Env{Home: h.sb.Paths.Home, QuiverHome: h.sb.Paths.QuiverHome, Manifest: &manifest.Manifest{Revision: 1}, Blobs: c}
	tgt := applytest.Fake{Items: func(apply.Env) []apply.Item {
		return []apply.Item{apply.FileFromBlob(h.p("blob.txt"), "sha256:"+sum, 0o644)}
	}}
	p, err := h.e.Plan(context.Background(), env, []apply.Target{tgt}, []string{applytest.FakeName})
	if err != nil {
		t.Fatal(err)
	}
	h.apply(p, apply.Options{})
	if got := h.sb.ReadFile(t, h.p("blob.txt")); got != string(content) {
		t.Fatalf("got %q", got)
	}
	p, _ = h.e.Plan(context.Background(), env, []apply.Target{tgt}, []string{applytest.FakeName})
	if c := only(t, p); c.Action != apply.ActionNone {
		t.Fatalf("second plan %s", c.Action)
	}
}

func TestBackupDirNamesSortInTimeOrder(t *testing.T) {
	h := newHarness(t)
	h.items = []apply.Item{apply.File(h.p("a"), []byte("1"), 0o644)}
	h.sync()
	var dirs []string
	for i := 2; i <= 4; i++ {
		h.items = []apply.Item{apply.File(h.p("a"), []byte{byte('0' + i)}, 0o644)}
		p := h.plan()
		res, err := h.e.Apply(context.Background(), p, apply.Options{}) // same clock time each run
		if err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, filepath.Base(res.BackupDir))
	}
	want := []string{"20261225T120100Z", "20261225T120100Z-002", "20261225T120100Z-003"}
	for i := range want {
		if dirs[i] != want[i] {
			t.Fatalf("backup dirs %v, want %v", dirs, want)
		}
	}
}

// N1: a directory in the skill store is quiver's even when it existed before (state.json lost): its mode is
// set and it's removed when empty.
func TestStoreDirIsAlwaysOwned(t *testing.T) {
	h := newHarness(t)
	skillDir := filepath.Join(h.sb.Paths.Skills(), "demo")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tgt := applytest.Fake{Items: func(apply.Env) []apply.Item { return h.items }}
	roots := storeRoots{Fake: tgt, roots: []string{h.sb.Paths.Skills()}}
	h.items = []apply.Item{apply.Dir(skillDir, 0o555)}
	sync := func() *apply.Result {
		t.Helper()
		p, err := h.e.Plan(context.Background(), h.env(), []apply.Target{roots}, []string{applytest.FakeName})
		if err != nil {
			t.Fatal(err)
		}
		return h.apply(p, apply.Options{})
	}
	sync()
	if st := h.state(); len(st.Items) != 1 || !st.Items[0].Created {
		t.Fatalf("store dir not recorded as quiver's: %+v", st.Items)
	}
	if fi, _ := os.Stat(skillDir); fi.Mode().Perm() != 0o555 {
		t.Fatalf("store dir mode %v, want 0555", fi.Mode().Perm())
	}
	h.items = nil
	sync()
	if _, err := os.Stat(skillDir); !os.IsNotExist(err) {
		t.Fatal("empty store dir not removed")
	}
}

type storeRoots struct {
	applytest.Fake
	roots []string
}

func (s storeRoots) Roots(apply.Env) []string { return s.roots }

// N2: a missing blob fails the item before anything is backed up.
func TestMissingBlobMakesNoBackup(t *testing.T) {
	h := newHarness(t)
	h.items = []apply.Item{apply.File(h.p("f"), []byte("v1"), 0o644)}
	h.sync()
	missing := "sha256:" + strings.Repeat("ab", 32)
	tgt := applytest.Fake{Items: func(apply.Env) []apply.Item {
		return []apply.Item{apply.FileFromBlob(h.p("f"), missing, 0o644)}
	}}
	env := h.env()
	env.Blobs = blobcache.New(h.sb.Paths.Store())
	p, err := h.e.Plan(context.Background(), env, []apply.Target{tgt}, []string{applytest.FakeName})
	if err != nil {
		t.Fatal(err)
	}
	if c := only(t, p); c.Action != apply.ActionUpdate {
		t.Fatalf("plan %s", c.Action)
	}
	res, err := h.e.Apply(context.Background(), p, apply.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors()) != 1 || res.BackupDir != "" {
		t.Fatalf("errors %v, backup dir %q", res.Errors(), res.BackupDir)
	}
	if entries, _ := os.ReadDir(h.sb.Paths.Backups()); len(entries) != 0 {
		t.Fatalf("backup dirs created: %v", entries)
	}
	if got := h.sb.ReadFile(t, h.p("f")); got != "v1" {
		t.Fatalf("file changed: %q", got)
	}
}

// N3: confirming the listed adopts doesn't cover a create that turns into an adopt during apply.
func TestAdoptConfirmationCoversOnlyListedItems(t *testing.T) {
	h := newHarness(t)
	h.sb.WriteFile(t, h.p("listed"), "user's listed")
	h.items = []apply.Item{
		apply.File(h.p("listed"), []byte("quiver"), 0o644),
		apply.File(h.p("appears"), []byte("quiver"), 0o644),
	}
	p := h.plan()
	if got := actions(p); got[0] != apply.ActionAdopt || got[1] != apply.ActionCreate {
		t.Fatalf("plan %v", got)
	}
	apply.SetBeforeWrite(h.e, func(c apply.Change) {
		if c.Item.Path == h.p("appears") {
			h.sb.WriteFile(t, h.p("appears"), "user's new file")
		}
	})
	res, err := h.e.Apply(context.Background(), p, apply.Options{AdoptConfirmed: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.sb.ReadFile(t, h.p("listed")); got != "quiver" {
		t.Fatalf("the confirmed adopt wasn't applied: %q", got)
	}
	if got := h.sb.ReadFile(t, h.p("appears")); got != "user's new file" {
		t.Fatalf("a file that appeared after confirmation was replaced: %q", got)
	}
	if s := res.Skipped(); len(s) != 1 || s[0].Change.Item.Path != h.p("appears") {
		t.Fatalf("skipped = %+v", s)
	}
}
