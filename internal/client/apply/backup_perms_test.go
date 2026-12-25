package apply_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/apply/applytest"
)

// An ordinary sync backup is 0600 whatever the original's mode, the index records the original's mode, and
// RestoreBackup puts the file back byte for byte with it.
func TestSyncBackupIsPrivateAndRestoresTheMode(t *testing.T) {
	h := newHarness(t)
	path := h.p("config.json")
	const original = "{\"token\": \"fake-not-real\"}\n"
	h.sb.WriteFile(t, path, original)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	h.items = []apply.Item{apply.File(path, []byte("quiver's\n"), 0o644)}
	h.apply(h.plan(), apply.Options{AdoptConfirmed: true})

	dirs := h.backupDirs()
	if len(dirs) != 1 {
		t.Fatalf("backup dirs = %v", dirs)
	}
	idx := readBackupIndex(t, dirs[0])
	if len(idx) != 1 || idx[0].Path != path || idx[0].Perms["."] != 0o644 {
		t.Fatalf("index = %+v, want the path with perms 0644", idx)
	}
	stored := filepath.Join(dirs[0], idx[0].Stored)
	if fi, err := os.Stat(stored); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("stored copy: %v %v, want 0600", fi, err)
	}
	for d := filepath.Dir(stored); d != filepath.Dir(dirs[0]); d = filepath.Dir(d) {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("backup directory %s: %v %v, want 0700", d, fi, err)
		}
	}

	if err := apply.RestoreBackup(dirs[0], idx[0]); err == nil {
		t.Fatal("RestoreBackup replaced the file at the path")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := apply.RestoreBackup(dirs[0], idx[0]); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, path); !bytes.Equal(got, []byte(original)) {
		t.Fatalf("restored = %q", got)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("restored mode: %v %v, want 0644", fi, err)
	}
	escape := idx[0]
	escape.Stored = filepath.Join("..", "elsewhere")
	if err := apply.RestoreBackup(dirs[0], escape); err == nil {
		t.Fatal("RestoreBackup read outside its backup directory")
	}
}

// Codex's AGENTS.md crashed after its rename: the next sync's apply writes a block-only file at the path before the
// retire runs. The retire sees the path Finished and the renamed copy still the imported original: it keeps that
// copy (backups, Preserve) and removes it. Done, no copy left, nothing "kept".
func TestRetireFinishesWhenThePathIsAlreadyFinished(t *testing.T) {
	h := newHarness(t)
	path := h.p("AGENTS.md")
	const original = "the user's instructions\n"
	const block = "<!-- block -->\n"
	h.sb.WriteFile(t, path, original)
	h.plan()
	preserved := 0
	r := apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName,
		Verify: func(src string) (bool, string, error) {
			return string(mustRead(t, src)) == original, "changed", nil
		},
		Leave:    func(string) ([]byte, error) { return []byte(block), nil },
		Finished: func(p string) (bool, error) { return string(mustRead(t, p)) == block, nil },
		Preserve: func(src string) error {
			preserved++
			if got := string(mustRead(t, src)); got != original {
				t.Errorf("Preserve got %q", got)
			}
			return nil
		},
	}
	crashAfterRenameOfFile(t, h, r, original)
	h.sb.WriteFile(t, path, block) // what the next sync's apply writes

	h2 := newHarnessShared(h)
	h2.plan()
	out := h2.retire(r)
	if len(out) != 1 || out[0].Err != nil || !out[0].Done || out[0].Note != "finished an interrupted retire" {
		t.Fatalf("outcome = %+v", out)
	}
	if left := asideEntries(t, path); len(left) != 0 {
		t.Fatalf("renamed copies left: %v", left)
	}
	if got := h.sb.ReadFile(t, path); got != block {
		t.Fatalf("path = %q, want the block left alone", got)
	}
	if preserved != 2 {
		t.Fatalf("Preserve calls = %d, want 2 (before the rename, and again on recovery)", preserved)
	}
	if got := backedUp(t, h, path); len(got) == 0 || got[len(got)-1] != original {
		t.Fatalf("backups for the path = %q", got)
	}

	// A later sync: the path is Finished and no copy is left: done, without Verify's "changed".
	out = h2.retire(r)
	if len(out) != 1 || !out[0].Done || out[0].Err != nil {
		t.Fatalf("again = %+v", out)
	}
}

// A renamed copy that's the original, with another file (not quiver's) at the path now: kept in the backups and
// the restore record and removed, never left lying around; the path itself goes through the ordinary retire.
func TestRetireRecoveryWithAnotherFileAtThePath(t *testing.T) {
	h := newHarness(t)
	path := h.p("notes.md")
	const original = "original\n"
	h.sb.WriteFile(t, path, original)
	h.plan()
	r := apply.Retirement{
		Target: applytest.FakeName, Path: path, Label: "instructions", ReplacedBy: applytest.FakeName,
		Verify: func(src string) (bool, string, error) {
			return string(mustRead(t, src)) == original, "changed since it was imported; left in place", nil
		},
	}
	crashAfterRenameOfFile(t, h, r, original)
	h.sb.WriteFile(t, path, "something new\n")

	h2 := newHarnessShared(h)
	h2.plan()
	out := h2.retire(r)
	if len(out) != 1 || out[0].Err != nil || out[0].Done {
		t.Fatalf("outcome = %+v, want not done", out)
	}
	if want := "an interrupted retire left the original aside; it's in the backups and the restore record; changed since it was imported; left in place"; out[0].Note != want {
		t.Fatalf("note = %q, want %q", out[0].Note, want)
	}
	if left := asideEntries(t, path); len(left) != 0 {
		t.Fatalf("renamed copies left: %v", left)
	}
	if got := h.sb.ReadFile(t, path); got != "something new\n" {
		t.Fatalf("path = %q", got)
	}
}
