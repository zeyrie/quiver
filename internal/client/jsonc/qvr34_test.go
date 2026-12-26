package jsonc_test

import (
	"testing"

	"github.com/zeyrie/quiver/internal/client/jsonc"
)

// ownedBy is an editor for which only the entry v is quiver's.
func ownedBy(v string) jsonc.Editor {
	return jsonc.Editor{Owned: func(s string) bool { return s == v }}
}

// Adding to an inline object or array keeps its trailing comma, and deleting what was added gives the user's
// text back byte for byte (QVR-34).
func TestInlineTrailingCommaKept(t *testing.T) {
	cases := []struct{ name, doc, key, val, want string }{
		{"object", `{"a": 1,}`, "b", `2`, `{"a": 1, "b": 2,}`},
		{"object, space before the brace", `{"a": 1, }`, "b", `2`, `{"a": 1, "b": 2, }`},
		{"object, comment after the comma", `{"a": 1, /* c */}`, "b", `2`, `{"a": 1, "b": 2, /* c */}`},
		{"object, nested", `{"mcp": {"x": 1,}}`, "mcp.y", `2`, `{"mcp": {"x": 1, "y": 2,}}`},
		{"object, no trailing comma", `{"a": 1}`, "b", `2`, `{"a": 1, "b": 2}`},
		{"array", `{"instructions": ["u",]}`, "instructions[]", `["/x"]`, `{"instructions": ["u", "/x",]}`},
		{"array, comment after the comma", `{"instructions": ["u", /* c */]}`, "instructions[]", `["/x"]`, `{"instructions": ["u", "/x", /* c */]}`},
		{"array, two new elements", `{"instructions": ["u",]}`, "instructions[]", `["/x", "/y"]`, `{"instructions": ["u", "/x", "/y",]}`},
		{"array, no trailing comma", `{"instructions": ["u"]}`, "instructions[]", `["/x"]`, `{"instructions": ["u", "/x"]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := set(t, c.doc, c.key, c.val)
			if got != c.want {
				t.Fatalf("Set: got %q, want %q", got, c.want)
			}
			back := got
			if c.key == "instructions[]" {
				// Remove the added elements one by one, as an owned editor would.
				for _, el := range []string{"/x", "/y"} {
					out, err := ownedBy(el).Delete([]byte(back), "instructions[]")
					if err != nil {
						t.Fatal(err)
					}
					back = string(out)
				}
			} else {
				back = del(t, got, c.key)
			}
			if back != c.doc {
				t.Fatalf("Delete didn't give the text back: %q → %q → %q", c.doc, got, back)
			}
		})
	}
}
