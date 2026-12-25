package apply_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/apply/applytest"
)

// asideEntries lists the renamed-aside entries left in dir for path.
func asideEntries(t *testing.T, path string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".*.quiver-retire-*"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// TestRetireVerifiesTheRenamedCopy: Verify runs first on the path itself, before anything is touched, and then
// again on a hidden renamed copy in the same directory (the original path gone); a successful retire removes it,
// backs up the original path, and leaves no aside entries behind.
func TestRetireVerifiesTheRenamedCopy(t *testing.T) {
	h := newHarness(t)
	path := h.p("old/notes.md")
	const content = "my instructions\n"
	h.sb.WriteFile(t, path, content)
	h.plan()

	var calls []string
	verified := false
	out := h.retire(apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName,
		Verify: func(src string) (bool, string, error) {
			calls = append(calls, src)
			if got := string(mustRead(t, src)); got != content {
				t.Errorf("src content = %q, want %q", got, content)
			}
			if len(calls) == 1 {
				if src != path {
					t.Errorf("first Verify on %q, want the path itself", src)
				}
				return true, "", nil
			}
			verified = true
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Errorf("during the second Verify the original path exists (err = %v), want it renamed away", err)
			}
			if filepath.Dir(src) != filepath.Dir(path) {
				t.Errorf("src dir = %q, want the same directory as the original %q", filepath.Dir(src), filepath.Dir(path))
			}
			base := filepath.Base(src)
			if !strings.HasPrefix(base, ".") || !strings.Contains(base, ".quiver-retire-") {
				t.Errorf("src base = %q, want a hidden .quiver-retire- name", base)
			}
			return true, "", nil
		},
	})
	if len(out) != 1 {
		t.Fatalf("outcomes = %+v, want 1", out)
	}
	if !verified || len(calls) != 2 {
		t.Fatalf("Verify calls = %v, want the path, then the renamed copy", calls)
	}
	if o := out[0]; o.Err != nil || !o.Done || o.Change.Action != apply.ActionRetire {
		t.Fatalf("outcome = %+v, want done retire", o)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("retired path still exists: %v", err)
	}
	if left := asideEntries(t, path); len(left) != 0 {
		t.Errorf("aside entries left after retire: %v", left)
	}

	dirs := h.backupDirs()
	if len(dirs) != 1 {
		t.Fatalf("backup directories = %v, want 1", dirs)
	}
	idx := readBackupIndex(t, dirs[0])
	var entry *apply.BackupEntry
	for i := range idx {
		if idx[i].Path == path {
			entry = &idx[i]
		}
	}
	if entry == nil {
		t.Fatalf("backup index = %+v, want an entry for the original path %s", idx, path)
	}
	if got := string(mustRead(t, filepath.Join(dirs[0], entry.Stored))); got != content {
		t.Errorf("backed-up bytes = %q, want %q", got, content)
	}
}

// TestRetireMismatchPutsItBack: a Verify that says the path changed leaves it in place with the reason as the
// outcome's note, byte-for-byte and with the same permissions.
func TestRetireMismatchPutsItBack(t *testing.T) {
	h := newHarness(t)
	path := h.p("old/keep.md")
	const content = "keep me\n"
	const perm = 0o640
	h.sb.WriteFile(t, path, content)
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
	h.plan()
	const reason = "changed since it was imported; left in place"

	out := h.retire(apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName,
		Verify: func(string) (bool, string, error) { return false, reason, nil },
	})
	if len(out) != 1 {
		t.Fatalf("outcomes = %+v, want 1", out)
	}
	o := out[0]
	if o.Done || o.Err != nil || o.Note != reason {
		t.Errorf("outcome = %+v, want not done, no error and Note %q", o, reason)
	}
	if got := string(mustRead(t, path)); got != content {
		t.Errorf("file content = %q, want %q", got, content)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("file not back at its path: %v", err)
	}
	if fi.Mode().Perm() != perm {
		t.Errorf("mode = %v, want %v", fi.Mode().Perm(), os.FileMode(perm))
	}
	if left := asideEntries(t, path); len(left) != 0 {
		t.Errorf("aside entries left: %v", left)
	}
}

// TestRetireDoesNotClobberNewFile: if something new appears at the path while the renamed copy is checked and
// the check fails, the new file stays untouched, and the renamed copy isn't left lying around: it goes into the
// backup set under its own name, and the error says so.
func TestRetireDoesNotClobberNewFile(t *testing.T) {
	h := newHarness(t)
	path := h.p("old/doc.md")
	const original = "original content\n"
	const changed = "changed after the first check\n"
	h.sb.WriteFile(t, path, original)
	h.plan()
	const newContent = "new user file\n"

	n := 0
	out := h.retire(apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName,
		Verify: func(src string) (bool, string, error) {
			n++
			if n == 1 {
				return true, "", nil
			}
			// The renamed copy: someone changed it and put a new file at the path.
			if err := os.WriteFile(src, []byte(changed), 0o600); err != nil {
				t.Fatal(err)
			}
			h.sb.WriteFile(t, path, newContent)
			return false, "changed", nil
		},
	})
	if len(out) != 1 {
		t.Fatalf("outcomes = %+v, want 1", out)
	}
	o := out[0]
	if o.Err == nil || !strings.Contains(o.Err.Error(), "appeared") || !strings.Contains(o.Err.Error(), "backed up") || o.Done {
		t.Errorf("outcome = %+v, want an error saying something appeared and what was there is backed up", o)
	}
	if got := h.sb.ReadFile(t, path); got != newContent {
		t.Errorf("new file at the path = %q, want it untouched (%q)", got, newContent)
	}
	if left := asideEntries(t, path); len(left) != 0 {
		t.Fatalf("aside entries = %v, want none (no orphan)", left)
	}
	dirs := h.backupDirs()
	if len(dirs) != 1 {
		t.Fatalf("backup directories = %v, want 1", dirs)
	}
	var stored []string
	for _, e := range readBackupIndex(t, dirs[0]) {
		stored = append(stored, string(mustRead(t, filepath.Join(dirs[0], e.Stored))))
	}
	if !slices.Contains(stored, original) || !slices.Contains(stored, changed) {
		t.Errorf("backed up = %q, want the original (before the rename) and the changed renamed copy", stored)
	}
}

// TestRetireLeaveKeepsBlock: Leave's bytes are what stays at the path, with the original's permissions.
func TestRetireLeaveKeepsBlock(t *testing.T) {
	h := newHarness(t)
	path := h.p("AGENTS.md")
	const original = "original text\n"
	const perm = 0o640
	h.sb.WriteFile(t, path, original)
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
	h.plan()

	out := h.retire(apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName,
		Verify: alwaysSame,
		Leave:  func(string) ([]byte, error) { return []byte("kept\n"), nil },
	})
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

// TestRetirePreserveFailurePutsBack: when Preserve fails after the backup, the path is never renamed (Preserve
// runs before the rename) and the failure is reported.
func TestRetirePreserveFailurePutsBack(t *testing.T) {
	h := newHarness(t)
	path := h.p("old/preserve.md")
	const original = "to preserve\n"
	h.sb.WriteFile(t, path, original)
	h.plan()
	boom := errors.New("preserve failed")

	out := h.retire(apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName,
		Verify:   alwaysSame,
		Preserve: func(string) error { return boom },
	})
	if len(out) != 1 {
		t.Fatalf("outcomes = %+v, want 1", out)
	}
	o := out[0]
	if o.Err == nil || !errors.Is(o.Err, boom) || o.Done {
		t.Errorf("outcome = %+v, want an error wrapping the Preserve failure", o)
	}
	if got := string(mustRead(t, path)); got != original {
		t.Errorf("original not back in place: %q, want %q", got, original)
	}
	if left := asideEntries(t, path); len(left) != 0 {
		t.Errorf("aside entries left: %v", left)
	}
}

// TestStateWroteExactly: WroteExactly is true only for a path quiver wrote and that still holds exactly what it
// wrote (a file's content and mode, a symlink's target).
func TestStateWroteExactly(t *testing.T) {
	h := newHarness(t)
	file := h.p("managed.txt")
	link := h.p("managed-link")
	h.items = []apply.Item{
		apply.File(file, []byte("hello\n"), 0o644),
		apply.Symlink(link, "/some/where"),
	}
	h.sync()
	st := h.state()
	if !st.WroteExactly(file) {
		t.Errorf("WroteExactly(%s) = false for a file quiver just wrote", file)
	}
	if !st.WroteExactly(link) {
		t.Errorf("WroteExactly(%s) = false for a symlink quiver just wrote", link)
	}
	if st.WroteExactly(h.p("never-written")) {
		t.Errorf("WroteExactly reports a path quiver never wrote")
	}

	// An edit to the file is no longer exactly what quiver wrote.
	h.sb.WriteFile(t, file, "edited\n")
	if st.WroteExactly(file) {
		t.Errorf("WroteExactly(%s) = true after the file was edited", file)
	}
	// Repointing the symlink is no longer what quiver wrote either.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/elsewhere", link); err != nil {
		t.Fatal(err)
	}
	if st.WroteExactly(link) {
		t.Errorf("WroteExactly(%s) = true after the symlink was repointed", link)
	}
}
