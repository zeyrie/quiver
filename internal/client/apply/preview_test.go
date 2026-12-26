package apply_test

import (
	"os"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/apply/applytest"
)

// Preview says a file is removed (after is nil) exactly when apply removes it: removing the last key of a
// config file quiver created. A file the user created keeps its empty document, in the preview and on disk
// (QVR-34).
func TestPreviewOfRemovingTheLastKey(t *testing.T) {
	for _, userMade := range []bool{false, true} {
		name := map[bool]string{false: "quiver created the file", true: "the user created the file"}[userMade]
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			path := h.p("config.json")
			if userMade {
				h.sb.WriteFile(t, path, "{}")
			}
			var items []apply.Item
			tgt := newRootedTarget("goodfake", applytest.JSONEditor{}, func(apply.Env) []apply.Item { return items })
			items = []apply.Item{apply.ConfigKey(path, "json", "a", []byte(`"v"`))}
			h.applyRaw(h.planWith(tgt), apply.Options{})

			items = nil
			p := h.planWith(tgt)
			c := only(t, p)
			if c.Action != apply.ActionRemove {
				t.Fatalf("action = %s, want %s", c.Action, apply.ActionRemove)
			}
			before, after, err := h.e.Preview(c)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(before), `"a"`) {
				t.Fatalf("before = %q", before)
			}
			if userMade {
				if after == nil || strings.Contains(string(after), `"a"`) || !strings.Contains(string(after), "{}") {
					t.Fatalf("after = %q (nil %v), want the empty document", after, after == nil)
				}
			} else if after != nil {
				t.Fatalf("after = %q, want nil: apply removes the file", after)
			}

			if errs := h.applyRaw(p, apply.Options{}).Errors(); len(errs) != 0 {
				t.Fatal(errs)
			}
			_, serr := os.Stat(path)
			if gone := os.IsNotExist(serr); gone != (after == nil) {
				t.Fatalf("preview said removed = %v, apply removed = %v (%v)", after == nil, gone, serr)
			}
		})
	}
}

// A config edit that keeps other keys previews the edited file, never nil.
func TestPreviewOfRemovingOneOfTwoKeys(t *testing.T) {
	h := newHarness(t)
	path := h.p("config.json")
	var items []apply.Item
	tgt := newRootedTarget("goodfake", applytest.JSONEditor{}, func(apply.Env) []apply.Item { return items })
	items = []apply.Item{
		apply.ConfigKey(path, "json", "a", []byte(`"v"`)),
		apply.ConfigKey(path, "json", "b", []byte(`"w"`)),
	}
	h.applyRaw(h.planWith(tgt), apply.Options{})
	items = items[:1]
	p := h.planWith(tgt)
	for _, c := range p.Changes {
		if c.Action != apply.ActionRemove {
			continue
		}
		_, after, err := h.e.Preview(c)
		if err != nil {
			t.Fatal(err)
		}
		if after == nil || !strings.Contains(string(after), `"a"`) || strings.Contains(string(after), `"b"`) {
			t.Fatalf("after = %q (nil %v)", after, after == nil)
		}
		return
	}
	t.Fatal("no remove change planned")
}

// Preview's nil means "no such path": a new empty file has a nil before and an empty, non-nil after (so
// `quiver diff` doesn't show it as removed); a new config file has a nil before; an existing empty file has
// an empty, non-nil before (QVR-34).
func TestPreviewNilMeansNoPath(t *testing.T) {
	h := newHarness(t)
	emptyFile, newConfig, emptyConfig := h.p("empty.txt"), h.p("new.json"), h.p("empty.json")
	h.sb.WriteFile(t, emptyConfig, "")
	tgt := newRootedTarget("goodfake", applytest.JSONEditor{}, func(apply.Env) []apply.Item {
		return []apply.Item{
			apply.File(emptyFile, nil, 0o644),
			apply.ConfigKey(newConfig, "json", "a", []byte(`"v"`)),
			apply.ConfigKey(emptyConfig, "json", "a", []byte(`"v"`)),
		}
	})
	p := h.planWith(tgt)
	seen := 0
	for _, c := range p.Changes {
		before, after, err := h.e.Preview(c)
		if err != nil {
			t.Fatal(err)
		}
		switch c.Item.Path {
		case emptyFile:
			if before != nil || after == nil || len(after) != 0 {
				t.Errorf("new empty file: before %q (nil %v), after %q (nil %v)", before, before == nil, after, after == nil)
			}
		case newConfig:
			if before != nil || after == nil {
				t.Errorf("new config file: before %q (nil %v), after nil %v", before, before == nil, after == nil)
			}
		case emptyConfig:
			if before == nil || len(before) != 0 || after == nil {
				t.Errorf("existing empty config file: before %q (nil %v), after nil %v", before, before == nil, after == nil)
			}
		default:
			continue
		}
		seen++
	}
	if seen != 3 {
		t.Fatalf("saw %d of the 3 changes", seen)
	}
}
