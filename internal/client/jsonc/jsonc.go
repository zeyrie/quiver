// Package jsonc is an apply.ConfigEditor for JSONC files: JSON with comments and trailing commas, as
// OpenCode's opencode.json(c) is. github.com/tailscale/hujson parses the file into a syntax tree in which
// every value knows its byte offsets in the document; the editor rewrites the document by splicing its text.
// A replaced value changes only its own bytes; a value that's added or removed takes its separator (comma and,
// when it's alone on its line, that line) with it. Every other comment, key, order and piece of whitespace
// stays byte-for-byte (docs/06, "Editing config files").
//
// Key paths are dotted. Two segment forms address arrays:
//
//   - `name[]` as the last segment is the array member `name`: `instructions[]` is the `instructions` array
//     of the root object. Set merges the desired elements into it: elements already there (compared as
//     canonical JSON) stay as they are, missing ones are appended, and any other element is the user's and
//     stays. When there's no such member yet it's added with the desired elements.
//   - `#<n>` is element n (0-based) of the array before it: `items.#1` is the second element and `items.#1.url`
//     is url in the object that is the second element. Set on `items.#<n>` replaces element n, or appends it
//     when the array has fewer than n+1 elements.
//
// Get returns a value in canonical form (compact JSON, sorted keys), so equal values hash equally wherever
// they appear. Delete removes a member or an element; deleting something that isn't there returns the
// document unchanged. Missing objects on the way are created. A value of a kind other than the one the path
// needs (a string where an array or object should be) is an error: quiver never replaces a user's value with
// one of another kind.
package jsonc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/tailscale/hujson"
)

// Name is the editor's name in items and state.json.
const Name = "jsonc"

// Editor edits JSONC config files. Owned, when set, reports whether a string value in a `name[]` array is
// quiver's: Get and Delete then see only those entries (the user's entries in the same array are left
// alone and don't count as changes). Set always adds the desired entries and keeps the user's; quiver's entries
// that aren't desired any more (Owned, but not in the value) are replaced in place or removed.
type Editor struct {
	Owned func(value string) bool
}

func (e Editor) owned(v hujson.Value) bool {
	if e.Owned == nil {
		return true
	}
	lit, ok := v.Value.(hujson.Literal)
	if !ok || lit.Kind() != '"' {
		return false
	}
	return e.Owned(lit.String())
}

// Name implements apply.ConfigEditor.
func (Editor) Name() string { return Name }

// Canonical implements apply.ConfigEditor.
func (Editor) Canonical(value []byte) ([]byte, error) {
	return canonicalBytes(value)
}

func canonicalBytes(data []byte) ([]byte, error) {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		// Quiver's own value (a desired config value from the manifest), not user input: encoding/json's
		// error quotes at most the one bad character, never a value from a user file.
		return nil, fmt.Errorf("value isn't JSON: %w", err)
	}
	return json.Marshal(v)
}

// --- key paths ----------------------------------------------------------------------------------------------

// step is one key-path segment.
type step struct {
	name  string
	index int
	el    bool // #<index>: an array element
	list  bool // name[]: an array member
}

func (s step) String() string {
	switch {
	case s.el:
		return "#" + strconv.Itoa(s.index)
	case s.list:
		return s.name + "[]"
	}
	return s.name
}

func pathString(steps []step) string {
	out := make([]string, len(steps))
	for i, s := range steps {
		out[i] = s.String()
	}
	return strings.Join(out, ".")
}

func parsePath(keyPath string) ([]step, error) {
	if keyPath == "" {
		return nil, fmt.Errorf("empty key path")
	}
	parts := strings.Split(keyPath, ".")
	steps := make([]step, len(parts))
	for i, p := range parts {
		switch {
		case p == "":
			return nil, fmt.Errorf("invalid key path %q", keyPath)
		case strings.HasPrefix(p, "#"):
			if i == 0 {
				return nil, fmt.Errorf("invalid key path %q: an element needs an array before it", keyPath)
			}
			n, err := strconv.Atoi(p[1:])
			if err != nil || n < 0 || p != "#"+strconv.Itoa(n) {
				return nil, fmt.Errorf("invalid key path %q: bad element %q", keyPath, p)
			}
			steps[i] = step{index: n, el: true}
		case strings.HasSuffix(p, "[]"):
			if i != len(parts)-1 {
				return nil, fmt.Errorf("invalid key path %q: [] is only allowed on the last segment", keyPath)
			}
			if strings.TrimSuffix(p, "[]") == "" {
				return nil, fmt.Errorf("invalid key path %q", keyPath)
			}
			steps[i] = step{name: strings.TrimSuffix(p, "[]"), list: true}
		default:
			steps[i] = step{name: p}
		}
	}
	return steps, nil
}

// --- the tree -----------------------------------------------------------------------------------------------

// parse parses a JSONC document. An empty document stands for a missing file: it's treated as an empty
// object, and returned as "{}" so offsets match. The top-level value must be an object.
// hujsonPosition matches the position prefix of hujson's errors: only the line and column numbers are used,
// never the rest of the error text, which can quote up to 100 bytes of the file (and so a secret in it).
var hujsonPosition = regexp.MustCompile(`^hujson: line (\d+), column (\d+):`)

// syntaxError describes a hujson parse failure with what failed and its position only: never hujson's error
// text, which can quote the offending input (a leaked token, say). Without a position only what is fixed.
func syntaxError(what string, err error) error {
	if m := hujsonPosition.FindStringSubmatch(err.Error()); m != nil {
		return fmt.Errorf("%s (line %s, column %s)", what, m[1], m[2])
	}
	return errors.New(what)
}

func parse(doc []byte) ([]byte, hujson.Value, error) {
	if len(bytes.TrimSpace(doc)) == 0 {
		doc = []byte("{}\n")
		v, err := hujson.Parse(doc)
		return doc, v, err
	}
	v, err := hujson.Parse(doc)
	if err != nil {
		return doc, v, syntaxError("the file isn't valid JSON or JSONC", err)
	}
	if _, ok := v.Value.(*hujson.Object); !ok {
		return doc, v, fmt.Errorf("the file's top-level value isn't a JSON object")
	}
	return doc, v, nil
}

// memberIndex returns the index of the last member called name (JSON's last-one-wins), or -1.
func memberIndex(obj *hujson.Object, name string) int {
	for i := len(obj.Members) - 1; i >= 0; i-- {
		if lit, ok := obj.Members[i].Name.Value.(hujson.Literal); ok && lit.Kind() == '"' && lit.String() == name {
			return i
		}
	}
	return -1
}

// at locates a step in the tree. parent is the *hujson.Value of the object or array holding the value (nil
// for the root). ok is false when the member or element isn't there: container is then the object or array
// and idx where the missing thing would go (-1 for a missing member; the index past the end for an element).
type at struct {
	val       *hujson.Value
	parent    *hujson.Value
	idx       int
	ok        bool
	container *hujson.Value // the object or array that lacks the member or element, when !ok
}

// locate walks steps from root. A path through a value of the wrong kind is an error.
func locate(root *hujson.Value, steps []step) (at, error) {
	cur := root
	parent := (*hujson.Value)(nil)
	idx := 0
	for i, s := range steps {
		prefix := pathString(steps[:i])
		switch {
		case s.el:
			arr, isArr := cur.Value.(*hujson.Array)
			if !isArr {
				return at{}, wrongKind(prefix, "an array", cur)
			}
			if s.index >= len(arr.Elements) {
				return at{container: cur, parent: parent, idx: s.index}, nil
			}
			parent, idx, cur = cur, s.index, &arr.Elements[s.index]
		case s.list:
			obj, isObj := cur.Value.(*hujson.Object)
			if !isObj {
				return at{}, wrongKind(prefix, "an object", cur)
			}
			mi := memberIndex(obj, s.name)
			if mi < 0 {
				return at{container: cur, parent: parent, idx: -1}, nil
			}
			if _, isArr := obj.Members[mi].Value.Value.(*hujson.Array); !isArr {
				return at{}, &wrongKindError{msg: fmt.Sprintf("member %q of %s isn't an array; fix it by hand", s.name, orTop(prefix))}
			}
			parent, idx, cur = cur, mi, &obj.Members[mi].Value
		default:
			obj, isObj := cur.Value.(*hujson.Object)
			if !isObj {
				return at{}, wrongKind(prefix, "an object", cur)
			}
			mi := memberIndex(obj, s.name)
			if mi < 0 {
				return at{container: cur, parent: parent, idx: -1}, nil
			}
			parent, idx, cur = cur, mi, &obj.Members[mi].Value
		}
	}
	return at{val: cur, parent: parent, idx: idx, ok: true}, nil
}

func orTop(prefix string) string {
	if prefix == "" {
		return "the top-level value"
	}
	return prefix
}

// errWrongKind marks a path that runs through a value of the wrong kind; Get and Delete treat it as not
// found, Set reports it.
type wrongKindError struct{ msg string }

func (w *wrongKindError) Error() string { return w.msg }

func isWrongKind(err error) bool {
	var w *wrongKindError
	return errors.As(err, &w)
}

func wrongKind(prefix, want string, v *hujson.Value) error {
	return &wrongKindError{msg: wrongKindMsg(prefix, want, v)}
}

func wrongKindMsg(prefix, want string, v *hujson.Value) string {
	got := "a literal"
	switch v.Value.(type) {
	case *hujson.Object:
		got = "an object"
	case *hujson.Array:
		got = "an array"
	}
	if prefix == "" {
		return fmt.Sprintf("the top-level value is %s, not %s", got, want)
	}
	return fmt.Sprintf("%s is %s, not %s; fix it by hand", prefix, got, want)
}

// --- ConfigEditor -------------------------------------------------------------------------------------------

// Get implements apply.ConfigEditor.
func (e Editor) Get(doc []byte, keyPath string) ([]byte, bool, error) {
	_, root, err := parse(doc)
	if err != nil {
		return nil, false, err
	}
	steps, err := parsePath(keyPath)
	if err != nil {
		return nil, false, err
	}
	a, err := locate(&root, steps)
	if err != nil && !isWrongKind(err) {
		return nil, false, err
	}
	if err != nil || !a.ok {
		return nil, false, nil
	}
	if steps[len(steps)-1].list {
		if e.Owned == nil {
			c, err := canonicalAST(*a.val)
			return c, err == nil, err
		}
		// Only quiver's entries count: the user's entries in the same array are theirs.
		owned := e.ownedIn(a.val.Value.(*hujson.Array))
		if len(owned) == 0 {
			return nil, false, nil
		}
		arr := &hujson.Array{Elements: owned}
		v := hujson.Value{Value: arr}
		c, err := canonicalAST(v)
		return c, err == nil, err
	}
	c, err := canonicalAST(*a.val)
	return c, err == nil, err
}

// ownedIn returns the elements of arr that are quiver's (e.owned).
func (e Editor) ownedIn(arr *hujson.Array) []hujson.Value {
	var out []hujson.Value
	for _, el := range arr.Elements {
		if e.owned(el) {
			out = append(out, el)
		}
	}
	return out
}

func canonicalAST(v hujson.Value) ([]byte, error) {
	c := v.Clone()
	c.Minimize()
	return canonicalBytes(c.Pack())
}

// Set implements apply.ConfigEditor.
func (e Editor) Set(doc []byte, keyPath string, value []byte) ([]byte, error) {
	out, err := e.set(doc, keyPath, value)
	if err != nil {
		return nil, err
	}
	return checked(keyPath, out)
}

func (e Editor) set(doc []byte, keyPath string, value []byte) ([]byte, error) {
	doc, root, err := parse(doc)
	if err != nil {
		return nil, err
	}
	steps, err := parsePath(keyPath)
	if err != nil {
		return nil, err
	}
	raw := bytes.TrimSpace(value)
	parsed, err := hujson.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", keyPath, syntaxError("the value isn't JSON", err))
	}
	last := steps[len(steps)-1]
	if last.list {
		if _, isArr := parsed.Value.(*hujson.Array); !isArr {
			return nil, fmt.Errorf("%s: the value for an array member must be an array", keyPath)
		}
	}
	a, err := locate(&root, steps)
	if err != nil {
		return nil, err
	}
	if !a.ok {
		if last.el {
			// locate stops at an element index past the end; a.idx is that index and a.container the array.
			prefix, err := locate(&root, steps[:len(steps)-1])
			if err != nil {
				return nil, err
			}
			if !prefix.ok {
				return nil, fmt.Errorf("%s: the array doesn't exist; fix it by hand", keyPath)
			}
			arr := prefix.val.Value.(*hujson.Array)
			if last.index > len(arr.Elements) {
				return nil, fmt.Errorf("%s: element %d is past the end of the array (it has %d elements)", keyPath, last.index, len(arr.Elements))
			}
			return appendElements(doc, prefix.val, [][]byte{raw}), nil
		}
		missing, obj, err := missingTail(&root, steps)
		if err != nil {
			return nil, err
		}
		if missing == nil {
			return nil, fmt.Errorf("%s: the array doesn't exist; fix it by hand", keyPath)
		}
		text := raw
		for i := len(missing) - 1; i >= 1; i-- {
			text = wrapObject(missing[i].name, text)
		}
		return addMember(doc, obj, missing[0].name, text), nil
	}
	if last.list {
		want := parsed.Value.(*hujson.Array)
		if e.Owned != nil && e.replaceStale(a.val, want) {
			// Re-parse, so the merge below works on the offsets of the edited text.
			doc = root.Pack()
			if root, err = hujson.Parse(doc); err != nil {
				return nil, fmt.Errorf("%s: %w", keyPath, syntaxError("editing the file would make it invalid", err))
			}
			if a, err = locate(&root, steps); err != nil {
				return nil, err
			}
		}
		return mergeArray(doc, a.val, want), nil
	}
	return splice(doc, a.val.StartOffset, a.val.EndOffset, raw), nil
}

// missingTail returns the missing steps (from the first one on) and the object that holds it. Every missing
// step must be an object member (or the last one an array member): a missing array before a #n element is
// an error. For a #n past the end of an existing array, missing is empty and the object is nil: the caller
// reports the index.
func missingTail(root *hujson.Value, steps []step) ([]step, *hujson.Value, error) {
	for i := 1; i <= len(steps); i++ {
		a, err := locate(root, steps[:i])
		if err != nil {
			return nil, nil, err
		}
		if a.ok {
			continue
		}
		missing := steps[i-1:]
		if missing[0].el {
			return nil, nil, nil
		}
		for _, s := range missing {
			if s.el {
				return nil, nil, fmt.Errorf("%s: the array doesn't exist; fix it by hand", pathString(steps))
			}
		}
		return missing, a.container, nil
	}
	return nil, nil, fmt.Errorf("%s: inconsistent path", pathString(steps))
}

func wrapObject(name string, text []byte) []byte {
	n, _ := json.Marshal(name)
	out := append([]byte{'{'}, n...)
	out = append(out, ':', ' ')
	out = append(out, text...)
	return append(out, '}')
}

// Delete implements apply.ConfigEditor. Removing the last member leaves an empty object; Empty reports
// that, so the engine can remove a file quiver created (and keeps "{}" in a file the user created).
//
// Removal works on the syntax tree, so the result is valid by construction: the item goes with its comma and,
// when it's alone on its line, that line. Quiver writes no comments, so every comment around the item is the
// user's and stays: comments between the item and its comma and after it on its line stay in order (on a line
// of their own when the item's line goes), and comments on lines of their own stay. When the last item goes
// the comma before it goes too, unless the file used a trailing comma.
func (e Editor) Delete(doc []byte, keyPath string) ([]byte, error) {
	out, err := e.delete(doc, keyPath)
	if err != nil {
		return nil, err
	}
	return checked(keyPath, out)
}

func (e Editor) delete(doc []byte, keyPath string) ([]byte, error) {
	_, root, err := parse(doc)
	if err != nil {
		return nil, err
	}
	steps, err := parsePath(keyPath)
	if err != nil {
		return nil, err
	}
	a, err := locate(&root, steps)
	if err != nil && !isWrongKind(err) {
		return nil, err
	}
	if err != nil || !a.ok || a.parent == nil {
		return doc, nil
	}
	if steps[len(steps)-1].list && e.Owned != nil {
		arr := a.val.Value.(*hujson.Array)
		owned := len(e.ownedIn(arr))
		if owned == 0 {
			// Nothing of quiver's in the array: the user's entries stay.
			return doc, nil
		}
		if owned < len(arr.Elements) || !arrayExtrasBlank(arr) {
			// The user has entries or comments in the array: remove only quiver's entries.
			for i := len(arr.Elements) - 1; i >= 0; i-- {
				if e.owned(arr.Elements[i]) {
					removeAt(a.val, i)
				}
			}
			return root.Pack(), nil
		}
		// Only quiver's entries and whitespace: the whole member goes.
	}
	removeAt(a.parent, a.idx)
	return root.Pack(), nil
}

// arrayExtrasBlank reports whether everything in arr besides its elements is whitespace (no comments).
func arrayExtrasBlank(arr *hujson.Array) bool {
	for _, el := range arr.Elements {
		if !blank(el.BeforeExtra) || !blank(el.AfterExtra) {
			return false
		}
	}
	return blank(arr.AfterExtra)
}

// blank reports whether x is only whitespace.
func blank(x []byte) bool { return len(bytes.TrimSpace(x)) == 0 }

// Empty implements apply.ConfigEditor: the document is an empty object with nothing but whitespace around and
// inside it (a comment counts as content), or no document at all.
func (Editor) Empty(doc []byte) bool {
	if blank(doc) {
		return true
	}
	v, err := hujson.Parse(doc)
	if err != nil {
		return false
	}
	obj, ok := v.Value.(*hujson.Object)
	return ok && len(obj.Members) == 0 && blank(obj.AfterExtra) && blank(v.BeforeExtra) && blank(v.AfterExtra)
}

// errTopLevelNotObject is the edit's result parsing but not as an object: quiver's own reason, not hujson's.
var errTopLevelNotObject = errors.New("the top-level value isn't an object")

// checked is the safety net for every edit: the result must parse as JSONC with an object at the top, or
// nothing is returned (and nothing written). A hujson error is only ever described by its position.
func checked(keyPath string, out []byte) ([]byte, error) {
	if blank(out) {
		return out, nil
	}
	v, err := hujson.Parse(out)
	if err == nil {
		if _, ok := v.Value.(*hujson.Object); ok {
			return out, nil
		}
		err = errTopLevelNotObject
	}
	var msg string
	if errors.Is(err, errTopLevelNotObject) {
		msg = "editing the file would make it invalid: the top-level value isn't an object"
	} else {
		msg = syntaxError("editing the file would make it invalid", err).Error()
	}
	return nil, fmt.Errorf("%s: %s; nothing was written. This is a bug in quiver: please report it", keyPath, msg)
}

// --- removing -----------------------------------------------------------------------------------------------

// removeAt removes item i of the object or array at cv from the tree.
//
// In the text an item is: lead, the item, tail, a comma, then next (the next item's lead, or the extra before
// the closing bracket). tail is nil for a last item without a trailing comma. The comma, the item and its
// tail always go; lead and next are joined by joinAround.
func removeAt(cv *hujson.Value, i int) {
	var lead, tail hujson.Extra
	var hadComma bool
	var next, after, prevTail *hujson.Extra
	var n int
	switch c := cv.Value.(type) {
	case *hujson.Object:
		n = len(c.Members)
		lead, tail = c.Members[i].Name.BeforeExtra, c.Members[i].Value.AfterExtra
		hadComma = tail != nil
		after = &c.AfterExtra
		next = after
		if i < n-1 {
			next = &c.Members[i+1].Name.BeforeExtra
		}
		if i > 0 {
			prevTail = &c.Members[i-1].Value.AfterExtra
		}
		defer func() { c.Members = append(c.Members[:i:i], c.Members[i+1:]...) }()
	case *hujson.Array:
		n = len(c.Elements)
		lead, tail = c.Elements[i].BeforeExtra, c.Elements[i].AfterExtra
		hadComma = tail != nil
		after = &c.AfterExtra
		next = after
		if i < n-1 {
			next = &c.Elements[i+1].BeforeExtra
		}
		if i > 0 {
			prevTail = &c.Elements[i-1].AfterExtra
		}
		defer func() { c.Elements = append(c.Elements[:i:i], c.Elements[i+1:]...) }()
	default:
		return
	}
	last := i == n-1
	joined := joinAround(lead, tail, *next, last)
	if !last {
		*next = joined
		return
	}
	if prevTail != nil && !hadComma {
		// The item before becomes the last one, and the file had no trailing comma: its comma goes. What was
		// between it and its comma moves before the closing bracket (as hujson stores it).
		joined = concat(*prevTail, joined)
		*prevTail = nil
	}
	if prevTail != nil && hadComma && *prevTail == nil {
		// The file used a trailing comma: the item before keeps its comma. hujson leaves the extra of an item
		// that isn't last nil when it's empty, but emits a last item's comma only for a non-nil extra.
		*prevTail = hujson.Extra{}
	}
	*after = joined
}

// joinAround returns what replaces lead + item + tail + comma + next once the item is gone (tail is what was
// between the item and its comma, nil without a comma). Every comment in lead, tail and next stays: they're the
// user's.
//
//   - The item is alone on its line (lead ends with a line break and indentation, next has a line break): the
//     item's line goes. The comments that were on it (in tail, then after the comma) stay, in order, on a line
//     of their own at the item's indentation, keeping what ended the line (a CR, say). A comment alone on its
//     line is valid wherever whitespace is, so this can't break the file.
//   - Otherwise, before another item: lead stays, then tail's comments, and next's leading spaces go
//     (`[1, 2, 3]` → `[1, 3]`; `[1, 2 /* c */, 3]` → `[1, /* c */ 3]`).
//   - Otherwise, the last item: lead's trailing spaces go, tail's comments stay (`[1, 2]` → `[1]`;
//     `["u" /* c */]` stays as it was).
//
// A kept line comment is always followed by a line break.
func joinAround(lead, tail, next hujson.Extra, last bool) hujson.Extra {
	tc := trimJSONSpace(tail)
	nl := bytes.LastIndexByte(lead, '\n')
	var indent []byte
	if nl >= 0 && isIndent(lead[nl+1:]) {
		indent = lead[nl+1:]
		if j := firstNewline(next); j >= 0 {
			line := bytes.TrimRight(next[:j], " \t")
			var cr []byte
			if bytes.HasSuffix(line, []byte("\r")) {
				cr = []byte("\r")
			}
			kept := joinComments(tc, trimJSONSpace(line), lineBreak(next, lead)+string(indent))
			if len(kept) == 0 {
				return concat(lead[:nl+1], next[j+1:])
			}
			return concat(concat(concat(lead, kept), cr), next[j:])
		}
	}
	brk := lineBreak(next, lead) + string(indent)
	if !last {
		rest := bytes.TrimLeft(next, " \t\r\n")
		if len(tc) == 0 {
			return concat(lead, rest)
		}
		sep := " "
		if lineCommentAtEnd(tc) {
			sep = brk
		}
		return concat(concat(lead, tc), concat([]byte(sep), rest))
	}
	head := trimRightExtra(lead)
	if len(tc) == 0 {
		return concat(head, next)
	}
	if len(head) == 0 || head[len(head)-1] != '\n' {
		head = concat(head, []byte(" "))
	}
	head = concat(head, tc)
	if lineCommentAtEnd(tc) && !startsWithBreak(next) {
		head = concat(head, []byte(brk))
	}
	return concat(head, next)
}

// trimJSONSpace trims JSON's whitespace (space, tab, CR, LF) from both ends, and nothing else: a form feed at
// the end of a line comment is part of the comment.
func trimJSONSpace(x []byte) []byte { return bytes.Trim(x, " \t\r\n") }

// joinComments joins two runs of comments (either may be empty) with a space, or with brk after a line comment.
func joinComments(a, b []byte, brk string) []byte {
	switch {
	case len(a) == 0:
		return b
	case len(b) == 0:
		return a
	case lineCommentAtEnd(a):
		return concat(concat(a, []byte(brk)), b)
	}
	return concat(concat(a, []byte(" ")), b)
}

// lineBreak returns the line ending used in the extras around an item: CRLF when one of them has it.
func lineBreak(extras ...[]byte) string {
	for _, x := range extras {
		if bytes.Contains(x, []byte("\r\n")) {
			return "\r\n"
		}
	}
	return "\n"
}

// startsWithBreak reports whether x begins, after spaces and tabs, with a line break.
func startsWithBreak(x []byte) bool {
	t := bytes.TrimLeft(x, " \t\r")
	return len(t) > 0 && t[0] == '\n'
}

// isIndent reports whether b is only spaces, tabs and carriage returns.
func isIndent(b []byte) bool { return len(bytes.Trim(b, " \t\r")) == 0 }

// firstNewline returns the offset of the first line break in an extra that isn't inside a block comment, or -1.
func firstNewline(x []byte) int {
	for i := 0; i < len(x); i++ {
		switch {
		case x[i] == '\n':
			return i
		case bytes.HasPrefix(x[i:], []byte("/*")):
			j := bytes.Index(x[i+2:], []byte("*/"))
			if j < 0 {
				return -1
			}
			i += j + 3
		case bytes.HasPrefix(x[i:], []byte("//")):
			j := bytes.IndexByte(x[i:], '\n')
			if j < 0 {
				return -1
			}
			return i + j
		}
	}
	return -1
}

// trimRightExtra removes trailing whitespace from an extra, keeping the line break that ends a line comment.
func trimRightExtra(x []byte) []byte {
	t := bytes.TrimRight(x, " \t\r\n")
	// Is the last thing left a line comment? Find the start of the last line of t and look for "//" outside
	// a block comment on it.
	if lineCommentAtEnd(t) {
		rest := x[len(t):]
		if j := bytes.IndexByte(rest, '\n'); j >= 0 {
			return x[:len(t)+j+1]
		}
	}
	return t
}

// lineCommentAtEnd reports whether the extra x ends inside a line comment.
func lineCommentAtEnd(x []byte) bool {
	in := false
	for i := 0; i < len(x); i++ {
		switch {
		case in:
			if x[i] == '\n' {
				in = false
			}
		case bytes.HasPrefix(x[i:], []byte("/*")):
			j := bytes.Index(x[i+2:], []byte("*/"))
			if j < 0 {
				return false
			}
			i += j + 3
		case bytes.HasPrefix(x[i:], []byte("//")):
			in = true
			i++
		}
	}
	return in
}

func concat(a, b []byte) []byte {
	out := make([]byte, 0, len(a)+len(b))
	return append(append(out, a...), b...)
}

// --- text helpers -------------------------------------------------------------------------------------------

// splice replaces doc[start:end] with repl.
func splice(doc []byte, start, end int, repl []byte) []byte {
	out := make([]byte, 0, len(doc)-(end-start)+len(repl))
	out = append(out, doc[:start]...)
	out = append(out, repl...)
	out = append(out, doc[end:]...)
	return out
}

// eol returns the document's line ending.
func eol(doc []byte) string {
	if bytes.Contains(doc, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

// lineStart is the offset of the first byte of the line holding offset.
func lineStart(doc []byte, offset int) int {
	if offset <= 0 {
		return 0
	}
	if offset > len(doc) {
		offset = len(doc)
	}
	return bytes.LastIndexByte(doc[:offset], '\n') + 1
}

// wsOnly reports whether doc[from:to] is only spaces, tabs and carriage returns.
func wsOnly(doc []byte, from, to int) bool {
	for i := from; i < to; i++ {
		if doc[i] != ' ' && doc[i] != '\t' && doc[i] != '\r' {
			return false
		}
	}
	return true
}

// lineIndent returns the spaces and tabs before offset on its line, or nil when something else comes
// earlier on the line.
func lineIndent(doc []byte, offset int) []byte {
	if offset < 0 || offset > len(doc) {
		return nil
	}
	ls := lineStart(doc, offset)
	if !wsOnly(doc, ls, offset) {
		return nil
	}
	return doc[ls:offset]
}

// ownLine reports whether nothing but whitespace comes before offset on its line.
func ownLine(doc []byte, offset int) bool { return lineIndent(doc, offset) != nil }

// skipOne skips a string or comment starting at doc[*i] (if there is one) and reports whether it did.
func skipOne(doc []byte, i *int, end int) bool {
	if *i >= end {
		return false
	}
	switch doc[*i] {
	case '"':
		*i++
		for ; *i < end; *i++ {
			if doc[*i] == '\\' {
				*i++
				continue
			}
			if doc[*i] == '"' {
				return true
			}
		}
		*i = end
		return true
	case '/':
		if *i+1 < end && doc[*i+1] == '/' {
			j := bytes.IndexByte(doc[*i:end], '\n')
			if j < 0 {
				*i = end
			} else {
				*i += j
			}
			return true
		}
		if *i+1 < end && doc[*i+1] == '*' {
			j := bytes.Index(doc[*i+2:end], []byte("*/"))
			if j < 0 {
				*i = end
			} else {
				*i += j + 3
			}
			return true
		}
	}
	return false
}

// findComma returns the offset of the first comma that is a token in doc[from:to], or -1.
func findComma(doc []byte, from, to int) int {
	if to > len(doc) {
		to = len(doc)
	}
	for i := from; i < to; i++ {
		if doc[i] == ',' {
			return i
		}
		if skipOne(doc, &i, to) {
			continue
		}
	}
	return -1
}

// matchingBracket returns the offset of the bracket closing the one at doc[open] ('{' or '['), skipping
// strings and comments. It assumes the document is valid JSONC.
func matchingBracket(doc []byte, open int) int {
	depth := 0
	for i := open; i < len(doc); i++ {
		switch doc[i] {
		case '"', '/':
			// skipOne leaves i on the last byte of the string or comment; the loop's i++ moves past it, except
			// for a // comment, where i is on the newline before it (the newline ends the comment).
			if doc[i] == '/' && i+1 < len(doc) && doc[i+1] == '/' {
				j := bytes.IndexByte(doc[i:], '\n')
				if j < 0 {
					return len(doc) - 1
				}
				i += j - 1
				continue
			}
			skipOne(doc, &i, len(doc))
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(doc) - 1
}

// boundsOf returns the offsets of the opening and closing brackets of the object or array at v.
func boundsOf(doc []byte, v *hujson.Value) (open, closeAt int) {
	open = v.StartOffset
	return open, matchingBracket(doc, open)
}

// --- adding -------------------------------------------------------------------------------------------------

// addMember appends a member to the object at v, following the object's layout: a new line at the members'
// indentation when they are one per line, inline otherwise. An empty object becomes `{"name": value}` (or,
// with the braces on separate lines, the member on a line of its own between them).
func addMember(doc []byte, v *hujson.Value, name string, text []byte) []byte {
	obj := v.Value.(*hujson.Object)
	open, closeAt := boundsOf(doc, v)
	lead := append(memberName(name), ':', ' ')
	lead = append(lead, text...)

	if len(obj.Members) == 0 {
		switch {
		case ownLine(doc, closeAt) && lineStart(doc, closeAt) > open:
			// `{\n}` or `{\n  }`: the member goes on its own line, indented one tab deeper than the brace's
			// line (like a member added to a one-per-line object).
			indent := append(append([]byte(nil), lineIndent(doc, open)...), indentUnit(doc)...)
			cl := lineStart(doc, closeAt)
			return splice(doc, cl, cl, append(append(indent, lead...), eol(doc)...))
		case len(bytes.TrimSpace(doc[open+1:closeAt])) == 0:
			// `{}` or `{ }`: one line.
			return splice(doc, open, closeAt+1, append(append([]byte{'{'}, lead...), '}'))
		default:
			// `{ /* comment */ }`: the comment stays, the member goes after it before the bracket.
			return splice(doc, closeAt, closeAt, append([]byte{' '}, lead...))
		}
	}
	first := obj.Members[0].Name.StartOffset
	multiline := ownLine(doc, first) && lineStart(doc, first) > open+1
	indent := lineIndent(doc, first)
	last := obj.Members[len(obj.Members)-1].Value
	lastComma := findComma(doc, last.EndOffset, closeAt)
	if !multiline && lastComma >= 0 {
		// Inline with a trailing comma (`{"a": 1,}`): the new member goes right after that comma and gets one
		// of its own, so the style stays and Delete gives the user's text back.
		return splice(doc, lastComma+1, lastComma+1, append(append([]byte{' '}, lead...), ','))
	}
	if lastComma < 0 {
		doc = splice(doc, last.EndOffset, last.EndOffset, []byte(","))
		closeAt++
	}
	if !multiline {
		return splice(doc, closeAt, closeAt, append([]byte{' '}, lead...))
	}
	if lastComma >= 0 {
		// One member per line with a trailing comma: the new member gets one too.
		lead = append(lead, ',')
	}
	// On its own line: before the closing bracket's line when the bracket has one (the usual style), or
	// right before the bracket when it shares the last member's line.
	if ownLine(doc, closeAt) {
		cl := lineStart(doc, closeAt)
		return splice(doc, cl, cl, append(append(append([]byte(nil), indent...), lead...), eol(doc)...))
	}
	return splice(doc, closeAt, closeAt, append([]byte(eol(doc)+string(indent)), lead...))
}

func memberName(name string) []byte {
	b, _ := json.Marshal(name)
	return b
}

// arrayLayout is how an array is written.
type arrayLayout struct {
	multiline bool   // elements are on their own lines
	indent    []byte // the indentation of the elements' lines
	closeOwn  bool   // the closing bracket is alone on its line
	trailing  bool   // the last element is followed by a comma
}

// layoutOf describes the array at arrV.
func layoutOf(doc []byte, arrV *hujson.Value) arrayLayout {
	open, closeAt := boundsOf(doc, arrV)
	arr := arrV.Value.(*hujson.Array)
	if len(arr.Elements) == 0 {
		return arrayLayout{closeOwn: lineStart(doc, closeAt) > open && wsOnly(doc, lineStart(doc, closeAt), closeAt)}
	}
	first, last := arr.Elements[0], arr.Elements[len(arr.Elements)-1]
	var l arrayLayout
	l.multiline = ownLine(doc, first.StartOffset) && lineStart(doc, first.StartOffset) > open+1
	l.indent = lineIndent(doc, first.StartOffset)
	if l.indent == nil {
		// The first element shares its line with the bracket, but later elements could be on their own
		// lines; treat the array as inline in that case.
		l.multiline = false
	}
	l.closeOwn = l.multiline && ownLine(doc, closeAt)
	l.trailing = findComma(doc, last.EndOffset, closeAt) >= 0
	return l
}

// join joins raws with sep between them.
func join(raws [][]byte, sep string) []byte {
	var b []byte
	for i, r := range raws {
		if i > 0 {
			b = append(b, sep...)
		}
		b = append(b, r...)
	}
	return b
}

// appendElements appends raws to the array at arrV, following the array's layout: one element per line when
// its elements are written so, inline otherwise. Existing elements, comments and whitespace stay as they are;
// the array's trailing-comma style is kept.
func appendElements(doc []byte, arrV *hujson.Value, raws [][]byte) []byte {
	if len(raws) == 0 {
		return doc
	}
	open, closeAt := boundsOf(doc, arrV)
	arr := arrV.Value.(*hujson.Array)
	l := layoutOf(doc, arrV)
	eolStr := eol(doc)
	unit := indentUnit(doc)

	if len(arr.Elements) == 0 {
		if l.closeOwn {
			// `[\n  ]`: the elements go on their own lines before the bracket's line, indented one unit
			// deeper than the bracket's line.
			indent := append(append([]byte(nil), lineIndent(doc, closeAt)...), unit...)
			sep := eolStr + string(indent)
			cl := lineStart(doc, closeAt)
			text := append([]byte(string(indent)), join(raws, sep)...)
			if l.trailing {
				text = append(text, ',')
			}
			return splice(doc, cl, cl, append(text, eolStr...))
		}
		if len(bytes.TrimSpace(doc[open+1:closeAt])) == 0 {
			// `[]` or `[ ]`: `[elem, elem]` on one line.
			return splice(doc, open, closeAt+1, append(append([]byte{'['}, join(raws, ", ")...), ']'))
		}
		// `[ /* comment */ ]`: the comment stays, the elements go after it, before the bracket.
		return splice(doc, closeAt, closeAt, join(raws, ", "))
	}
	last := arr.Elements[len(arr.Elements)-1]
	if !l.multiline {
		// Inline: `[1, 2]` or `[1, 2,]`. With a trailing comma the new elements go right after it and the last
		// of them gets one; otherwise a comma on the last element, then the new ones before the bracket.
		if l.trailing {
			at := findComma(doc, last.EndOffset, closeAt) + 1
			return splice(doc, at, at, append(append([]byte{' '}, join(raws, ", ")...), ','))
		}
		doc = splice(doc, last.EndOffset, last.EndOffset, []byte(","))
		closeAt++
		return splice(doc, closeAt, closeAt, append([]byte{' '}, join(raws, ", ")...))
	}
	// One element per line. Give the last element a comma if it lacks one. Inserting before the closing
	// bracket's line keeps that line (and its indentation) as it is.
	hadTrailing := l.trailing
	if !hadTrailing {
		doc = splice(doc, last.EndOffset, last.EndOffset, []byte(","))
		closeAt++
		last.EndOffset++
	}
	indent := l.indent
	sep := eolStr + string(indent)
	body := []byte(string(indent) + string(join(raws, sep)))
	if hadTrailing {
		body = append(body, ',')
	}
	if ownLine(doc, closeAt) {
		cl := lineStart(doc, closeAt)
		return splice(doc, cl, cl, append(body, eolStr...))
	}
	// The bracket shares the last element's line (`"u"]`): the elements go on their own lines and the bracket
	// stays at the end of the last one.
	return splice(doc, closeAt, closeAt, append([]byte(eolStr), body...))
}

// indentUnit guesses the indentation of the document: two spaces when its indentation uses spaces, a tab
// otherwise.
func indentUnit(doc []byte) []byte {
	for _, line := range bytes.Split(doc, []byte("\n")) {
		if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') && len(bytes.TrimSpace(line)) > 0 {
			if line[0] == '\t' {
				return []byte("\t")
			}
			n := 0
			for n < len(line) && line[n] == ' ' {
				n++
			}
			return bytes.Repeat([]byte(" "), n)
		}
	}
	return []byte("  ")
}

// replaceStale handles quiver's entries (e.Owned) in the array at arrV that aren't in want, such as the entry for
// a rendered file that moved (QVR-32), and repeats of a wanted one: each takes, in order, the place of an entry of want the array lacks, keeping
// its position, comments and layout; the ones left over are removed. It reports whether it changed the tree.
func (e Editor) replaceStale(arrV *hujson.Value, want *hujson.Array) bool {
	arr := arrV.Value.(*hujson.Array)
	have := make(map[string]bool, len(arr.Elements))
	for _, el := range arr.Elements {
		if c, err := canonicalAST(el); err == nil {
			have[string(c)] = true
		}
	}
	wanted := make(map[string]bool, len(want.Elements))
	var missing []hujson.Value
	for _, el := range want.Elements {
		c, err := canonicalAST(el)
		if err != nil {
			continue
		}
		if !have[string(c)] && !wanted[string(c)] {
			missing = append(missing, el)
		}
		wanted[string(c)] = true
	}
	// Stale: quiver's entries that aren't wanted, and repeats of a wanted one (Get would never match otherwise).
	var stale []int
	kept := map[string]bool{}
	for i, el := range arr.Elements {
		if !e.owned(el) {
			continue
		}
		c, err := canonicalAST(el)
		if err != nil {
			continue
		}
		if !wanted[string(c)] || kept[string(c)] {
			stale = append(stale, i)
			continue
		}
		kept[string(c)] = true
	}
	if len(stale) == 0 {
		return false
	}
	var drop []int
	for _, i := range stale {
		if len(missing) == 0 {
			drop = append(drop, i)
			continue
		}
		arr.Elements[i].Value = missing[0].Value
		missing = missing[1:]
	}
	for j := len(drop) - 1; j >= 0; j-- {
		removeAt(arrV, drop[j])
	}
	return true
}

// mergeArray appends the elements of want that aren't in the array at arrV already (by canonical value).
// Existing elements stay exactly as they are.
func mergeArray(doc []byte, arrV *hujson.Value, want *hujson.Array) []byte {
	arr := arrV.Value.(*hujson.Array)
	have := make(map[string]bool, len(arr.Elements))
	for _, el := range arr.Elements {
		if c, err := canonicalAST(el); err == nil {
			have[string(c)] = true
		}
	}
	var raws [][]byte
	for _, el := range want.Elements {
		c, err := canonicalAST(el)
		if err != nil || have[string(c)] {
			continue
		}
		have[string(c)] = true
		raws = append(raws, bytes.TrimSpace(el.Pack()))
	}
	return appendElements(doc, arrV, raws)
}
