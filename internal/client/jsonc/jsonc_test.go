package jsonc_test

import (
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/jsonc"
)

func set(t *testing.T, doc, key, val string) string {
	t.Helper()
	out, err := jsonc.Editor{}.Set([]byte(doc), key, []byte(val))
	if err != nil {
		t.Fatalf("Set(%q, %s): %v", doc, key, err)
	}
	return string(out)
}

func del(t *testing.T, doc, key string) string {
	t.Helper()
	out, err := jsonc.Editor{}.Delete([]byte(doc), key)
	if err != nil {
		t.Fatalf("Delete(%q, %s): %v", doc, key, err)
	}
	return string(out)
}

func get(t *testing.T, doc, key string) (string, bool) {
	t.Helper()
	v, ok, err := jsonc.Editor{}.Get([]byte(doc), key)
	if err != nil {
		t.Fatalf("Get(%q, %s): %v", doc, key, err)
	}
	return string(v), ok
}

func TestRoundTripPreservesEverything(t *testing.T) {
	doc := "// top\n{\n\t\"theme\": \"dark\", // trailing\n\t/* block */ \"instructions\": [\n\t\t\"~/mine.md\", // mine\n\t],\n}\n"
	if got, _ := get(t, doc, "theme"); got != `"dark"` {
		t.Fatalf("theme = %s", got)
	}
	// Setting theme to the same value changes nothing.
	if out := set(t, doc, "theme", `"dark"`); out != doc {
		t.Fatalf("no-op set changed the doc:\n%s", out)
	}
}

func TestSetArrayMember(t *testing.T) {
	doc := "// top\n{\n  \"theme\": \"dark\", // a comment\n  /* before */\n  \"instructions\": [\n    \"~/mine.md\", // mine\n  ],\n  \"other\": 1\n}\n"
	out := set(t, doc, "instructions[]", `["~/mine.md", "/home/u/.local/share/quiver/rendered/opencode.md"]`)
	want := "// top\n{\n  \"theme\": \"dark\", // a comment\n  /* before */\n  \"instructions\": [\n    \"~/mine.md\", // mine\n    \"/home/u/.local/share/quiver/rendered/opencode.md\",\n  ],\n  \"other\": 1\n}\n"
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	// Idempotent: setting it again changes nothing.
	if again := set(t, out, "instructions[]", `["~/mine.md", "/home/u/.local/share/quiver/rendered/opencode.md"]`); again != out {
		t.Fatalf("second set changed the doc:\n%s", again)
	}
}

func TestSetArrayMemberFormats(t *testing.T) {
	cases := []struct{ name, doc, want string }{
		{
			"no trailing comma, one per line",
			"{\n  \"instructions\": [\n    \"a\"\n  ]\n}\n",
			"{\n  \"instructions\": [\n    \"a\",\n    \"b\"\n  ]\n}\n",
		},
		{
			"inline",
			`{"instructions": ["a"], "x": 1}`,
			`{"instructions": ["a", "b"], "x": 1}`,
		},
		{
			"same line trailing comma",
			"{\n  \"instructions\": [\"a\",]\n}\n",
			"{\n  \"instructions\": [\"a\", \"b\",]\n}\n",
		},
		{
			"one per line trailing comma with comments",
			"{\n  \"instructions\": [\n    \"a\", // mine\n    // about b\n  ]\n}\n",
			"{\n  \"instructions\": [\n    \"a\", // mine\n    // about b\n    \"b\",\n  ]\n}\n",
		},
		{
			"empty inline",
			`{"instructions": []}`,
			`{"instructions": ["b"]}`,
		},
		{
			"empty on lines",
			"{\n  \"instructions\": [\n  ]\n}\n",
			"{\n  \"instructions\": [\n    \"b\"\n  ]\n}\n",
		},
		{
			"multi-line array in one line object",
			"{\n  \"a\": 1,\n  \"instructions\": [\n    \"a\"\n  ]\n}\n",
			"{\n  \"a\": 1,\n  \"instructions\": [\n    \"a\",\n    \"b\"\n  ]\n}\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if out := set(t, c.doc, "instructions[]", `["b"]`); out != c.want {
				t.Fatalf("got:\n%q\nwant:\n%q", out, c.want)
			}
		})
	}
}

func TestSetMissingMember(t *testing.T) {
	doc := "// mine\n{\n  \"theme\": \"dark\" // comment\n}\n"
	out := set(t, doc, "instructions[]", `["/x/opencode.md"]`)
	want := "// mine\n{\n  \"theme\": \"dark\", // comment\n  \"instructions\": [\"/x/opencode.md\"]\n}\n"
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	// Empty file and empty object.
	if got := set(t, "", "instructions[]", `["/x"]`); got != "{\"instructions\": [\"/x\"]}\n" {
		t.Fatalf("empty doc: %q", got)
	}
	if got := set(t, "{}\n", "instructions[]", `["/x"]`); got != "{\"instructions\": [\"/x\"]}\n" {
		t.Fatalf("empty object: %q", got)
	}
	if got := set(t, "{\n}\n", "instructions[]", `["/x"]`); got != "{\n  \"instructions\": [\"/x\"]\n}\n" {
		t.Fatalf("empty object on lines: %q", got)
	}
	if got := set(t, `{"theme":"dark"}`, "instructions[]", `["/x"]`); got != `{"theme":"dark", "instructions": ["/x"]}` {
		t.Fatalf("inline: %q", got)
	}
}

func TestDeleteLastEntryRemovesWholeMemberLikeAFileQuiverCreated(t *testing.T) {
	doc := "// mine\n{\n  \"theme\": \"dark\"\n}\n"
	// Quiver adds the member, then removing it gives back the user's file.
	added := set(t, doc, "instructions[]", `["/x"]`)
	added = set(t, added, "instructions[]", `["/y"]`)
	if got := del(t, added, "instructions"); got != doc {
		t.Fatalf("delete member: got %q, want %q", got, doc)
	}
}

func TestDeleteElement(t *testing.T) {
	doc := "{\n  \"instructions\": [\n    \"~/mine.md\",\n    \"/q/opencode.md\"\n  ]\n}\n"
	if got := del(t, doc, "instructions.#1"); got != "{\n  \"instructions\": [\n    \"~/mine.md\"\n  ]\n}\n" {
		t.Fatalf("got %q", got)
	}
	if got := del(t, doc, "instructions.#0"); got != "{\n  \"instructions\": [\n    \"/q/opencode.md\"\n  ]\n}\n" {
		t.Fatalf("first: got %q", got)
	}
	only := set(t, doc, "instructions[]", `["/q/opencode.md"]`) // no-op, already there
	if got := del(t, only, "instructions.#1"); got != "{\n  \"instructions\": [\n    \"~/mine.md\"\n  ]\n}\n" {
		t.Fatalf("last without trailing comma: got %q", got)
	}
	trailing := "{\n  \"instructions\": [\n    \"~/mine.md\",\n    \"/q/opencode.md\",\n  ]\n}\n"
	if got := del(t, trailing, "instructions.#1"); got != "{\n  \"instructions\": [\n    \"~/mine.md\",\n  ]\n}\n" {
		t.Fatalf("last with trailing comma: got %q", got)
	}
	// Nested: a member of an object in an array.
	nested := "{\n  \"list\": [\n    {\"name\": \"a\", \"keep\": 1},\n    {\"name\": \"b\"}\n  ]\n}\n"
	if got := del(t, nested, "list.#1.name"); strings.Contains(got, `"name": "b"`) || !strings.Contains(got, `"name": "a"`) {
		t.Fatalf("nested: got %q", got)
	}
	inline := `{"a": [1, 2, 3], "b": 4}`
	if got := del(t, inline, "a.#1"); got != `{"a": [1, 3], "b": 4}` {
		t.Fatalf("inline: got %q", got)
	}
	if got := del(t, inline, "a.#2"); got != `{"a": [1, 2], "b": 4}` {
		t.Fatalf("inline last: got %q", got)
	}
}

func TestDeleteMissingIsNoop(t *testing.T) {
	doc := "{\n  \"a\": 1\n}\n"
	for _, k := range []string{"instructions", "a.b", "a.#0", "list.#3"} {
		if got := del(t, doc, k); got != doc {
			t.Errorf("Delete(%s) = %q", k, got)
		}
	}
}

func TestGet(t *testing.T) {
	doc := "{\n  \"instructions\": [\"~/a.md\", \"~/b.md\"],\n  \"a\": {\"x\": 1, \"y\": [true, null]}\n}\n"
	for k, want := range map[string]string{
		"instructions":    `["~/a.md","~/b.md"]`,
		"instructions.#1": `"~/b.md"`,
		"a":               `{"x":1,"y":[true,null]}`,
		"a.y.#0":          `true`,
		"a.x":             `1`,
	} {
		got, ok := get(t, doc, k)
		if !ok || got != want {
			t.Errorf("Get(%s) = %s, %v; want %s", k, got, ok, want)
		}
	}
	for _, k := range []string{"nope", "a.nope", "a.y.#2", "instructions.#2", "a.x.b"} {
		if _, ok := get(t, doc, k); ok {
			t.Errorf("Get(%s) reported a value", k)
		}
	}
	if _, ok := get(t, "", "instructions"); ok {
		t.Error("Get on an empty doc found something")
	}
}

func TestKindConflicts(t *testing.T) {
	// A string where an array belongs: an error, the value untouched.
	if _, err := (jsonc.Editor{}).Set([]byte(`{"instructions": "~/AGENTS.md"}`), "instructions[]", []byte(`["/x"]`)); err == nil || !strings.Contains(err.Error(), "isn't an array") {
		t.Fatalf("err = %v", err)
	}
	// Not an object on the way.
	if _, err := (jsonc.Editor{}).Set([]byte(`{"mcp": "x"}`), "mcp.servers", []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "not an object") {
		t.Fatalf("err = %v", err)
	}
	// Not JSON at all: reported, never overwritten.
	if _, err := (jsonc.Editor{}).Set([]byte("{not json"), "instructions[]", []byte(`["/x"]`)); err == nil {
		t.Fatal("broken file accepted")
	}
	// Setting an array member to a non-array.
	if _, err := (jsonc.Editor{}).Set([]byte("{}"), "instructions[]", []byte(`"x"`)); err == nil {
		t.Fatal("non-array accepted for a list member")
	}
}

func TestCanonical(t *testing.T) {
	a, err := jsonc.Editor{}.Canonical([]byte(`{"b": 1, "a": 2}`))
	b, _ := jsonc.Editor{}.Canonical([]byte(`{"a":2,"b":1}`))
	if err != nil || string(a) != string(b) || string(a) != `{"a":2,"b":1}` {
		t.Fatalf("canonical: %s %s %v", a, b, err)
	}
	if _, err := (jsonc.Editor{}).Canonical([]byte("nope")); err == nil {
		t.Fatal("accepted non-JSON")
	}
}

func TestSetNestedCreatesObjects(t *testing.T) {
	doc := "{\n  \"theme\": \"dark\"\n}\n"
	out := set(t, doc, "mcp.servers.hub", `{"type":"remote"}`)
	want := "{\n  \"theme\": \"dark\",\n  \"mcp\": {\"servers\": {\"hub\": {\"type\":\"remote\"}}}\n}\n"
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	out = set(t, doc, "mcp.servers.hub[]", `["a"]`)
	want = "{\n  \"theme\": \"dark\",\n  \"mcp\": {\"servers\": {\"hub\": [\"a\"]}}\n}\n"
	if out != want {
		t.Fatalf("list: got:\n%s\nwant:\n%s", out, want)
	}
}

func TestMoreEdgeCases(t *testing.T) {
	// CRLF line endings are kept.
	doc := "{\r\n  \"a\": 1\r\n}\r\n"
	if got := set(t, doc, "b[]", `["x"]`); got != "{\r\n  \"a\": 1,\r\n  \"b\": [\"x\"]\r\n}\r\n" {
		t.Fatalf("crlf: %q", got)
	}
	// A value containing a comma or a closing brace in a string is fine.
	doc = `{"a": "x, }", "instructions": ["a,b"]}`
	if got := set(t, doc, "instructions[]", `["c}d"]`); got != `{"a": "x, }", "instructions": ["a,b", "c}d"]}` {
		t.Fatalf("strings: %q", got)
	}
	// Duplicate keys: the last one wins, like JSON.parse.
	doc = `{"a": 1, "a": {"x": 2}}`
	if v, ok := get(t, doc, "a.x"); !ok || v != `2` {
		t.Fatalf("dup: %v %s", ok, v)
	}
	// A block comment with a quote or brace inside doesn't confuse the bracket scan.
	doc = "{\n  /* \" } */\n  \"a\": 1\n}\n"
	if got := set(t, doc, "b", `2`); got != "{\n  /* \" } */\n  \"a\": 1,\n  \"b\": 2\n}\n" {
		t.Fatalf("comment: %q", got)
	}
	// Set on an element past the end is an error; on the next one it appends.
	if _, err := (jsonc.Editor{}).Set([]byte(`{"a": [1]}`), "a.#3", []byte(`9`)); err == nil || !strings.Contains(err.Error(), "past the end") {
		t.Fatalf("err = %v", err)
	}
	if got := set(t, `{"a": [1]}`, "a.#1", `2`); got != `{"a": [1, 2]}` {
		t.Fatalf("append element: %q", got)
	}
	// Set on an element replaces it in place.
	if got := set(t, `{"a": [1, 2]  , "b": 3}`, "a.#1", `9`); got != `{"a": [1, 9]  , "b": 3}` {
		t.Fatalf("replace element: %q", got)
	}
	// A top-level array is refused.
	if _, _, err := (jsonc.Editor{}).Get([]byte(`[1]`), "a"); err == nil {
		t.Fatal("accepted a top-level array")
	}
}
