package apply

import "testing"

const (
	tb = "<!-- quiver:begin -->"
	te = "<!-- quiver:end -->"
)

func TestSetBlock(t *testing.T) {
	cases := []struct {
		name, doc, body, want string
	}{
		{"empty file", "", "hello", tb + "\nhello\n" + te + "\n"},
		{"append after user text", "# mine\n", "hi\n", "# mine\n\n" + tb + "\nhi\n" + te + "\n"},
		{"append, no trailing newline", "# mine", "hi", "# mine\n\n" + tb + "\nhi\n" + te + "\n"},
		{
			"replace keeps everything around it",
			"top\n  " + tb + "  \nold\nlines\n" + te + "\nbottom\nno newline",
			"new\n",
			"top\n  " + tb + "  \nnew\n" + te + "\nbottom\nno newline",
		},
		{"empty body", "a\n" + tb + "\nx\n" + te + "\n", "", "a\n" + tb + "\n" + te + "\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := setBlock([]byte(c.doc), tb, te, []byte(c.body))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != c.want {
				t.Fatalf("got\n%q\nwant\n%q", got, c.want)
			}
		})
	}
}

func TestRemoveBlockRoundTrip(t *testing.T) {
	for _, doc := range []string{"", "# mine\n", "# mine", "a\n\nb\n"} {
		with, err := setBlock([]byte(doc), tb, te, []byte("managed\n"))
		if err != nil {
			t.Fatal(err)
		}
		without, err := removeBlock(with, tb, te)
		if err != nil {
			t.Fatal(err)
		}
		want := doc
		if doc == "# mine" {
			want = "# mine\n" // the newline added before appending stays
		}
		if string(without) != want {
			t.Errorf("doc %q: after set+remove got %q", doc, without)
		}
	}
	mid := "a\n" + tb + "\nx\n" + te + "\nb\n"
	out, _ := removeBlock([]byte(mid), tb, te)
	if string(out) != "a\nb\n" {
		t.Errorf("remove from middle: %q", out)
	}
}

func TestMalformedBlocks(t *testing.T) {
	for _, doc := range []string{tb + "\nno end\n", tb + "\n" + tb + "\n" + te + "\n"} {
		if _, err := setBlock([]byte(doc), tb, te, []byte("x")); err == nil {
			t.Errorf("setBlock accepted %q", doc)
		}
	}
}
