package jsonc_test

import (
	"bytes"
	"crypto/sha256"
	"strings"
	"testing"

	"github.com/tailscale/hujson"
)

// FuzzEdit checks the editor's two promises on any parseable document: the result of Set or Delete of
// quiver's instructions entry (or of Delete of any top-level member) still parses, and the members it didn't
// edit are byte-for-byte what they were, in the same order, with the text before the top-level object.
//
// op picks the edit: 0 Set instructions[], 1 Delete instructions[] (owned), 2 Set then Delete, 3 Delete the
// top-level member at index idx.
func FuzzEdit(f *testing.F) {
	seeds := []string{
		// Review B1: block comments between a value and its comma, after a trailing comma.
		`{"instructions": ["/q/opencode.md" /* c */, "u"]}`,
		"{\n \"a\": 1,\n \"b\": 2 /* c */,\n \"c\": 3\n}\n",
		`{"instructions": ["/q/opencode.md"] /* x */, "a": 1}`,
		`{"a": 1, "b": 2, /* c */}`,
		"{\n  \"a\": 1,\n  \"b\": 2, /* c */\n}\n",
		// Review B2: comments in an object that ends up empty.
		"{\n  // mine\n  \"instructions\": [\"/q/opencode.md\"]\n}\n",
		"// mine\n{\"instructions\": [\"/q/opencode.md\"]}\n",
		// Comments and layouts in arrays.
		"{\n  \"instructions\": [\n    // \"~/old-rules.md\",\n    \"/q/opencode.md\"\n  ]\n}\n",
		"{\n  \"instructions\": [\n    \"u\", // mine\n    \"/q/opencode.md\" // quiver's\n  ]\n}\n",
		`{"instructions": ["u" /* c */]}`,
		"{\"instructions\": [ // c\n  \"u\"]}",
		"{\n  \"instructions\": [\n    \"u\",\n  ],\n}\n",
		`{"instructions": [/* c */]}`,
		`{"instructions": "x", "a": [1, {"b": 2}]}`,
		`{"a": 1, "a": 2, "instructions": [], "instructions": ["/q/opencode.md"]}`,
		"{\r\n  \"a\": 1 // c\r\n}\r\n",
		"{}",
		"",
	}
	for _, s := range seeds {
		for op := range uint8(4) {
			f.Add([]byte(s), op, uint8(0))
		}
	}
	f.Add([]byte("{\n \"a\": 1,\n \"b\": 2 /* c */,\n \"c\": 3\n}\n"), uint8(3), uint8(1))

	value := []byte(`["` + ours + `"]`)
	f.Fuzz(func(t *testing.T, doc []byte, op, idx uint8) {
		// A token that breaks parsing (unquoted, or followed by a stray character): the parse error that
		// every operation returns must not quote it either.
		for _, broken := range embedBrokenToken(doc) {
			if _, err := owned.Set(broken.doc, "instructions[]", value); err != nil {
				assertNoToken(t, broken.tok, err)
			}
			if _, err := owned.Delete(broken.doc, "instructions[]"); err != nil {
				assertNoToken(t, broken.tok, err)
			}
			if _, _, err := owned.Get(broken.doc, "instructions[]"); err != nil {
				assertNoToken(t, broken.tok, err)
			}
		}
		// No error message may quote any part of the document's content: a 24-character token is embedded as a
		// member value, and every error is checked for any 8-byte window of it.
		doc, tok, tokOK := embedToken(doc)
		if !tokOK {
			return
		}
		root, err := hujson.Parse(doc)
		if len(bytes.TrimSpace(doc)) > 0 {
			if err != nil {
				return
			}
			if _, ok := root.Value.(*hujson.Object); !ok {
				return
			}
		}
		edited := "instructions"
		var out []byte
		switch op % 4 {
		case 0:
			out, err = owned.Set(doc, "instructions[]", value)
		case 1:
			out, err = owned.Delete(doc, "instructions[]")
		case 2:
			if out, err = owned.Set(doc, "instructions[]", value); err == nil {
				if _, ok, gerr := owned.Get(out, "instructions[]"); gerr != nil || !ok {
					assertNoToken(t, tok, gerr)
					t.Fatalf("Get after Set: %v %v\n%q", ok, gerr, out)
				}
				out, err = owned.Delete(out, "instructions[]")
			}
		case 3:
			obj, ok := root.Value.(*hujson.Object)
			if !ok || len(obj.Members) == 0 {
				return
			}
			m := obj.Members[int(idx)%len(obj.Members)]
			edited = m.Name.Value.(hujson.Literal).String()
			if edited == "" || strings.ContainsAny(edited, ".#") || strings.HasSuffix(edited, "[]") {
				return // not expressible as a one-segment key path
			}
			out, err = owned.Delete(doc, edited)
		}
		if err != nil {
			assertNoToken(t, tok, err)
			if out != nil {
				t.Fatalf("error with bytes returned: %v", err)
			}
			if strings.Contains(err.Error(), "bug in quiver") {
				t.Fatalf("the safety net caught an invalid edit (op %d): %v\n%q", op%4, err, doc)
			}
			return // refused (a value of the wrong kind, say): nothing written
		}
		if len(bytes.TrimSpace(doc)) == 0 && len(bytes.TrimSpace(out)) == 0 {
			return // nothing to delete from a missing file
		}
		after, perr := hujson.Parse(out)
		if perr != nil {
			t.Fatalf("op %d made the document invalid (%v):\n%q\n→ %q", op%4, perr, doc, out)
		}
		if len(bytes.TrimSpace(doc)) == 0 {
			return
		}
		nIn, nOut := count(root, edited), count(after, edited)
		if (op%4 == 1 || op%4 == 2) && nIn <= 1 {
			// (With duplicate keys, an earlier member of the same name can become the last one.)
			if _, ok, _ := owned.Get(out, "instructions[]"); ok {
				t.Fatalf("quiver's entry still there after Delete:\n%q\n→ %q", doc, out)
			}
		}
		// Every member but the edited one (the last of its name) is byte-for-byte the same, in order. The
		// edited member may stay (changed), go, or be new.
		want := members(doc, root, edited, nIn > 0)
		got := members(out, after, edited, nOut > 0 && (nOut == nIn || nOut > nIn))
		if len(got) != len(want) {
			t.Fatalf("members changed: %q → %q\n%q\n→ %q", want, got, doc, out)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("member %d changed: %q → %q\n%q\n→ %q", i, want[i], got[i], doc, out)
			}
		}
		// The text before the top-level object stays.
		if !bytes.Equal(root.BeforeExtra, after.BeforeExtra) {
			t.Fatalf("text before the object changed: %q → %q", root.BeforeExtra, after.BeforeExtra)
		}
	})
}

// count returns how many top-level members are called name.
func count(root hujson.Value, name string) int {
	n := 0
	for _, m := range root.Value.(*hujson.Object).Members {
		if m.Name.Value.(hujson.Literal).String() == name {
			n++
		}
	}
	return n
}

// members returns the raw text (name through value) of the top-level members, without the last one called
// name when skipLast is set.
func members(doc []byte, root hujson.Value, name string, skipLast bool) []string {
	ms := root.Value.(*hujson.Object).Members
	last := -1
	if skipLast {
		for i, m := range ms {
			if m.Name.Value.(hujson.Literal).String() == name {
				last = i
			}
		}
	}
	var out []string
	for i, m := range ms {
		if i != last {
			out = append(out, string(doc[m.Name.StartOffset:m.Value.EndOffset]))
		}
	}
	return out
}

// fuzzToken returns a 24-character token over a fixed alphabet, derived from doc so each input gets a different
// one.
func fuzzToken(doc []byte) string {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	h := sha256.Sum256(append([]byte("quiver-fuzz-token:"), doc...))
	var b strings.Builder
	for i := 0; i < 24; i++ {
		b.WriteByte(alphabet[int(h[i])%len(alphabet)])
	}
	return b.String()
}

// embedToken inserts `"quiver_token": "<tok>"` as the first member of the document's top-level object (making
// an object when the document is empty). It fails (ok false) when the result doesn't parse as an object.
func embedToken(doc []byte) (out []byte, tok string, ok bool) {
	tok = fuzzToken(doc)
	member := []byte(`"quiver_token": "` + tok + `"`)
	if len(bytes.TrimSpace(doc)) == 0 {
		return append(append([]byte("{"), member...), '}', '\n'), tok, true
	}
	i := bytes.IndexByte(doc, '{')
	if i < 0 {
		return nil, "", false
	}
	out = append(out, doc[:i+1]...)
	out = append(out, member...)
	out = append(out, ',')
	out = append(out, doc[i+1:]...)
	v, err := hujson.Parse(out)
	if err != nil {
		return nil, "", false
	}
	if _, isObj := v.Value.(*hujson.Object); !isObj {
		return nil, "", false
	}
	return out, tok, true
}

// brokenDoc is a document with a token embedded so that it doesn't parse.
type brokenDoc struct {
	doc []byte
	tok string
}

// embedBrokenToken inserts a 24-character token as the first member's value of the document's first `{` (or
// as a whole object when there's none) in two ways that break parsing: unquoted (`"quiver_token": <tok>`, an
// invalid literal that the parser's error would quote) and quoted with a stray character after it
// (`"quiver_token": "<tok>"x`). The document needn't parse before.
func embedBrokenToken(doc []byte) []brokenDoc {
	tok := fuzzToken(append([]byte("broken:"), doc...))
	var out []brokenDoc
	for _, member := range []string{`"quiver_token": ` + tok + `,`, `"quiver_token": "` + tok + `"x,`} {
		var b []byte
		if i := bytes.IndexByte(doc, '{'); i >= 0 {
			b = append(append(append(b, doc[:i+1]...), member...), doc[i+1:]...)
		} else {
			b = append(append(append(b, '{'), strings.TrimSuffix(member, ",")...), '}')
		}
		out = append(out, brokenDoc{doc: b, tok: tok})
	}
	return out
}

// assertNoToken fails when an error message quotes any 8-byte window of tok.
func assertNoToken(t *testing.T, tok string, err error) {
	t.Helper()
	if err == nil {
		return
	}
	msg := err.Error()
	for i := 0; i+8 <= len(tok); i++ {
		if strings.Contains(msg, tok[i:i+8]) {
			t.Fatalf("an error message quotes the embedded token: %v", err)
		}
	}
}
