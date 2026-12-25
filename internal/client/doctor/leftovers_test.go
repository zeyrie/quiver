package doctor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLeftovers(t *testing.T) {
	dir := t.TempDir()
	aside := filepath.Join(dir, ".CLAUDE.md.quiver-retire-abc123")
	if err := os.WriteFile(aside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A file with the original's name isn't there (nothing at CLAUDE.md yet). Names that aren't retire leftovers
	// are ignored.
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".quiver-retire-abc", ".foo.other-abc"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("y"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Leftovers([]string{dir, filepath.Join(dir, "missing")})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("Leftovers = %+v, want one", got)
	}
	l := got[0]
	if l.Original != filepath.Join(dir, "CLAUDE.md") || l.Path != aside {
		t.Errorf("leftover = %+v, want original CLAUDE.md and the aside", l)
	}
	if !l.OriginalFree {
		t.Errorf("OriginalFree = false, want true (nothing at CLAUDE.md)")
	}
	// With a file at the original's path: not free.
	if err := os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = Leftovers([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].OriginalFree {
		t.Errorf("Leftovers with original present = %+v, want OriginalFree false", got)
	}
}
