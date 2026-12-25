package apply_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/apply/applytest"
)

// TestRetireLeftoverRoundTrip: RetireLeftover is the inverse of the name an interrupted retire leaves aside.
func TestRetireLeftoverRoundTrip(t *testing.T) {
	for _, base := range []string{"CLAUDE.md", "AGENTS.md", "notes.md", "my-file.md"} {
		name := "." + base + ".quiver-retire-" + "abcd1234efgh"
		got, ok := apply.RetireLeftover(name)
		if !ok || got != base {
			t.Errorf("RetireLeftover(%q) = %q, %v; want %q, true", name, got, ok, base)
		}
	}
	for _, name := range []string{
		"CLAUDE.md", ".CLAUDE.md", ".CLAUDE.md.quiver-retire-", ".quiver-retire-abc", ".a.quiver-retire-a/b",
		"..quiver-retire-abc", ".a.other-abc",
	} {
		if got, ok := apply.RetireLeftover(name); ok {
			t.Errorf("RetireLeftover(%q) = %q, true; want false", name, got)
		}
	}

	// The round trip with what a crashed Retire actually leaves: the aside's base name gives back the
	// original's base name.
	h := newHarness(t)
	path := h.p("old/CLAUDE.md")
	h.sb.WriteFile(t, path, "the original\n")
	h.plan()
	crashAfterRename(t, h, apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName, Verify: alwaysSame,
	})
	asides := asideEntries(t, path)
	if len(asides) != 1 {
		t.Fatalf("asides = %v, want one", asides)
	}
	if got, ok := apply.RetireLeftover(filepath.Base(asides[0])); !ok || got != filepath.Base(path) {
		t.Errorf("RetireLeftover(%q) = %q, %v; want %q", filepath.Base(asides[0]), got, ok, filepath.Base(path))
	}
}

// TestRecoverRetiresFinishesInterruptedRetire: an aside left by a crashed retire is finished by RecoverRetires
// exactly like Retire's own recovery, and a retirement with no aside is skipped (nothing is retired).
func TestRecoverRetiresFinishesInterruptedRetire(t *testing.T) {
	h := newHarness(t)
	path := h.p("old/CLAUDE.md")
	const original = "my instructions\n"
	h.sb.WriteFile(t, path, original)
	h.plan()
	r := apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName, Verify: alwaysSame,
	}
	crashAfterRenameOfFile(t, h, r, original)

	h2 := newHarnessShared(h)
	h2.plan()
	h2.clk.Advance(time.Minute)
	out, err := h2.e.RecoverRetires(context.Background(), []apply.Retirement{r})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || !out[0].Done || out[0].Err != nil || out[0].Note != "finished an interrupted retire" {
		t.Fatalf("RecoverRetires outcomes = %+v, want one done outcome 'finished an interrupted retire'", out)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("path still exists (err %v), want retired", err)
	}
	if asides := asideEntries(t, path); len(asides) != 0 {
		t.Errorf("asides left = %v, want none", asides)
	}
	// The recovery kept the original in the backups and put the restore record copy there too.
	if got := backedUp(t, h, path); len(got) != 2 || got[0] != original || got[1] != original {
		t.Errorf("backed up copies = %q, want the original kept twice (the crashed retire's and the recovery's)", got)
	}
	h3 := newHarnessShared(h)
	h3.plan()
	h3.clk.Advance(2 * time.Minute)
	out3, err := h3.e.RecoverRetires(context.Background(), []apply.Retirement{r})
	if err != nil {
		t.Fatal(err)
	}
	if len(out3) != 0 {
		t.Errorf("a second RecoverRetires made %+v, want nothing left to recover", out3)
	}
}

// TestRecoverRetiresNeverStartsAnOrdinaryRetire: with no renamed copy aside, RecoverRetires does nothing: no
// outcome (also when the replacing target isn't enabled or Verify is nil), the path untouched, Verify never
// called and nothing backed up.
func TestRecoverRetiresNeverStartsAnOrdinaryRetire(t *testing.T) {
	h := newHarness(t)
	path := h.p("old/AGENTS.md")
	h.sb.WriteFile(t, path, "still here\n")
	h.plan()

	verifyCalls := 0
	out, err := h.e.RecoverRetires(context.Background(), []apply.Retirement{{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName,
		Verify: func(string) (bool, string, error) { verifyCalls++; return true, "", nil },
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 0 {
		t.Errorf("outcomes = %+v, want none", out)
	}
	if verifyCalls != 0 {
		t.Errorf("Verify called %d times, want never", verifyCalls)
	}
	if got := string(mustRead(t, path)); got != "still here\n" {
		t.Errorf("path = %q, want untouched", got)
	}
	if dirs := h.backupDirs(); len(dirs) != 0 {
		t.Errorf("backup dirs = %v, want none", dirs)
	}
	// ReplacedBy not enabled and no aside: still no outcome.
	out, err = h.e.RecoverRetires(context.Background(), []apply.Retirement{{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: "disabled-target", Verify: alwaysSame,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 0 {
		t.Errorf("outcomes with ReplacedBy not enabled and no aside = %+v, want none", out)
	}
	// Verify nil and no aside: no outcome either.
	out, err = h.e.RecoverRetires(context.Background(), []apply.Retirement{{Target: applytest.FakeName, Path: path, ReplacedBy: applytest.FakeName}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 0 {
		t.Errorf("outcomes with Verify nil and no aside = %+v, want none", out)
	}
	if got := string(mustRead(t, path)); got != "still here\n" {
		t.Errorf("path = %q, want untouched", got)
	}
}

// TestRecoverRetiresLeavesTheRestForSync: an aside that changed since the import is put back (the path is
// free), nothing is retired, and the note says the rest is left for quiver sync.
func TestRecoverRetiresLeavesTheRestForSync(t *testing.T) {
	h := newHarness(t)
	path := h.p("old/CLAUDE.md")
	h.sb.WriteFile(t, path, "imported text\n")
	h.plan()
	altered := func(src string) (bool, string, error) {
		if src != path {
			return false, "changed since it was imported; left in place", nil
		}
		return true, "", nil
	}
	crashAfterRename(t, h, apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName, Verify: altered,
	})

	h2 := newHarnessShared(h)
	h2.plan()
	out, err := h2.e.RecoverRetires(context.Background(), []apply.Retirement{{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName, Verify: altered,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].Done || out[0].Err != nil {
		t.Fatalf("outcomes = %+v, want one outcome, not done, no error", out)
	}
	if !strings.Contains(out[0].Note, "the rest is left for quiver sync") {
		t.Errorf("note = %q, want it to say the rest is left for quiver sync", out[0].Note)
	}
	if got := string(mustRead(t, path)); got != "imported text\n" {
		t.Errorf("path = %q, want the original put back", got)
	}
}
