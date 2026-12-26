package jsonc_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/tailscale/hujson"

	"github.com/zeyrie/quiver/internal/client/jsonc"
)

// Paths for FuzzStale: the rendered file now, and two stale ones state.json still records (QVR-32).
const (
	newPath   = "/new/rendered/opencode.md"
	oldPath   = "/old/rendered/opencode.md"
	olderPath = "/older/rendered/opencode.md"
)

var staleOwned = jsonc.Editor{Owned: func(v string) bool { return v == newPath || v == oldPath || v == olderPath }}

// FuzzStale checks Set's replacement of quiver's stale entries (replaceStale) on any parseable document: the
// result parses and the safety net never triggers; Get then sees only the new path; the user's elements of the
// array stay byte for byte and in order; the other members and the text around the object stay; and a second
// Set changes nothing.
//
// inject puts stale (or new) entries into the document's instructions array before the edit, so the fuzzer
// reaches replaceStale often: its bits pick, for up to three insertions, the path and the position.
func FuzzStale(f *testing.F) {
	seeds := []string{
		`{"instructions": ["/old/rendered/opencode.md"]}`,
		"{\n  \"instructions\": [\n    \"~/mine.md\", // mine\n    \"/old/rendered/opencode.md\", // quiver's\n  ],\n}\n",
		"{\n  \"instructions\": [\n    \"/older/rendered/opencode.md\",\n    \"u\",\n    \"/old/rendered/opencode.md\"\n  ]\n}\n",
		`{"instructions": ["/new/rendered/opencode.md", "/old/rendered/opencode.md", "u"]}`,
		`{"instructions": ["/old/rendered/opencode.md" /* c */, "u" /* d */], "a": 1}`,
		"// mine\n{\"instructions\": [\n  // c\n  \"/old/rendered/opencode.md\" // q\n]} // after\n",
		`{"instructions": [/* c */], "theme": "dark"}`,
		`{"instructions": ["\/old\/rendered\/opencode.md", 1, {"x": "/old/rendered/opencode.md"}]}`,
		`{"instructions": ["/old/rendered/opencode.md"], "instructions": ["u", "/older/rendered/opencode.md"]}`,
		`{"instructions": "x"}`,
		"{\r\n  \"instructions\": [\r\n    \"u\",\r\n    \"/old/rendered/opencode.md\"\r\n  ]\r\n}\r\n",
		`{"a": 1}`,
		"{}",
	}
	for _, s := range seeds {
		f.Add([]byte(s), uint16(0))
		f.Add([]byte(s), uint16(0b1_01_1_10_0_11))
	}
	value := []byte(`["` + newPath + `"]`)
	f.Fuzz(func(t *testing.T, doc []byte, inject uint16) {
		root, err := hujson.Parse(doc)
		if err != nil {
			return
		}
		if _, ok := root.Value.(*hujson.Object); !ok {
			return
		}
		if injectStale(&root, inject) {
			doc = root.Pack()
			if root, err = hujson.Parse(doc); err != nil {
				t.Fatalf("test bug: injected document doesn't parse: %v", err)
			}
		}

		out, err := staleOwned.Set(doc, "instructions[]", value)
		if err != nil {
			if out != nil {
				t.Fatalf("error with bytes returned: %v", err)
			}
			if strings.Contains(err.Error(), "bug in quiver") {
				t.Fatalf("the safety net caught an invalid edit: %v\n%q", err, doc)
			}
			return // refused (instructions isn't an array, say)
		}
		after, err := hujson.Parse(out)
		if err != nil {
			t.Fatalf("Set made the document invalid (%v):\n%q\n→ %q", err, doc, out)
		}

		got, ok, err := staleOwned.Get(out, "instructions[]")
		if err != nil || !ok || string(got) != string(value) {
			t.Fatalf("Get after Set = %s %v %v, want only the new path\n%q\n→ %q", got, ok, err, doc, out)
		}

		// The user's elements of the (last) instructions array: byte for byte, in order.
		if in, outEls := userElements(doc, root), userElements(out, after); !equalStrings(in, outEls) {
			t.Fatalf("user's elements changed: %q → %q\n%q\n→ %q", in, outEls, doc, out)
		}

		// Every other member is unchanged and in order; so is the text before and after the object.
		nIn, nOut := count(root, "instructions"), count(after, "instructions")
		if want, have := members(doc, root, "instructions", nIn > 0), members(out, after, "instructions", nOut > 0); !equalStrings(want, have) {
			t.Fatalf("members changed: %q → %q\n%q\n→ %q", want, have, doc, out)
		}
		if !bytes.Equal(root.BeforeExtra, after.BeforeExtra) || !bytes.Equal(root.AfterExtra, after.AfterExtra) {
			t.Fatalf("text around the object changed:\n%q\n→ %q", doc, out)
		}

		again, err := staleOwned.Set(out, "instructions[]", value)
		if err != nil || !bytes.Equal(again, out) {
			t.Fatalf("second Set changed the document (%v):\n%q\n→ %q", err, out, again)
		}
	})
}

// injectStale inserts up to three string entries into the last instructions array of root: for each, bit 0
// says whether to insert, bits 1-2 pick the path (old, older, new, old again) and the next two bits the position.
func injectStale(root *hujson.Value, bits uint16) bool {
	obj := root.Value.(*hujson.Object)
	arr := (*hujson.Array)(nil)
	for i := len(obj.Members) - 1; i >= 0; i-- {
		if obj.Members[i].Name.Value.(hujson.Literal).String() == "instructions" {
			arr, _ = obj.Members[i].Value.Value.(*hujson.Array)
			break
		}
	}
	if arr == nil {
		return false
	}
	changed := false
	for range 3 {
		insert, which, pos := bits&1 == 1, int(bits>>1)&3, int(bits>>3)&3
		bits >>= 5
		if !insert {
			continue
		}
		path := []string{oldPath, olderPath, newPath, oldPath}[which]
		el := hujson.Value{Value: hujson.String(path)}
		at := pos % (len(arr.Elements) + 1)
		arr.Elements = append(arr.Elements[:at], append([]hujson.Value{el}, arr.Elements[at:]...)...)
		changed = true
	}
	return changed
}

// userElements returns the raw text of the elements of the last instructions array that aren't quiver's.
func userElements(doc []byte, root hujson.Value) []string {
	obj := root.Value.(*hujson.Object)
	for i := len(obj.Members) - 1; i >= 0; i-- {
		m := obj.Members[i]
		if m.Name.Value.(hujson.Literal).String() != "instructions" {
			continue
		}
		arr, ok := m.Value.Value.(*hujson.Array)
		if !ok {
			return nil
		}
		var out []string
		for _, el := range arr.Elements {
			if lit, ok := el.Value.(hujson.Literal); ok && lit.Kind() == '"' &&
				(lit.String() == newPath || lit.String() == oldPath || lit.String() == olderPath) {
				continue
			}
			out = append(out, string(doc[el.StartOffset:el.EndOffset]))
		}
		return out
	}
	return nil
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
