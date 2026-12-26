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
// edit are byte-for-byte what they were, in the same order, with the text before the top-level object. And,
// stricter (checkSet, checkDelete): Set only inserts (the old text, whitespace aside, appears in order), keeps
// the text after the object and, in an existing array, everything outside it and every element; Delete changes
// nothing before the previous member's value end or after the next member's name start, and keeps the user's
// elements in the edited array.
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
		// QVR-34: inline trailing commas, and a user's comment on quiver's line.
		`{"a": 1,}`,
		`{"instructions": ["u", /* c */]}`,
		"{\n  \"x\": 1, // keep\n  \"instructions\": [\"/q/opencode.md\"] // why\n}\n",
		"{\r\n  \"instructions\": [\r\n    \"/q/opencode.md\", /* c */\r\n    \"u\"\r\n  ]\r\n}\r\n",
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
		var out, mid []byte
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
				mid = out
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
		// The stricter properties of each edit: everything the edit didn't need to touch (whitespace and
		// comments between members, the text after the object, the user's elements) stays.
		switch op % 4 {
		case 0:
			checkSet(t, doc, out)
		case 1:
			checkDelete(t, doc, out, "instructions", true)
		case 2:
			checkSet(t, doc, mid)
			checkDelete(t, mid, out, "instructions", true)
		case 3:
			checkDelete(t, doc, out, edited, false)
		}
	})
}

// parsed parses a document the editor returned (it must parse: the caller checked).
func parsed(t *testing.T, doc []byte) hujson.Value {
	t.Helper()
	v, err := hujson.Parse(doc)
	if err != nil {
		t.Fatalf("doesn't parse (%v): %q", err, doc)
	}
	return v
}

// lastMember returns the index of the last top-level member called name, or -1.
func lastMember(obj *hujson.Object, name string) int {
	for i := len(obj.Members) - 1; i >= 0; i-- {
		if obj.Members[i].Name.Value.(hujson.Literal).String() == name {
			return i
		}
	}
	return -1
}

// instructionsArray returns the array of the last top-level instructions member, or nil.
func instructionsArray(root hujson.Value) *hujson.Array {
	obj := root.Value.(*hujson.Object)
	i := lastMember(obj, "instructions")
	if i < 0 {
		return nil
	}
	arr, _ := obj.Members[i].Value.Value.(*hujson.Array)
	return arr
}

// withoutSpace drops spaces, tabs and line breaks.
func withoutSpace(b []byte) []byte {
	return bytes.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, b)
}

// subsequence reports whether a's bytes appear in b in order.
func subsequence(a, b []byte) bool {
	j := 0
	for i := 0; i < len(b) && j < len(a); i++ {
		if b[i] == a[j] {
			j++
		}
	}
	return j == len(a)
}

// sameAround fails unless out keeps doc[:from] as its prefix and doc[to:] as its suffix.
func sameAround(t *testing.T, what string, doc, out []byte, from, to int) {
	t.Helper()
	tail := len(doc) - to
	if !bytes.Equal(out[:min(from, len(out))], doc[:from]) {
		t.Fatalf("%s changed the text before offset %d:\n%q\n→ %q", what, from, doc, out)
	}
	if len(out) < tail || !bytes.Equal(out[len(out)-tail:], doc[to:]) {
		t.Fatalf("%s changed the text from offset %d on:\n%q\n→ %q", what, to, doc, out)
	}
}

// checkSet: Set of instructions[] only inserts bytes (the old text, whitespace aside, appears in order), keeps
// the text after the object, and, when the array was there, changes nothing outside it and keeps every
// element in it byte for byte, first and in order.
func checkSet(t *testing.T, doc, out []byte) {
	t.Helper()
	if len(bytes.TrimSpace(doc)) == 0 {
		return
	}
	if !subsequence(withoutSpace(doc), withoutSpace(out)) {
		t.Fatalf("Set did more than insert:\n%q\n→ %q", doc, out)
	}
	root, after := parsed(t, doc), parsed(t, out)
	if !bytes.Equal(root.AfterExtra, after.AfterExtra) {
		t.Fatalf("Set changed the text after the object: %q → %q", root.AfterExtra, after.AfterExtra)
	}
	obj := root.Value.(*hujson.Object)
	i := lastMember(obj, "instructions")
	if i < 0 {
		return
	}
	arrV := obj.Members[i].Value
	arr, ok := arrV.Value.(*hujson.Array)
	if !ok {
		return
	}
	sameAround(t, "Set", doc, out, arrV.StartOffset, arrV.EndOffset)
	got := instructionsArray(after)
	if got == nil || len(got.Elements) < len(arr.Elements) {
		t.Fatalf("Set lost elements of the array:\n%q\n→ %q", doc, out)
	}
	for k, el := range arr.Elements {
		g := got.Elements[k]
		if !bytes.Equal(doc[el.StartOffset:el.EndOffset], out[g.StartOffset:g.EndOffset]) {
			t.Fatalf("Set changed element %d of the array:\n%q\n→ %q", k, doc, out)
		}
	}
}

// checkDelete: Delete of the last member called name (with ownedArray, of quiver's entries in the
// instructions array) changes nothing before the previous member's value ends or after the next member's name
// starts (the closing brace, for the last member). With ownedArray, the user's elements stay byte for byte and
// in order, and the whole member goes only when the array held nothing but quiver's entries and whitespace.
func checkDelete(t *testing.T, doc, out []byte, name string, ownedArray bool) {
	t.Helper()
	if len(bytes.TrimSpace(doc)) == 0 {
		return
	}
	root, after := parsed(t, doc), parsed(t, out)
	obj := root.Value.(*hujson.Object)
	m := lastMember(obj, name)
	if m < 0 {
		if !bytes.Equal(doc, out) {
			t.Fatalf("Delete of a missing member changed the file:\n%q\n→ %q", doc, out)
		}
		return
	}
	from := root.StartOffset + 1
	if m > 0 {
		from = obj.Members[m-1].Value.EndOffset
	}
	to := root.EndOffset - 1
	if m < len(obj.Members)-1 {
		to = obj.Members[m+1].Name.StartOffset
	}
	sameAround(t, "Delete", doc, out, from, to)
	member := [][2]int{{obj.Members[m].Name.StartOffset, obj.Members[m].Value.EndOffset}}
	if !ownedArray {
		if count(after, name) != count(root, name)-1 {
			t.Fatalf("Delete of %q didn't remove one member:\n%q\n→ %q", name, doc, out)
		}
		keepsComments(t, doc, out, member)
		return
	}
	arr, ok := obj.Members[m].Value.Value.(*hujson.Array)
	if !ok {
		if !bytes.Equal(doc, out) {
			t.Fatalf("Delete changed a member that isn't an array:\n%q\n→ %q", doc, out)
		}
		return
	}
	var users []string
	blankExtras := len(bytes.TrimSpace(arr.AfterExtra)) == 0
	for _, el := range arr.Elements {
		if lit, isLit := el.Value.(hujson.Literal); !isLit || lit.Kind() != '"' || lit.String() != ours {
			users = append(users, string(doc[el.StartOffset:el.EndOffset]))
		}
		blankExtras = blankExtras && len(bytes.TrimSpace(el.BeforeExtra)) == 0 && len(bytes.TrimSpace(el.AfterExtra)) == 0
	}
	if len(users) == len(arr.Elements) {
		if !bytes.Equal(doc, out) {
			t.Fatalf("Delete changed an array without quiver's entries:\n%q\n→ %q", doc, out)
		}
		return
	}
	if count(after, name) < count(root, name) {
		if len(users) > 0 || !blankExtras {
			t.Fatalf("Delete removed the whole member though the user had elements or comments in it:\n%q\n→ %q", doc, out)
		}
		keepsComments(t, doc, out, member)
		return
	}
	var removed [][2]int
	for _, el := range arr.Elements {
		if lit, isLit := el.Value.(hujson.Literal); isLit && lit.Kind() == '"' && lit.String() == ours {
			removed = append(removed, [2]int{el.StartOffset, el.EndOffset})
		}
	}
	keepsComments(t, doc, out, removed)
	got := instructionsArray(after)
	if got == nil || len(got.Elements) != len(users) {
		t.Fatalf("Delete: the array should hold exactly the user's %d elements:\n%q\n→ %q", len(users), doc, out)
	}
	for k, el := range got.Elements {
		if string(out[el.StartOffset:el.EndOffset]) != users[k] {
			t.Fatalf("Delete changed the user's element %d:\n%q\n→ %q", k, doc, out)
		}
	}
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

// keepsComments fails unless every comment in doc outside the removed ranges appears in out, in the same
// order. Quiver writes no comments, so they're all the user's. A line comment is compared without the spaces,
// tabs and CR at its end.
func keepsComments(t *testing.T, doc, out []byte, removed [][2]int) {
	t.Helper()
	var want []string
	for _, c := range commentsIn(doc) {
		inside := false
		for _, r := range removed {
			inside = inside || (c.at >= r[0] && c.at < r[1])
		}
		if !inside {
			want = append(want, c.text)
		}
	}
	got := commentsIn(out)
	j := 0
	for _, c := range got {
		if j < len(want) && c.text == want[j] {
			j++
		}
	}
	if j < len(want) {
		t.Fatalf("Delete lost the user's comment %q:\n%q\n→ %q", want[j], doc, out)
	}
}

type comment struct {
	at   int
	text string
}

// commentsIn returns the comments of a JSONC document, skipping strings.
func commentsIn(doc []byte) []comment {
	var out []comment
	for i := 0; i < len(doc); i++ {
		switch {
		case doc[i] == '"':
			for i++; i < len(doc) && doc[i] != '"'; i++ {
				if doc[i] == '\\' {
					i++
				}
			}
		case bytes.HasPrefix(doc[i:], []byte("//")):
			end := bytes.IndexByte(doc[i:], '\n')
			if end < 0 {
				end = len(doc) - i
			}
			out = append(out, comment{i, string(bytes.TrimRight(doc[i:i+end], " \t\r"))})
			i += end
		case bytes.HasPrefix(doc[i:], []byte("/*")):
			end := bytes.Index(doc[i+2:], []byte("*/"))
			if end < 0 {
				end = len(doc) - i - 2
			} else {
				end += 2
			}
			out = append(out, comment{i, string(doc[i : i+2+end])})
			i += 2 + end - 1
		}
	}
	return out
}
