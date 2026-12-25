package apply_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/apply/applytest"
)

// customTarget is a target with its own name, editors and items, for tests that need a target other than
// applytest.Fake or a config editor with its own name.
type customTarget struct {
	name    string
	editors []apply.ConfigEditor
	items   func(apply.Env) []apply.Item
}

func (c customTarget) Name() string { return c.name }

func (c customTarget) Roots(apply.Env) []string { return nil }

func (c customTarget) Desired(_ context.Context, env apply.Env) ([]apply.Item, error) {
	return c.items(env), nil
}

func (c customTarget) Editors(apply.Env) []apply.ConfigEditor { return c.editors }

// rootedTarget is customTarget with the fake target's root (~/.fake), so item paths from h.p work.
type rootedTarget struct{ customTarget }

func (r rootedTarget) Roots(env apply.Env) []string { return []string{applytest.Root(env.Paths.Home)} }

// nilDeleteEditor is a buggy config editor: when a delete leaves the document empty, it returns zero bytes
// instead of the format's empty document.
type nilDeleteEditor struct{ applytest.JSONEditor }

func (nilDeleteEditor) Name() string { return "niljson" }

func (e nilDeleteEditor) Delete(doc []byte, keyPath string) ([]byte, error) {
	next, err := e.JSONEditor.Delete(doc, keyPath)
	if err != nil {
		return nil, err
	}
	if e.Empty(next) {
		return nil, nil
	}
	return next, nil
}

func newRootedTarget(name string, ed apply.ConfigEditor, items func(apply.Env) []apply.Item) apply.Target {
	return rootedTarget{customTarget{name: name, editors: []apply.ConfigEditor{ed}, items: items}}
}

func (h *harness) planWith(tgt apply.Target) *apply.Plan {
	h.t.Helper()
	h.rev++
	p, err := h.e.Plan(context.Background(), h.env(), []apply.Target{tgt}, []string{tgt.Name()})
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

func (h *harness) applyRaw(p *apply.Plan, opts apply.Options) *apply.Result {
	h.t.Helper()
	h.clk.Advance(time.Minute)
	res, err := h.e.Apply(context.Background(), p, opts)
	if err != nil {
		h.t.Fatal(err)
	}
	return res
}

func TestRemovedSkillLinkSwappedForAnotherLinkIsLeft(t *testing.T) {
	setup := func(t *testing.T) (*harness, string, string, string) {
		t.Helper()
		h := newHarness(t)
		dirA := h.p("skill-dirs/a")
		dirB := h.p("skill-dirs/b")
		for _, d := range []string{dirA, dirB} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		link := h.p("skills/demo")
		h.items = []apply.Item{apply.Symlink(link, dirA)}
		h.sync()
		if tgt, err := os.Readlink(link); err != nil || tgt != dirA {
			t.Fatalf("after sync: link -> %q, %v; want %q", tgt, err, dirA)
		}
		return h, link, dirA, dirB
	}

	// The user swaps quiver's link for a link to a different directory: the item is forgotten, not removed,
	// and the user's link stays.
	h, link, _, dirB := setup(t)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dirB, link); err != nil {
		t.Fatal(err)
	}
	h.items = nil
	p := h.plan()
	c := only(t, p)
	if c.Action != apply.ActionForget {
		t.Fatalf("action = %s (err %v), want %s", c.Action, c.Err, apply.ActionForget)
	}
	if !strings.Contains(c.Note, "different link") {
		t.Fatalf("note = %q, want it to mention a different link", c.Note)
	}
	h.apply(p, apply.Options{})
	if tgt, err := os.Readlink(link); err != nil || tgt != dirB {
		t.Fatalf("after apply: link -> %q, %v; want %q", tgt, err, dirB)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("after apply: link missing or not a symlink: %v, %v", fi, err)
	}
	if got := len(h.state().Items); got != 0 {
		t.Fatalf("state.json still records %d items, want 0", got)
	}

	// Contrast: without the swap, the link is quiver's to remove.
	h2, link2, _, _ := setup(t)
	h2.items = nil
	p2 := h2.plan()
	c2 := only(t, p2)
	if c2.Action != apply.ActionRemove {
		t.Fatalf("action = %s (err %v), want %s", c2.Action, c2.Err, apply.ActionRemove)
	}
	h2.apply(p2, apply.Options{})
	if _, err := os.Lstat(link2); !os.IsNotExist(err) {
		t.Fatalf("after apply: link still exists (err %v)", err)
	}
	if got := len(h2.state().Items); got != 0 {
		t.Fatalf("state.json still records %d items, want 0", got)
	}
}

func TestDuplicateEditorNamesRefused(t *testing.T) {
	h := newHarness(t)
	fake := applytest.Fake{Items: func(apply.Env) []apply.Item { return nil }}
	second := newRootedTarget("fake2", applytest.JSONEditor{}, func(apply.Env) []apply.Item { return nil })
	_, err := h.e.Plan(context.Background(), h.env(), []apply.Target{fake, second}, []string{applytest.FakeName, "fake2"})
	if err == nil {
		t.Fatal("Plan accepted two targets with an editor named \"json\"")
	}
	msg := err.Error()
	for _, want := range []string{"fake", "fake2", "json", "config editor"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q doesn't mention %q", msg, want)
		}
	}
}

func TestConfigEditEmptyDocumentRules(t *testing.T) {
	const key = "a"
	value := []byte(`"v"`)

	t.Run("quiver-created file removed with zero-byte editor", func(t *testing.T) {
		h := newHarness(t)
		path := h.p("config.json")
		var items []apply.Item
		tgt := newRootedTarget("nilfake", nilDeleteEditor{}, func(apply.Env) []apply.Item { return items })

		items = []apply.Item{apply.ConfigKey(path, "niljson", key, value)}
		p := h.planWith(tgt)
		if c := only(t, p); c.Action != apply.ActionCreate {
			t.Fatalf("create: action = %s (err %v), want %s", c.Action, c.Err, apply.ActionCreate)
		}
		if res := h.applyRaw(p, apply.Options{}); len(res.Errors()) != 0 {
			t.Fatalf("create errors: %v", res.Errors())
		}
		if got := h.sb.ReadFile(t, path); !strings.Contains(got, `"a"`) {
			t.Fatalf("after create: %q", got)
		}
		st := h.state()
		if len(st.Items) != 1 || !st.Items[0].Created {
			t.Fatalf("state after create: %+v", st.Items)
		}

		items = nil
		p = h.planWith(tgt)
		if c := only(t, p); c.Action != apply.ActionRemove {
			t.Fatalf("remove: action = %s (err %v), want %s", c.Action, c.Err, apply.ActionRemove)
		}
		res := h.applyRaw(p, apply.Options{})
		if errs := res.Errors(); len(errs) != 0 {
			t.Fatalf("remove errors: %v", errs)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("file quiver created wasn't removed: %v", err)
		}
		if got := len(h.state().Items); got != 0 {
			t.Fatalf("state.json records %d items, want 0", got)
		}
	})

	t.Run("user-created file kept, zero-byte editor refused", func(t *testing.T) {
		h := newHarness(t)
		path := h.p("config.json")
		h.sb.WriteFile(t, path, "{}")
		var items []apply.Item
		tgt := newRootedTarget("nilfake", nilDeleteEditor{}, func(apply.Env) []apply.Item { return items })

		items = []apply.Item{apply.ConfigKey(path, "niljson", key, value)}
		p := h.planWith(tgt)
		if res := h.applyRaw(p, apply.Options{}); len(res.Errors()) != 0 {
			t.Fatalf("set errors: %v", res.Errors())
		}
		if got := h.sb.ReadFile(t, path); !strings.Contains(got, `"a"`) {
			t.Fatalf("after set: %q", got)
		}
		st := h.state()
		if len(st.Items) != 1 || st.Items[0].Created {
			t.Fatalf("state after set: %+v", st.Items)
		}

		items = nil
		p = h.planWith(tgt)
		if c := only(t, p); c.Action != apply.ActionRemove {
			t.Fatalf("remove: action = %s (err %v), want %s", c.Action, c.Err, apply.ActionRemove)
		}
		res := h.applyRaw(p, apply.Options{})
		errs := res.Errors()
		if len(errs) == 0 {
			t.Fatal("removing the last key with a zero-byte editor reported no error")
		}
		if !strings.Contains(errs[0].Err.Error(), "empty") {
			t.Fatalf("error = %q, want it to mention empty", errs[0].Err)
		}
		got := h.sb.ReadFile(t, path)
		if !strings.Contains(got, `"a"`) {
			t.Fatalf("file changed despite the error: %q", got)
		}
	})

	t.Run("user-created file kept as empty document", func(t *testing.T) {
		h := newHarness(t)
		path := h.p("config.json")
		h.sb.WriteFile(t, path, "{}")
		var items []apply.Item
		tgt := newRootedTarget("goodfake", applytest.JSONEditor{}, func(apply.Env) []apply.Item { return items })

		items = []apply.Item{apply.ConfigKey(path, "json", key, value)}
		h.applyRaw(h.planWith(tgt), apply.Options{})
		if got := h.sb.ReadFile(t, path); !strings.Contains(got, `"a"`) {
			t.Fatalf("after set: %q", got)
		}
		if st := h.state(); len(st.Items) != 1 || st.Items[0].Created {
			t.Fatalf("state after set: %+v", st.Items)
		}

		items = nil
		p := h.planWith(tgt)
		if c := only(t, p); c.Action != apply.ActionRemove {
			t.Fatalf("remove: action = %s (err %v), want %s", c.Action, c.Err, apply.ActionRemove)
		}
		res := h.applyRaw(p, apply.Options{})
		if errs := res.Errors(); len(errs) != 0 {
			t.Fatalf("remove errors: %v", errs)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("user-created file was removed: %v", err)
		}
		if !strings.Contains(string(got), "{}") {
			t.Fatalf("after remove: %q, want an empty JSON document", got)
		}
		if got := len(h.state().Items); got != 0 {
			t.Fatalf("state.json records %d items, want 0", got)
		}
	})

	t.Run("quiver-created file removed with correct editor", func(t *testing.T) {
		h := newHarness(t)
		path := h.p("config.json")
		var items []apply.Item
		tgt := newRootedTarget("goodfake", applytest.JSONEditor{}, func(apply.Env) []apply.Item { return items })

		items = []apply.Item{apply.ConfigKey(path, "json", key, value)}
		h.applyRaw(h.planWith(tgt), apply.Options{})
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("file wasn't created: %v", err)
		}
		if st := h.state(); len(st.Items) != 1 || !st.Items[0].Created {
			t.Fatalf("state after create: %+v", st.Items)
		}

		items = nil
		p := h.planWith(tgt)
		if c := only(t, p); c.Action != apply.ActionRemove {
			t.Fatalf("remove: action = %s (err %v), want %s", c.Action, c.Err, apply.ActionRemove)
		}
		res := h.applyRaw(p, apply.Options{})
		if errs := res.Errors(); len(errs) != 0 {
			t.Fatalf("remove errors: %v", errs)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("file quiver created wasn't removed: %v", err)
		}
	})
}

func TestEnvRecorded(t *testing.T) {
	h := newHarness(t)
	path := h.p("f.txt")
	other := h.p("other.txt")

	first := true
	var gotPath, gotOther bool
	tgt := applytest.Fake{Items: func(env apply.Env) []apply.Item {
		if !first {
			gotPath = env.Recorded(path)
			gotOther = env.Recorded(other)
		}
		return []apply.Item{apply.File(path, []byte("v"), 0o644)}
	}}
	plan := func() *apply.Plan {
		h.t.Helper()
		h.rev++
		p, err := h.e.Plan(context.Background(), h.env(), []apply.Target{tgt}, []string{applytest.FakeName})
		if err != nil {
			h.t.Fatal(err)
		}
		return p
	}

	h.apply(plan(), apply.Options{})
	first = false
	p := plan()
	if !gotPath {
		t.Error("env.Recorded(path) = false during the next Plan, want true")
	}
	if gotOther {
		t.Error("env.Recorded(other) = true, want false")
	}
	if c := only(t, p); c.Action != apply.ActionNone {
		t.Errorf("second plan: action = %s, want %s", c.Action, apply.ActionNone)
	}
	if (apply.Env{}).Recorded(path) {
		t.Error("apply.Env{}.Recorded(path) = true, want false")
	}
	if (apply.Env{}).Recorded(other) {
		t.Error("apply.Env{}.Recorded(other) = true, want false")
	}
}
