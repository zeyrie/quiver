package jsonc_test

import (
	"testing"

	"github.com/zeyrie/quiver/internal/client/jsonc"
)

// QVR-32: Set on a `name[]` array replaces quiver's entries (Owned) that aren't wanted any more, in place, and
// removes the ones left over; the user's entries, comments and layout stay byte for byte.
func TestSetReplacesStaleOwnedEntries(t *testing.T) {
	owned := map[string]bool{"/old/rendered/opencode.md": true, "/older/rendered/opencode.md": true, "/new/rendered/opencode.md": true}
	ed := jsonc.Editor{Owned: func(v string) bool { return owned[v] }}
	cases := []struct{ name, doc, want string }{
		{
			name: "replaced in place, with its comment",
			doc: `{
  "instructions": [
    "~/mine.md", // mine
    "/old/rendered/opencode.md", // quiver's
    "/old/rendered/opencode.md.bak",
  ],
}
`,
			want: `{
  "instructions": [
    "~/mine.md", // mine
    "/new/rendered/opencode.md", // quiver's
    "/old/rendered/opencode.md.bak",
  ],
}
`,
		},
		{
			name: "one-line array, only quiver's entry",
			doc:  `{"instructions": ["/old/rendered/opencode.md"], "theme": "dark"}` + "\n",
			want: `{"instructions": ["/new/rendered/opencode.md"], "theme": "dark"}` + "\n",
		},
		{
			name: "two stale entries: the first is replaced, the second removed",
			doc: `{
  "instructions": [
    "/older/rendered/opencode.md",
    "~/mine.md",
    "/old/rendered/opencode.md"
  ]
}
`,
			want: `{
  "instructions": [
    "/new/rendered/opencode.md",
    "~/mine.md"
  ]
}
`,
		},
		{
			name: "the wanted entry is already there: the stale one goes",
			doc:  `{"instructions": ["/new/rendered/opencode.md", "/old/rendered/opencode.md", "~/mine.md"]}` + "\n",
			want: `{"instructions": ["/new/rendered/opencode.md", "~/mine.md"]}` + "\n",
		},
		{
			name: "a repeated wanted entry goes (found by FuzzStale)",
			doc:  `{"instructions": ["/new/rendered/opencode.md", "~/mine.md", "/new/rendered/opencode.md", "/old/rendered/opencode.md"]}` + "\n",
			want: `{"instructions": ["/new/rendered/opencode.md", "~/mine.md"]}` + "\n",
		},
		{
			name: "nothing stale: unchanged",
			doc:  `{"instructions": ["~/mine.md", "/new/rendered/opencode.md"]}` + "\n",
			want: `{"instructions": ["~/mine.md", "/new/rendered/opencode.md"]}` + "\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := ed.Set([]byte(c.doc), "instructions[]", []byte(`["/new/rendered/opencode.md"]`))
			if err != nil {
				t.Fatal(err)
			}
			if string(out) != c.want {
				t.Fatalf("got:\n%s\nwant:\n%s", out, c.want)
			}
			// Get then sees exactly the desired value: no lasting drift.
			got, ok, err := ed.Get(out, "instructions[]")
			if err != nil || !ok || string(got) != `["/new/rendered/opencode.md"]` {
				t.Fatalf("Get after Set = %s %v %v", got, ok, err)
			}
		})
	}
}

// Without Owned every entry is the user's: Set only appends, as before.
func TestSetWithoutOwnedOnlyAppends(t *testing.T) {
	doc := `{"instructions": ["/old/rendered/opencode.md"]}` + "\n"
	out, err := jsonc.Editor{}.Set([]byte(doc), "instructions[]", []byte(`["/new/rendered/opencode.md"]`))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"instructions": ["/old/rendered/opencode.md", "/new/rendered/opencode.md"]}` + "\n"; string(out) != want {
		t.Fatalf("got %s", out)
	}
}
