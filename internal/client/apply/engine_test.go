package apply_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeyrie/gokit/clock"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/apply/applytest"
	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/manifest"
)

// harness drives the engine with a fake target whose items the test sets.
type harness struct {
	t     *testing.T
	sb    *clienttest.Sandbox
	e     *apply.Engine
	clk   *clock.Fake
	items []apply.Item
	rev   int64
}

func newHarness(t *testing.T) *harness {
	sb := clienttest.New(t)
	if err := sb.Paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	e := apply.New(sb.Paths)
	clk := clock.NewFake(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	e.Clock = clk
	return &harness{t: t, sb: sb, e: e, clk: clk}
}

func (h *harness) root() string        { return applytest.Root(h.sb.Paths.Home) }
func (h *harness) p(rel string) string { return filepath.Join(h.root(), rel) }

func (h *harness) target() apply.Target {
	return applytest.Fake{Items: func(apply.Env) []apply.Item { return h.items }}
}

func (h *harness) env() apply.Env {
	return apply.Env{Home: h.sb.Paths.Home, QuiverHome: h.sb.Paths.QuiverHome, Manifest: &manifest.Manifest{Revision: h.rev}}
}

func (h *harness) plan() *apply.Plan {
	h.t.Helper()
	h.rev++
	p, err := h.e.Plan(context.Background(), h.env(), []apply.Target{h.target()}, []string{applytest.FakeName})
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

func (h *harness) apply(p *apply.Plan, opts apply.Options) *apply.Result {
	h.t.Helper()
	h.clk.Advance(time.Minute)
	res, err := h.e.Apply(context.Background(), p, opts)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, o := range res.Errors() {
		h.t.Errorf("item error: %v", o.Err)
	}
	return res
}

func (h *harness) sync() *apply.Result { return h.apply(h.plan(), apply.Options{}) }

func (h *harness) state() *apply.State {
	h.t.Helper()
	s, err := apply.LoadState(h.sb.Paths.State())
	if err != nil {
		h.t.Fatal(err)
	}
	return s
}

func actions(p *apply.Plan) []apply.Action {
	var out []apply.Action
	for _, c := range p.Changes {
		out = append(out, c.Action)
	}
	return out
}

func only(t *testing.T, p *apply.Plan) apply.Change {
	t.Helper()
	if len(p.Changes) != 1 {
		t.Fatalf("plan has %d changes, want 1: %v", len(p.Changes), actions(p))
	}
	return p.Changes[0]
}

// kindCase describes how one item kind is built, edited by hand and read back.
type kindCase struct {
	name    string
	item    func(h *harness, v string) apply.Item
	edit    func(h *harness)                // a local edit of the managed content
	read    func(h *harness) (string, bool) // the managed content as the test sees it
	other   func(h *harness)                // pre-existing unmanaged content at the item's place
	wantFor func(v string) string           // what read returns after v was applied
}

var kinds = []kindCase{
	{
		name: "file",
		item: func(h *harness, v string) apply.Item { return apply.File(h.p("f.txt"), []byte(v), 0o644) },
		edit: func(h *harness) { h.sb.WriteFile(h.t, h.p("f.txt"), "local edit") },
		read: func(h *harness) (string, bool) {
			b, err := os.ReadFile(h.p("f.txt"))
			return string(b), err == nil
		},
		other:   func(h *harness) { h.sb.WriteFile(h.t, h.p("f.txt"), "user's own") },
		wantFor: func(v string) string { return v },
	},
	{
		name: "symlink",
		item: func(h *harness, v string) apply.Item { return apply.Symlink(h.p("link"), "/target/"+v) },
		edit: func(h *harness) {
			_ = os.Remove(h.p("link"))
			if err := os.Symlink("/elsewhere", h.p("link")); err != nil {
				h.t.Fatal(err)
			}
		},
		read: func(h *harness) (string, bool) {
			t, err := os.Readlink(h.p("link"))
			return t, err == nil
		},
		other: func(h *harness) {
			_ = os.MkdirAll(h.root(), 0o755)
			if err := os.Symlink("/users-link", h.p("link")); err != nil {
				h.t.Fatal(err)
			}
		},
		wantFor: func(v string) string { return "/target/" + v },
	},
	{
		name: "managed-block",
		item: func(h *harness, v string) apply.Item {
			return apply.Block(h.p("AGENTS.md"), applytest.Begin, applytest.End, []byte(v+"\n"))
		},
		edit: func(h *harness) {
			b := h.sb.ReadFile(h.t, h.p("AGENTS.md"))
			h.sb.WriteFile(h.t, h.p("AGENTS.md"), strings.Replace(b, applytest.Begin+"\n", applytest.Begin+"\nlocal edit\n", 1))
		},
		read: func(h *harness) (string, bool) {
			b, err := os.ReadFile(h.p("AGENTS.md"))
			if err != nil {
				return "", false
			}
			s := string(b)
			i := strings.Index(s, applytest.Begin+"\n")
			j := strings.Index(s, applytest.End)
			if i < 0 || j < 0 {
				return "", false
			}
			return s[i+len(applytest.Begin)+1 : j], true
		},
		other: func(h *harness) {
			h.sb.WriteFile(h.t, h.p("AGENTS.md"), "# mine\n"+applytest.Begin+"\nhand-written\n"+applytest.End+"\n")
		},
		wantFor: func(v string) string { return v + "\n" },
	},
	{
		name: "config-edit",
		item: func(h *harness, v string) apply.Item {
			return apply.ConfigKey(h.p("config.json"), "json", "mcp.hub", []byte(`{"url":"`+v+`"}`))
		},
		edit: func(h *harness) {
			h.sb.WriteFile(h.t, h.p("config.json"), `{"mcp":{"hub":{"url":"local edit"}},"theme":"dark"}`)
		},
		read: func(h *harness) (string, bool) {
			b, err := os.ReadFile(h.p("config.json"))
			if err != nil {
				return "", false
			}
			v, ok, _ := applytest.JSONEditor{}.Get(b, "mcp.hub.url")
			var s string
			_ = json.Unmarshal(v, &s)
			return s, ok
		},
		other:   func(h *harness) { h.sb.WriteFile(h.t, h.p("config.json"), `{"mcp":{"hub":{"url":"user's own"}}}`) },
		wantFor: func(v string) string { return v },
	},
}

// TestPlanTable covers every row of the plan table in docs/05 for every item kind, then applies the plan and
// checks the disk, the backups and state.json.
func TestPlanTable(t *testing.T) {
	type row struct {
		name      string
		applied   string // version applied in a first sync ("" = never managed)
		disk      string // "" (as applied) | "edit" | "delete" | "other" (pre-existing unmanaged)
		desired   string // version desired now ("" = no longer desired)
		adoptOK   bool
		confirm   bool
		want      apply.Action
		recreated bool
		confirmQ  bool   // NeedsConfirm
		after     string // expected content after apply: a version, "edit", "other" or "gone"
		backup    bool   // a backup is expected
	}
	rows := []row{
		{name: "same/same → nothing", applied: "v1", desired: "v1", want: apply.ActionNone, after: "v1"},
		{name: "same/changed → update", applied: "v1", desired: "v2", want: apply.ActionUpdate, after: "v2", backup: true},
		{name: "missing → create, deleted outside quiver", applied: "v1", disk: "delete", desired: "v1", want: apply.ActionCreate, recreated: true, after: "v1"},
		{name: "new item → create", desired: "v1", want: apply.ActionCreate, after: "v1"},
		{name: "changed/same → local drift kept", applied: "v1", disk: "edit", desired: "v1", want: apply.ActionDrift, after: "edit"},
		{name: "changed/changed → conflict, backup + apply", applied: "v1", disk: "edit", desired: "v2", want: apply.ActionConflict, after: "v2", backup: true},
		{name: "unmanaged exists → adopt needs confirmation", disk: "other", desired: "v1", want: apply.ActionAdopt, confirmQ: true, after: "other"},
		{name: "unmanaged exists, confirmed → adopt", disk: "other", desired: "v1", confirm: true, want: apply.ActionAdopt, confirmQ: true, after: "v1", backup: true},
		{name: "unmanaged exists after import → adopt", disk: "other", desired: "v1", adoptOK: true, want: apply.ActionAdopt, after: "v1", backup: true},
		{name: "already matches, unmanaged → record", disk: "desired", desired: "v1", want: apply.ActionRecord, after: "v1"},
		{name: "no longer desired → remove", applied: "v1", want: apply.ActionRemove, after: "gone", backup: true},
		{name: "no longer desired, already gone → forget", applied: "v1", disk: "delete", want: apply.ActionForget, after: "gone"},
	}
	for _, k := range kinds {
		for _, r := range rows {
			t.Run(k.name+"/"+r.name, func(t *testing.T) {
				h := newHarness(t)
				if r.applied != "" {
					h.items = []apply.Item{k.item(h, r.applied)}
					h.sync()
				}
				switch r.disk {
				case "edit":
					k.edit(h)
				case "delete":
					_ = os.Remove(k.item(h, "x").Path)
				case "other":
					k.other(h)
				case "desired":
					h.items = []apply.Item{k.item(h, r.desired)}
					// Write the desired content without state, as an interrupted sync would leave it.
					writeDirect(t, h, k.item(h, r.desired))
				}
				if r.adoptOK {
					s := h.state()
					s.AdoptAllowed = true
					if err := s.Save(h.sb.Paths.State(), false); err != nil {
						t.Fatal(err)
					}
				}
				h.items = nil
				if r.desired != "" {
					h.items = []apply.Item{k.item(h, r.desired)}
				}
				before := backupCount(t, h)
				p := h.plan()
				c := only(t, p)
				if c.Action != r.want || c.Recreated != r.recreated || c.NeedsConfirm != r.confirmQ {
					t.Fatalf("plan: action=%s recreated=%v needsConfirm=%v err=%v; want %s %v %v",
						c.Action, c.Recreated, c.NeedsConfirm, c.Err, r.want, r.recreated, r.confirmQ)
				}
				res := h.apply(p, apply.Options{AdoptConfirmed: r.confirm})

				got, exists := k.read(h)
				switch r.after {
				case "gone":
					if exists {
						t.Errorf("after apply: still there (%q)", got)
					}
				case "edit":
					if !exists || (!strings.Contains(got, "local edit") && got != "/elsewhere") {
						t.Errorf("after apply: %q, want the local edit kept", got)
					}
				case "other":
					if !exists || strings.Contains(got, "v1") {
						t.Errorf("after apply: %q, want the unmanaged content untouched", got)
					}
				default:
					if want := k.wantFor(r.after); !exists || got != want {
						t.Errorf("after apply: %q (exists %v), want %q", got, exists, want)
					}
				}
				if gotBackup := backupCount(t, h) > before; gotBackup != r.backup {
					t.Errorf("backup made = %v, want %v (backup dir %q)", gotBackup, r.backup, res.BackupDir)
				}
				st := h.state()
				managed := len(st.Items) == 1
				declined := r.want == apply.ActionAdopt && !r.confirm && r.confirmQ
				wantManaged := r.after != "gone" && !declined
				if r.want == apply.ActionDrift {
					wantManaged = true
				}
				if managed != wantManaged {
					t.Errorf("state.json has %d items, want managed=%v", len(st.Items), wantManaged)
				}
				// A second plan is stable: nothing left to do except the kept drift or the declined adopt.
				p2 := h.plan()
				for _, c := range p2.Changes {
					switch c.Action {
					case apply.ActionNone, apply.ActionDrift:
					case apply.ActionAdopt:
						if !c.NeedsConfirm {
							t.Errorf("second plan: unexpected %s", c.Action)
						}
					default:
						t.Errorf("second plan: unexpected %s (%v)", c.Action, c.Err)
					}
				}
			})
		}
	}
}

// writeDirect puts an item's desired content on disk without going through the engine.
func writeDirect(t *testing.T, h *harness, it apply.Item) {
	t.Helper()
	other := newHarnessShared(h)
	other.items = []apply.Item{it}
	other.sync()
	if err := os.Remove(h.sb.Paths.State()); err != nil {
		t.Fatal(err)
	}
}

// newHarnessShared is a second engine over the same sandbox.
func newHarnessShared(h *harness) *harness {
	e := apply.New(h.sb.Paths)
	e.Clock = h.clk
	return &harness{t: h.t, sb: h.sb, e: e, clk: h.clk}
}

func backupCount(t *testing.T, h *harness) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(h.sb.Paths.Backups(), func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() != "index.json" || (err == nil && d.Type()&os.ModeSymlink != 0) {
			n++
		}
		return nil
	})
	return n
}

func TestDirItems(t *testing.T) {
	h := newHarness(t)
	h.items = []apply.Item{apply.Dir(h.p("cache"), 0o700)}
	p := h.plan()
	if c := only(t, p); c.Action != apply.ActionCreate {
		t.Fatalf("want create, got %s", c.Action)
	}
	h.apply(p, apply.Options{})
	fi, err := os.Stat(h.p("cache"))
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir: %v %v", fi, err)
	}
	if c := only(t, h.plan()); c.Action != apply.ActionNone {
		t.Fatalf("second plan: %s", c.Action)
	}
	// A directory with files quiver didn't write is left in place when no longer desired.
	h.sb.WriteFile(t, h.p("cache/user.txt"), "mine")
	h.items = nil
	res := h.sync()
	if _, err := os.Stat(h.p("cache/user.txt")); err != nil {
		t.Fatal("user's file in a managed directory was removed")
	}
	if len(h.state().Items) != 0 || !strings.Contains(res.Outcomes[0].Note, "left in place") {
		t.Fatalf("outcome %+v, state %+v", res.Outcomes[0], h.state().Items)
	}
}

func TestManagedBlockKeepsTheRestOfTheFile(t *testing.T) {
	h := newHarness(t)
	path := h.p("AGENTS.md")
	user := "# My notes\n\nKeep this exactly.   \n\tTabs too.\n"
	h.sb.WriteFile(t, path, user)
	block := func(v string) apply.Item { return apply.Block(path, applytest.Begin, applytest.End, []byte(v)) }

	h.items = []apply.Item{block("managed v1")}
	p := h.plan()
	if c := only(t, p); c.Action != apply.ActionCreate {
		t.Fatalf("want create (block missing, file exists), got %s", c.Action)
	}
	h.apply(p, apply.Options{})
	got := h.sb.ReadFile(t, path)
	if !strings.HasPrefix(got, user) || !strings.Contains(got, applytest.Begin+"\nmanaged v1\n"+applytest.End+"\n") {
		t.Fatalf("after create:\n%s", got)
	}

	// The user edits outside the block: no drift, and the edit survives an update.
	h.sb.WriteFile(t, path, "PREFIX\n"+got+"SUFFIX\n")
	h.items = []apply.Item{block("managed v2")}
	p = h.plan()
	if c := only(t, p); c.Action != apply.ActionUpdate {
		t.Fatalf("edits outside the block must not count as drift; got %s", c.Action)
	}
	h.apply(p, apply.Options{})
	got = h.sb.ReadFile(t, path)
	want := "PREFIX\n" + user + "\n" + applytest.Begin + "\nmanaged v2\n" + applytest.End + "\nSUFFIX\n"
	if got != want {
		t.Fatalf("after update:\n%q\nwant\n%q", got, want)
	}

	// Removing the block restores the user's file around it.
	h.items = nil
	h.sync()
	if got := h.sb.ReadFile(t, path); got != "PREFIX\n"+user+"\nSUFFIX\n" {
		t.Fatalf("after remove: %q", got)
	}

	// A file quiver created only for its block is deleted when the block goes.
	other := h.p("created.md")
	h.items = []apply.Item{apply.Block(other, applytest.Begin, applytest.End, []byte("x"))}
	h.sync()
	h.items = nil
	h.sync()
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatalf("file quiver created wasn't removed: %v", err)
	}
}

func TestInterruptedSyncCanRunAgain(t *testing.T) {
	h := newHarness(t)
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		h.items = append(h.items, apply.File(h.p(n), []byte(n), 0o644))
	}
	n := 0
	apply.SetAfterItem(h.e, func(apply.Change) error {
		n++
		if n == 2 {
			return errors.New("simulated crash")
		}
		return nil
	})
	p := h.plan()
	if _, err := h.e.Apply(context.Background(), p, apply.Options{}); err == nil {
		t.Fatal("Apply didn't report the interruption")
	}
	if got := len(h.state().Items); got != 2 {
		t.Fatalf("state.json after interruption has %d items, want 2", got)
	}
	if h.state().AppliedRevision != 0 {
		t.Fatal("an interrupted sync must not record the revision as applied")
	}
	apply.SetAfterItem(h.e, nil)

	// A crash between writing a file and saving state.json leaves content without a record: that's "record".
	if err := os.WriteFile(h.p("c"), []byte("c"), 0o644); err != nil { // #nosec G306 -- test
		t.Fatal(err)
	}
	p = h.plan()
	want := []apply.Action{apply.ActionNone, apply.ActionNone, apply.ActionRecord, apply.ActionCreate, apply.ActionCreate}
	if got := actions(p); strings.Join(toStrings(got), ",") != strings.Join(toStrings(want), ",") {
		t.Fatalf("re-plan: %v, want %v", got, want)
	}
	h.apply(p, apply.Options{})
	if got := len(h.state().Items); got != 5 {
		t.Fatalf("state.json has %d items, want 5", got)
	}
	if h.state().AppliedRevision != p.Revision {
		t.Fatal("revision not recorded after the re-run")
	}
}

func toStrings(a []apply.Action) []string {
	out := make([]string, len(a))
	for i, x := range a {
		out[i] = string(x)
	}
	return out
}

func TestSymlinkSafety(t *testing.T) {
	h := newHarness(t)
	outside := filepath.Join(h.sb.Root, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(h.root(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, h.p("escape")); err != nil {
		t.Fatal(err)
	}
	precious := filepath.Join(outside, "precious")
	if err := os.WriteFile(precious, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(precious, h.p("linked-file")); err != nil {
		t.Fatal(err)
	}

	h.items = []apply.Item{
		apply.File(h.p("escape/evil"), []byte("x"), 0o644),               // through a symlinked dir that leaves the root
		apply.File(filepath.Join(h.sb.Root, "nope"), []byte("x"), 0o644), // outside the target's roots
		apply.File(h.p("linked-file"), []byte("new"), 0o644),             // a symlink at the item's own path
	}
	p := h.plan()
	got := actions(p)
	if got[0] != apply.ActionError || got[1] != apply.ActionError || got[2] != apply.ActionAdopt {
		t.Fatalf("actions = %v (errs %v, %v)", got, p.Changes[0].Err, p.Changes[1].Err)
	}
	res, err := h.e.Apply(context.Background(), p, apply.Options{AdoptConfirmed: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors()) != 2 {
		t.Fatalf("errors: %v", res.Errors())
	}
	if _, err := os.Stat(filepath.Join(outside, "evil")); !os.IsNotExist(err) {
		t.Fatal("wrote through a symlink out of the target directory")
	}
	if _, err := os.Stat(filepath.Join(h.sb.Root, "nope")); !os.IsNotExist(err) {
		t.Fatal("wrote outside the target's roots")
	}
	if b, _ := os.ReadFile(precious); string(b) != "keep" {
		t.Fatal("followed the symlink at the item's path")
	}
	if b, _ := os.ReadFile(h.p("linked-file")); string(b) != "new" {
		t.Fatal("the symlink wasn't replaced by the managed file")
	}
	// The replaced symlink was backed up as a symlink.
	link := filepath.Join(res.BackupDir, "home", ".fake", "linked-file")
	if tgt, err := os.Readlink(link); err != nil || tgt != precious {
		t.Fatalf("backup of the symlink: %q, %v", tgt, err)
	}

	// A symlinked directory that stays inside the root is fine.
	if err := os.MkdirAll(h.p("real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(h.p("real"), h.p("alias")); err != nil {
		t.Fatal(err)
	}
	h.items = []apply.Item{apply.File(h.p("alias/ok"), []byte("ok"), 0o644)}
	h.sync()
	if b, _ := os.ReadFile(h.p("real/ok")); string(b) != "ok" {
		t.Fatal("write through an in-root symlink failed")
	}
}

func TestBackupRetention(t *testing.T) {
	h := newHarness(t)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	dir := h.sb.Paths.Backups()
	mk := func(t0 time.Time) string {
		name := t0.Format("20060102T150405Z")
		if err := os.MkdirAll(filepath.Join(dir, name, "home"), 0o700); err != nil {
			t.Fatal(err)
		}
		return name
	}
	// 25 old backups (40+ days, one a day) and 3 recent ones.
	var old []string
	for i := range 25 {
		old = append(old, mk(now.AddDate(0, 0, -40-i)))
	}
	for i := range 3 {
		mk(now.AddDate(0, 0, -i))
	}
	if err := os.MkdirAll(filepath.Join(dir, "not-a-backup"), 0o700); err != nil {
		t.Fatal(err)
	}
	removed, err := apply.PruneBackups(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	// Newest 20 = 3 recent + 17 old; the other 8 old ones go.
	if len(removed) != 8 {
		t.Fatalf("removed %d: %v", len(removed), removed)
	}
	for _, n := range old[:17] {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Errorf("%s should be kept (among the newest 20)", n)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "not-a-backup")); err != nil {
		t.Error("removed a directory that isn't a backup")
	}

	// 25 recent backups are all kept (within 30 days).
	h2 := newHarness(t)
	dir = h2.sb.Paths.Backups()
	for i := range 25 {
		name := now.Add(-time.Duration(i) * time.Hour).Format("20060102T150405Z")
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if removed, _ := apply.PruneBackups(dir, now); len(removed) != 0 {
		t.Fatalf("pruned recent backups: %v", removed)
	}
}

// changingEditor changes the file on disk every time it's asked to read, so the file never matches what
// was planned.
type changingEditor struct {
	applytest.JSONEditor
	path  string
	armed *bool
}

func (c changingEditor) Get(doc []byte, key string) ([]byte, bool, error) {
	if *c.armed {
		_ = os.WriteFile(c.path, append(append([]byte(nil), doc...), ' '), 0o644) // #nosec G306 -- test
	}
	return c.JSONEditor.Get(doc, key)
}

type editorTarget struct {
	applytest.Fake
	ed apply.ConfigEditor
}

func (e editorTarget) Editors(apply.Env) []apply.ConfigEditor { return []apply.ConfigEditor{e.ed} }

func TestReReadBeforeWrite(t *testing.T) {
	h := newHarness(t)
	path := h.p("config.json")
	h.sb.WriteFile(t, path, `{"theme":"dark"}`)
	h.items = []apply.Item{apply.ConfigKey(path, "json", "mcp.hub", []byte(`{"url":"a"}`))}
	p := h.plan()
	// The tool rewrites its config between plan and apply.
	h.sb.WriteFile(t, path, `{"theme":"light","other":1}`)
	h.apply(p, apply.Options{})
	var got map[string]any
	if err := json.Unmarshal([]byte(h.sb.ReadFile(t, path)), &got); err != nil {
		t.Fatal(err)
	}
	if got["theme"] != "light" || got["other"] == nil || got["mcp"] == nil {
		t.Fatalf("the concurrent edit was lost: %v", got)
	}

	// A file that keeps changing is given up on after a few attempts.
	armed := false
	ed := changingEditor{path: path, armed: &armed}
	tgt := editorTarget{Fake: applytest.Fake{Items: func(apply.Env) []apply.Item {
		return []apply.Item{apply.ConfigKey(path, "json", "mcp.hub", []byte(`{"url":"b"}`))}
	}}, ed: ed}
	p, err := h.e.Plan(context.Background(), h.env(), []apply.Target{tgt}, []string{applytest.FakeName})
	if err != nil {
		t.Fatal(err)
	}
	armed = true
	h.sb.WriteFile(t, path, `{"x":1}`)
	res, err := h.e.Apply(context.Background(), p, apply.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if errs := res.Errors(); len(errs) != 1 || !strings.Contains(errs[0].Err.Error(), "kept changing") {
		t.Fatalf("errors = %v", errs)
	}
}

func TestPlanWritesNothing(t *testing.T) {
	h := newHarness(t)
	h.items = []apply.Item{
		apply.File(h.p("a"), []byte("a"), 0o644),
		apply.Symlink(h.p("l"), "/x"),
		apply.Dir(h.p("d"), 0o755),
		apply.Block(h.p("b.md"), applytest.Begin, applytest.End, []byte("b")),
		apply.ConfigKey(h.p("c.json"), "json", "k", []byte(`1`)),
	}
	p := h.plan()
	if len(p.Changes) != 5 || !p.Pending() {
		t.Fatalf("plan: %v", actions(p))
	}
	if _, err := os.Stat(h.root()); !os.IsNotExist(err) {
		t.Fatal("planning wrote to the target directory")
	}
	if _, err := os.Stat(h.sb.Paths.State()); !os.IsNotExist(err) {
		t.Fatal("planning wrote state.json")
	}
}

func TestDuplicateItemsAcrossTargets(t *testing.T) {
	h := newHarness(t)
	h.items = []apply.Item{apply.File(h.p("a"), []byte("a"), 0o644), apply.Symlink(h.p("a"), "/x")}
	_, err := h.e.Plan(context.Background(), h.env(), []apply.Target{h.target()}, []string{applytest.FakeName})
	if err == nil || !strings.Contains(err.Error(), "both want") {
		t.Fatalf("err = %v", err)
	}
}

func TestDisabledTargetIsRemoved(t *testing.T) {
	h := newHarness(t)
	h.items = []apply.Item{
		apply.File(h.p("a"), []byte("a"), 0o644),
		apply.ConfigKey(h.p("c.json"), "json", "k", []byte(`1`)),
	}
	h.sync()
	p, err := h.e.Plan(context.Background(), h.env(), []apply.Target{h.target()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(p); len(got) != 2 || got[0] != apply.ActionRemove || got[1] != apply.ActionRemove {
		t.Fatalf("actions = %v", got)
	}
	h.apply(p, apply.Options{})
	if _, err := os.Stat(h.p("a")); !os.IsNotExist(err) {
		t.Fatal("file of a disabled target wasn't removed")
	}
	if _, err := os.Stat(h.p("c.json")); !os.IsNotExist(err) {
		t.Fatal("config file quiver created wasn't removed when its last key went")
	}
}

func TestStateRecordsItems(t *testing.T) {
	h := newHarness(t)
	h.items = []apply.Item{
		apply.Block(h.p("b.md"), applytest.Begin, applytest.End, []byte("b")),
		apply.ConfigKey(h.p("c.json"), "json", "mcp.hub", []byte(`{"url":"u"}`)),
	}
	h.sync()
	st := h.state()
	if len(st.Items) != 2 || st.AppliedRevision != 1 || st.Syncs != 1 {
		t.Fatalf("state: %+v", st)
	}
	for _, it := range st.Items {
		if it.Target != applytest.FakeName || it.Hash == "" || it.Revision != 1 || !it.Created {
			t.Errorf("item %+v", it)
		}
	}
	if st.Items[0].KeyPath != applytest.Begin || st.Items[0].End != applytest.End {
		t.Errorf("block markers not recorded: %+v", st.Items[0])
	}
	if st.Items[1].KeyPath != "mcp.hub" || st.Items[1].Editor != "json" {
		t.Errorf("config key not recorded: %+v", st.Items[1])
	}
	fi, _ := os.Stat(h.sb.Paths.State())
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("state.json mode %v", fi.Mode().Perm())
	}
}
