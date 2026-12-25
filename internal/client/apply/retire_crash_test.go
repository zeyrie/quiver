package apply_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/apply/applytest"
)

// crashAfterRename runs h.e.Retire with AfterRetireRename panicking, and checks it panicked and the path was
// renamed aside (a single aside left in its directory).
func crashAfterRename(t *testing.T, h *harness, r apply.Retirement) {
	t.Helper()
	h.e.AfterRetireRename = func(string) { panic("crash") }
	panicked := false
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		_, _ = h.e.Retire(context.Background(), []apply.Retirement{r})
	}()
	h.e.AfterRetireRename = nil
	if !panicked {
		t.Fatal("Retire did not panic in AfterRetireRename; no crash was simulated")
	}
	if _, err := os.Lstat(r.Path); !os.IsNotExist(err) {
		t.Fatalf("after the crash the path still exists (err = %v), want it renamed aside", err)
	}
	asides := asideEntries(t, r.Path)
	if len(asides) != 1 {
		t.Fatalf("aside entries after the crash = %v, want exactly 1", asides)
	}
}

// crashAfterRenameOfFile is crashAfterRename for a file original; it also checks the aside holds the original
// bytes and returns the aside's base name.
func crashAfterRenameOfFile(t *testing.T, h *harness, r apply.Retirement, wantAside string) string {
	t.Helper()
	if fi, err := os.Lstat(r.Path); err == nil && fi.IsDir() {
		t.Fatalf("%s is a directory", r.Path)
	}
	crashAfterRename(t, h, r)
	if _, err := os.Lstat(r.Path); !os.IsNotExist(err) {
		t.Fatalf("after the crash the path still exists (err = %v), want it renamed aside", err)
	}
	asides := asideEntries(t, r.Path)
	if len(asides) != 1 {
		t.Fatalf("aside entries after the crash = %v, want exactly 1", asides)
	}
	if got := string(mustRead(t, asides[0])); got != wantAside {
		t.Errorf("aside content = %q, want the original %q", got, wantAside)
	}
	return filepath.Base(asides[0])
}

// backedUp returns the contents the backup index holds for path, from every backup directory.
func backedUp(t *testing.T, h *harness, path string) []string {
	t.Helper()
	var out []string
	for _, dir := range h.backupDirs() {
		for _, e := range readBackupIndex(t, dir) {
			if e.Path == path {
				b, err := os.ReadFile(filepath.Join(dir, e.Stored))
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, string(b))
			}
		}
	}
	return out
}

// TestRetireCrashAfterRenameIsFinishedNextTime: a retire that crashed right after renaming the path aside left
// the original in the backup set and in Preserve (once), and the renamed copy in its directory. The next sync,
// with a new engine, finishes it: done, the aside kept (again) and removed, the path still gone, Preserve called
// again with the original.
func TestRetireCrashAfterRenameIsFinishedNextTime(t *testing.T) {
	h := newHarness(t)
	path := h.p("old/notes.md")
	const original = "my instructions\n"
	h.sb.WriteFile(t, path, original)
	h.plan()

	preserved := 0
	preserve := func(src string) error {
		preserved++
		if got := string(mustRead(t, src)); got != original {
			t.Errorf("Preserve call %d: src content = %q, want %q", preserved, got, original)
		}
		return nil
	}
	r := apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName,
		Verify: alwaysSame, Preserve: preserve,
	}

	crashAfterRenameOfFile(t, h, r, original)
	if preserved != 1 {
		t.Errorf("Preserve calls after the crash = %d, want 1", preserved)
	}
	if got := backedUp(t, h, path); len(got) != 1 || got[0] != original {
		t.Errorf("backed up for the path = %q, want the original once (%q)", got, original)
	}

	h2 := newHarnessShared(h)
	h2.plan()
	out := h2.retire(r)
	if len(out) != 1 {
		t.Fatalf("outcomes = %+v, want 1", out)
	}
	o := out[0]
	if o.Err != nil || !o.Done || !strings.Contains(o.Note, "finished an interrupted retire") {
		t.Errorf("outcome = %+v, want done with no error and a note it finished an interrupted retire", o)
	}
	if left := asideEntries(t, path); len(left) != 0 {
		t.Errorf("aside entries left after the next run: %v", left)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("path exists after the next run (err = %v), want it still missing", err)
	}
	if preserved != 2 {
		t.Errorf("Preserve calls in total = %d, want 2 (again on the next run)", preserved)
	}
}

// TestRetireCrashAfterRenameWithLeave: a crash after the rename, then the next sync with a Leave: the path ends
// up holding Leave's bytes with the original's mode, and no aside is left.
func TestRetireCrashAfterRenameWithLeave(t *testing.T) {
	h := newHarness(t)
	path := h.p("AGENTS.md")
	const original = "original text\n"
	const perm = 0o640
	h.sb.WriteFile(t, path, original)
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
	h.plan()

	r := apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName,
		Verify: alwaysSame,
		Leave:  func(string) ([]byte, error) { return []byte("kept\n"), nil },
	}
	crashAfterRenameOfFile(t, h, r, original)

	h2 := newHarnessShared(h)
	h2.plan()
	out := h2.retire(r)
	if len(out) != 1 {
		t.Fatalf("outcomes = %+v, want 1", out)
	}
	if o := out[0]; o.Err != nil || !o.Done {
		t.Fatalf("outcome = %+v, want done", o)
	}
	if got := string(mustRead(t, path)); got != "kept\n" {
		t.Errorf("path content = %q, want %q", got, "kept\n")
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != perm {
		t.Errorf("mode = %v, want the original's %v", fi.Mode().Perm(), os.FileMode(perm))
	}
	if left := asideEntries(t, path); len(left) != 0 {
		t.Errorf("aside entries left: %v", left)
	}
}

// TestRetireCrashAfterRenameOfADirectory: the same crash for a retired directory; the next sync removes it
// completely (no aside), and its backup holds both files with the original contents.
func TestRetireCrashAfterRenameOfADirectory(t *testing.T) {
	h := newHarness(t)
	dir := h.p("old/skill")
	const skillMD = "---\nname: skill\n---\nSkill\n"
	const runSh = "#!/bin/sh\necho hi\n"
	h.sb.WriteFile(t, filepath.Join(dir, "SKILL.md"), skillMD)
	h.sb.WriteFile(t, filepath.Join(dir, "scripts", "run.sh"), runSh)
	h.plan()

	r := apply.Retirement{
		Target: applytest.FakeName, Path: dir, Label: "skill skill", ReplacedBy: applytest.FakeName,
		Verify: alwaysSame,
	}
	crashAfterRename(t, h, r)

	h2 := newHarnessShared(h)
	h2.plan()
	out := h2.retire(r)
	if len(out) != 1 {
		t.Fatalf("outcomes = %+v, want 1", out)
	}
	if o := out[0]; o.Err != nil || !o.Done || !strings.Contains(o.Note, "finished an interrupted retire") {
		t.Fatalf("outcome = %+v, want done with a note it finished an interrupted retire", o)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("directory exists after the next run (err = %v), want it gone", err)
	}
	if left := asideEntries(t, dir); len(left) != 0 {
		t.Errorf("aside entries left: %v", left)
	}
	dirs := h.backupDirs()
	if len(dirs) == 0 {
		t.Fatal("no backup directories")
	}
	rel, err := filepath.Rel(h.sb.Paths.Home, dir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range dirs {
		base := filepath.Join(d, "home", rel)
		md, errMD := os.ReadFile(filepath.Join(base, "SKILL.md"))
		sh, errSH := os.ReadFile(filepath.Join(base, "scripts", "run.sh"))
		if errMD == nil && errSH == nil {
			found = true
			if string(md) != skillMD {
				t.Errorf("backed up SKILL.md = %q, want %q", md, skillMD)
			}
			if string(sh) != runSh {
				t.Errorf("backed up scripts/run.sh = %q, want %q", sh, runSh)
			}
		}
	}
	if !found {
		t.Errorf("no backup directory holds both files of %s (backup dirs: %v)", dir, dirs)
	}
}

// TestRetireRecoveryUndoesAChangedOriginal: if the renamed copy was edited after the crash, the next sync puts
// it back at the path and reports it as undone, done false, no error.
func TestRetireRecoveryUndoesAChangedOriginal(t *testing.T) {
	h := newHarness(t)
	path := h.p("old/notes.md")
	const original = "my instructions\n"
	const edited = "edited\n"
	h.sb.WriteFile(t, path, original)
	h.plan()

	r := apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName,
		Verify: func(src string) (bool, string, error) {
			b, err := os.ReadFile(src)
			if err != nil {
				return false, "", err
			}
			if string(b) != original {
				return false, "changed since it was imported; left in place", nil
			}
			return true, "", nil
		},
	}
	crashAfterRenameOfFile(t, h, r, original)
	aside := asideEntries(t, path)[0]
	if err := os.WriteFile(aside, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}

	h2 := newHarnessShared(h)
	h2.plan()
	out := h2.retire(r)
	if len(out) != 1 {
		t.Fatalf("outcomes = %+v, want 1", out)
	}
	o := out[0]
	if o.Done || o.Err != nil {
		t.Errorf("outcome = %+v, want not done and no error", o)
	}
	if !strings.HasPrefix(o.Note, "an interrupted retire was undone:") {
		t.Errorf("Note = %q, want it to start with %q", o.Note, "an interrupted retire was undone:")
	}
	if got := string(mustRead(t, path)); got != edited {
		t.Errorf("path content = %q, want the edited renamed copy put back (%q)", got, edited)
	}
	if left := asideEntries(t, path); len(left) != 0 {
		t.Errorf("aside entries left: %v", left)
	}
}

// TestRetireRecoveryReportsWhatItCantCheck: if Verify fails with an error on the renamed copy, the outcome is
// an error naming the aside, and the aside is left where it is with its original content.
func TestRetireRecoveryReportsWhatItCantCheck(t *testing.T) {
	h := newHarness(t)
	path := h.p("old/notes.md")
	const original = "my instructions\n"
	h.sb.WriteFile(t, path, original)
	h.plan()

	boom := errors.New("can't check this")
	// The same Verify as the next run's: it can't check a renamed copy, so the first retire must be crashed
	// after its rename.
	r := apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName,
		Verify: func(src string) (bool, string, error) {
			if src == path {
				return true, "", nil
			}
			return false, "", boom
		},
	}
	base := crashAfterRenameOfFile(t, h, r, original)

	h2 := newHarnessShared(h)
	h2.plan()
	out := h2.retire(r)
	if len(out) != 1 {
		t.Fatalf("outcomes = %+v, want 1", out)
	}
	o := out[0]
	if o.Err == nil || o.Done {
		t.Errorf("outcome = %+v, want an error and not done", o)
	}
	if o.Err != nil && !strings.Contains(o.Err.Error(), base) {
		t.Errorf("Err = %q, want it to name the aside %q", o.Err, base)
	}
	asides := asideEntries(t, path)
	if len(asides) != 1 || filepath.Base(asides[0]) != base {
		t.Fatalf("aside entries = %v, want only %s left in place", asides, base)
	}
	if got := string(mustRead(t, asides[0])); got != original {
		t.Errorf("aside content = %q, want the original %q left alone", got, original)
	}
}

// TestRetireMissingWithoutAsideIsAlreadyGone: a path that never existed and has no renamed copy is done as
// "already gone" without asking Verify anything.
func TestRetireMissingWithoutAsideIsAlreadyGone(t *testing.T) {
	h := newHarness(t)
	path := h.p("old/never-existed.md")
	h.plan()

	verifyCalls := 0
	out := h.retire(apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName,
		Verify: func(string) (bool, string, error) {
			verifyCalls++
			return true, "", nil
		},
	})
	if len(out) != 1 {
		t.Fatalf("outcomes = %+v, want 1", out)
	}
	o := out[0]
	if o.Err != nil || !o.Done || o.Note != "already gone" {
		t.Errorf("outcome = %+v, want done with Note %q and no error", o, "already gone")
	}
	if verifyCalls != 0 {
		t.Errorf("Verify called %d times, want never", verifyCalls)
	}
}
