package jsonc_test

import (
	"strings"
	"testing"

	"github.com/tailscale/hujson"

	"github.com/zeyrie/quiver/internal/client/jsonc"
)

const ours = "/q/opencode.md"

// owned is the editor OpenCode uses: only the rendered file's entry is quiver's.
var owned = jsonc.Editor{Owned: func(v string) bool { return v == ours }}

func mustParse(t *testing.T, doc []byte) {
	t.Helper()
	if _, err := hujson.Parse(doc); err != nil {
		t.Fatalf("result isn't valid JSONC (%v):\n%s", err, doc)
	}
}

// Comments between a value and its comma, after a trailing comma, and inside arrays (review B1).
func TestDeleteAroundComments(t *testing.T) {
	cases := []struct {
		name, doc, key, want string
		ed                   jsonc.Editor
	}{
		{
			"block comment between an owned element and its comma: it stays",
			`{"instructions": ["/q/opencode.md" /* c */, "u"]}`, "instructions[]",
			`{"instructions": [/* c */ "u"]}`, owned,
		},
		{
			"block comment between a member's value and its comma: it stays on a line of its own",
			"{\n \"a\": 1,\n \"b\": 2 /* c */,\n \"c\": 3\n}\n", "b",
			"{\n \"a\": 1,\n /* c */\n \"c\": 3\n}\n", jsonc.Editor{},
		},
		{
			"block comment after the whole instructions member: it stays",
			`{"instructions": ["/q/opencode.md"] /* x */, "a": 1}`, "instructions[]",
			`{/* x */ "a": 1}`, owned,
		},
		{
			"block comment after a trailing comma, inline",
			`{"a": 1, "b": 2, /* c */}`, "b",
			`{"a": 1, /* c */}`, jsonc.Editor{},
		},
		{
			"block comment after a trailing comma, on the member's line: it stays on a line of its own",
			"{\n  \"a\": 1,\n  \"b\": 2, /* c */\n}\n", "b",
			"{\n  \"a\": 1,\n  /* c */\n}\n", jsonc.Editor{},
		},
		{
			"a commented-out entry in the array stays (only the element goes)",
			"{\n  \"instructions\": [\n    // \"~/old-rules.md\",\n    \"/q/opencode.md\"\n  ]\n}\n", "instructions[]",
			"{\n  \"instructions\": [\n    // \"~/old-rules.md\",\n  ]\n}\n", owned,
		},
		{
			"a line element's trailing comment stays on a line of its own; the user's stays",
			"{\n  \"instructions\": [\n    \"u\", // mine\n    \"/q/opencode.md\" // quiver's\n  ]\n}\n", "instructions[]",
			"{\n  \"instructions\": [\n    \"u\" // mine\n    // quiver's\n  ]\n}\n", owned,
		},
		{
			"first element with a trailing comment",
			"{\n  \"instructions\": [\n    \"/q/opencode.md\", // quiver's\n    \"u\" // mine\n  ]\n}\n", "instructions[]",
			"{\n  \"instructions\": [\n    // quiver's\n    \"u\" // mine\n  ]\n}\n", owned,
		},
		{
			"whole member with a trailing comment; the comma before it goes, both comments stay",
			"{\n  \"x\": 1, // keep\n  \"instructions\": [\"/q/opencode.md\"] // quiver's\n}\n", "instructions[]",
			"{\n  \"x\": 1 // keep\n  // quiver's\n}\n", owned,
		},
		{
			"a block comment after the item keeps its line ending (CRLF)",
			"{\r\n  \"a\": 1,\r\n  \"b\": 2, /* c */\r\n  \"d\": 3\r\n}\r\n", "b",
			"{\r\n  \"a\": 1,\r\n  /* c */\r\n  \"d\": 3\r\n}\r\n", jsonc.Editor{},
		},
		{
			"a comment after the only member: the object isn't empty any more",
			"{\n  \"instructions\": [\"/q/opencode.md\"] // why\n}\n", "instructions[]",
			"{\n  // why\n}\n", owned,
		},
		{
			"line comment in an inline array",
			"{\"instructions\": [ // c\n  \"u\", \"/q/opencode.md\"]}", "instructions[]",
			"{\"instructions\": [ // c\n  \"u\"]}", owned,
		},
		{
			"comments before and after the comma on the removed line both stay, in order",
			"{\n  \"a\": 1,\n  \"b\": 2 /* pre */, // post\n  \"c\": 3\n}\n", "b",
			"{\n  \"a\": 1,\n  /* pre */ // post\n  \"c\": 3\n}\n", jsonc.Editor{},
		},
		{
			"a line comment before the comma gets its own line, then the comment after it",
			"{\n  \"a\": 1,\n  \"b\": 2 // pre\n  , /* post */\n  \"c\": 3\n}\n", "b",
			"{\n  \"a\": 1,\n  // pre\n  /* post */\n  \"c\": 3\n}\n", jsonc.Editor{},
		},
		{
			"trailing spaces after a kept comment go, the CR stays",
			"{\r\n  \"a\": 1,\r\n  \"b\": 2, // post   \r\n  \"c\": 3\r\n}\r\n", "b",
			"{\r\n  \"a\": 1,\r\n  // post\r\n  \"c\": 3\r\n}\r\n", jsonc.Editor{},
		},
		{
			"inline, a line comment before the comma: a line break follows it",
			"{\"a\": 1, \"b\": 2 // c\n, \"d\": 3}", "b",
			"{\"a\": 1, // c\n\"d\": 3}", jsonc.Editor{},
		},
		{
			"inline last item with a trailing comma and a comment before it",
			`{"instructions": ["u", "/q/opencode.md" /* c */,]}`, "instructions[]",
			`{"instructions": ["u", /* c */]}`, owned,
		},
		{
			"inline last item with a trailing comma and a line comment before it",
			"{\"a\": 1, \"b\": 2 // c\n,}", "b",
			"{\"a\": 1, // c\n}", jsonc.Editor{},
		},
		{
			"several owned entries among the user's",
			`{"instructions": ["/q/opencode.md", "u", "/q/opencode.md", "v"]}`, "instructions[]",
			`{"instructions": ["u", "v"]}`, owned,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := c.ed.Delete([]byte(c.doc), c.key)
			if err != nil {
				t.Fatal(err)
			}
			mustParse(t, out)
			if string(out) != c.want {
				t.Fatalf("got:\n%q\nwant:\n%q", out, c.want)
			}
		})
	}
}

// Owned decides what Get sees and what Delete removes (direct table test).
func TestOwnedGetAndDelete(t *testing.T) {
	cases := []struct {
		name, doc string
		get       string // canonical Get of instructions[]; "" = not found
		want      string // after Delete
	}{
		{"missing member", `{"a": 1}`, "", `{"a": 1}`},
		{"empty array", `{"instructions": []}`, "", `{"instructions": []}`},
		{"only the user's", `{"instructions": ["u"]}`, "", `{"instructions": ["u"]}`},
		{"only quiver's", `{"a": 1, "instructions": ["/q/opencode.md"]}`, `["/q/opencode.md"]`, `{"a": 1}`},
		{"mixed", `{"instructions": ["u", "/q/opencode.md"]}`, `["/q/opencode.md"]`, `{"instructions": ["u"]}`},
		{"non-string elements are the user's", `{"instructions": [1, {"x": "/q/opencode.md"}, "/q/opencode.md"]}`, `["/q/opencode.md"]`, `{"instructions": [1, {"x": "/q/opencode.md"}]}`},
		{"only quiver's with a comment inside", "{\"instructions\": [\"/q/opencode.md\" /* why */]}", `["/q/opencode.md"]`, "{\"instructions\": [ /* why */]}"},
		{"not an array: left alone", `{"instructions": "x"}`, "", `{"instructions": "x"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v, ok, err := owned.Get([]byte(c.doc), "instructions[]")
			if err != nil {
				t.Fatal(err)
			}
			if got := string(v); (c.get == "" && ok) || (c.get != "" && (!ok || got != c.get)) {
				t.Fatalf("Get = %s, %v; want %q", v, ok, c.get)
			}
			out, err := owned.Delete([]byte(c.doc), "instructions[]")
			if err != nil {
				t.Fatal(err)
			}
			mustParse(t, out)
			if string(out) != c.want {
				t.Fatalf("Delete:\n%q\nwant:\n%q", out, c.want)
			}
		})
	}
}

// Set then Delete gives back the user's file byte for byte, whatever its layout.
func TestSetThenDeleteIsIdentity(t *testing.T) {
	for _, doc := range []string{
		`{"instructions": ["u" /* c */]}`,
		"{\"instructions\": [ // c\n  \"u\"]}",
		"{\n  \"instructions\": [\n    \"u\"\n  ]\n}\n",
		"{\n  \"instructions\": [\n    \"u\",\n  ]\n}\n",
		"{\n  \"instructions\": [\n    \"u\", // mine\n  ]\n}\n",
		`{"instructions": [/* c */]}`,
		"{}",
		"{\n  // c\n}",
		"{\n  \"a\": 1 // c\n}",
		"// top\n{\n\t\"a\": 1,\n}\n",
		"{\r\n  \"a\": 1\r\n}\r\n",
	} {
		set, err := owned.Set([]byte(doc), "instructions[]", []byte(`["`+ours+`"]`))
		if err != nil {
			t.Fatalf("Set(%q): %v", doc, err)
		}
		mustParse(t, set)
		out, err := owned.Delete(set, "instructions[]")
		if err != nil {
			t.Fatalf("Delete(%q): %v", set, err)
		}
		if string(out) != doc {
			t.Errorf("set then delete changed the file:\n%q\n→ %q\n→ %q", doc, set, out)
		}
	}
}

// Appending to an array whose first line holds the bracket and a comment indents the new element once.
func TestAppendAfterCommentedBracketIndentsOnce(t *testing.T) {
	out := set(t, "{\"instructions\": [ // c\n  \"u\"]}", "instructions[]", `["/x"]`)
	if want := "{\"instructions\": [ // c\n  \"u\",\n  \"/x\"]}"; out != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

// Removing the last member leaves an empty object, never zero bytes (review B2); Empty tells them apart.
func TestDeleteLastMemberAndEmpty(t *testing.T) {
	cases := []struct {
		doc, want string
		empty     bool
	}{
		{`{"instructions": ["/q/opencode.md"]}` + "\n", "{}\n", true},
		{"{\n  \"instructions\": [\"/q/opencode.md\"]\n}\n", "{\n}\n", true},
		// Comments the user added are content: the file isn't empty and nothing is thrown away.
		{"{\n  // mine\n  \"instructions\": [\"/q/opencode.md\"]\n}\n", "{\n  // mine\n}\n", false},
		{"// mine\n{\"instructions\": [\"/q/opencode.md\"]}\n", "// mine\n{}\n", false},
		{"{\"instructions\": [\"/q/opencode.md\"]}\n// after\n", "{}\n// after\n", false},
	}
	for _, c := range cases {
		out, err := owned.Delete([]byte(c.doc), "instructions[]")
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != c.want {
			t.Errorf("Delete(%q) = %q, want %q", c.doc, out, c.want)
		}
		if got := owned.Empty(out); got != c.empty {
			t.Errorf("Empty(%q) = %v, want %v", out, got, c.empty)
		}
	}
	for doc, want := range map[string]bool{"": true, "  \n": true, "{}": true, " { } \n": true, "{/**/}": false, `{"a":1}`: false, "[]": false, "{": false} {
		if got := (jsonc.Editor{}).Empty([]byte(doc)); got != want {
			t.Errorf("Empty(%q) = %v, want %v", doc, got, want)
		}
	}
}

// A byte order mark isn't JSONC: the file is refused (reported, never rewritten).
func TestBOMRefused(t *testing.T) {
	doc := []byte("\ufeff{\"instructions\": [\"u\"]}")
	if _, _, err := owned.Get(doc, "instructions[]"); err == nil {
		t.Error("Get accepted a BOM")
	}
	if _, err := owned.Set(doc, "instructions[]", []byte(`["`+ours+`"]`)); err == nil {
		t.Error("Set accepted a BOM")
	}
	if _, err := owned.Delete(doc, "instructions[]"); err == nil {
		t.Error("Delete accepted a BOM")
	}
}

// The safety net refuses anything that doesn't parse as a JSONC object.
func TestCheckedRefusesInvalidResults(t *testing.T) {
	for _, out := range []string{`{"a": 1,, "b": 2}`, `{"a": 1 /* x */ "b": 2}`, `[1]`, `{`} {
		got, err := jsonc.Checked("k", []byte(out))
		if err == nil || got != nil {
			t.Errorf("Checked(%q) = %q, %v", out, got, err)
		} else if !strings.Contains(err.Error(), "nothing was written") {
			t.Errorf("error doesn't say nothing was written: %v", err)
		}
	}
	if got, err := jsonc.Checked("k", []byte(`{"a": 1}`)); err != nil || string(got) != `{"a": 1}` {
		t.Errorf("valid result refused: %q %v", got, err)
	}
}
