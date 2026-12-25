package apply_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
)

// TestRepairRecreatesOnlyItemsDeletedAsWritten: Repair puts back exactly the items quiver recorded and that
// are gone from disk, with their content and modes; a drift edit, an item deleted after its desired content
// changed, and an adopt are untouched, and state.json's sync bookkeeping stays as it was.
func TestRepairRecreatesOnlyItemsDeletedAsWritten(t *testing.T) {
	h := newHarness(t)
	dir := h.p("store")
	dirFile := filepath.Join(dir, "a.txt")
	fileA := h.p("a.txt")
	fileB := h.p("b.txt")
	link := h.p("link")
	linkTarget := h.p("a.txt")
	changed := h.p("changed.txt")
	adopt := h.p("new.txt")

	h.items = []apply.Item{
		apply.Dir(dir, 0o555),
		apply.File(dirFile, []byte("in the dir\n"), 0o644),
		apply.File(fileA, []byte("kept content\n"), 0o600),
		apply.File(fileB, []byte("b v1\n"), 0o644),
		apply.Symlink(link, linkTarget),
		apply.File(changed, []byte("v1\n"), 0o644),
	}
	h.apply(h.plan(), apply.Options{})
	before := h.state()
	if err := os.Chmod(dir, 0o755); err != nil { // make the store directory's files removable (like the store)
		t.Fatal(err)
	}

	// Deleted outside quiver, content unchanged: these are put back.
	for _, p := range []string{fileA, link, dir} {
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
	// Drift: kept.
	if err := os.WriteFile(fileB, []byte("my edit\n"), 0o644); err != nil { // #nosec G306 -- test file
		t.Fatal(err)
	}
	// The desired content changes and the file is deleted: missing, but not as written.
	if err := os.Remove(changed); err != nil {
		t.Fatal(err)
	}
	// An unmanaged file appears where a new item goes: adopt.
	h.sb.WriteFile(t, adopt, "user's own\n")
	h.items = []apply.Item{
		apply.Dir(dir, 0o555),
		apply.File(dirFile, []byte("in the dir\n"), 0o644),
		apply.File(fileA, []byte("kept content\n"), 0o600),
		apply.File(fileB, []byte("b v1\n"), 0o644),
		apply.Symlink(link, linkTarget),
		apply.File(changed, []byte("v2\n"), 0o644),
		apply.File(adopt, []byte("quiver's\n"), 0o644),
	}
	p := h.plan()
	var kept []string
	for _, c := range p.Changes {
		switch c.Item.Path {
		case fileA, link, dir:
			if !c.RecreatesAsWritten() {
				t.Errorf("%s not accepted by RecreatesAsWritten (action %s, recreated %v)", c.Item.Path, c.Action, c.Recreated)
			}
			kept = append(kept, c.Item.Path)
		case dirFile:
			if c.Action != apply.ActionCreate {
				t.Errorf("dir file action = %s, want create", c.Action)
			}
		default:
			if c.RecreatesAsWritten() {
				t.Errorf("%s accepted by RecreatesAsWritten, want it rejected (action %s)", c.Item.Path, c.Action)
			}
		}
	}
	if len(kept) != 3 {
		t.Fatalf("RecreatesAsWritten accepted %v, want the file, link and directory", kept)
	}

	res, err := h.e.Repair(context.Background(), p, apply.Change.RecreatesAsWritten)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Outcomes) != 4 || len(res.Errors()) != 0 {
		t.Fatalf("Repair outcomes = %d (errors %d), want the recreated items and no errors", len(res.Outcomes), len(res.Errors()))
	}
	for _, o := range res.Outcomes {
		if !o.Done || o.Err != nil {
			t.Errorf("outcome = %+v, want done", o)
		}
	}
	if got := string(mustRead(t, fileA)); got != "kept content\n" {
		t.Errorf("fileA = %q", got)
	}
	if fi, err := os.Lstat(fileA); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("fileA mode = %v (%v), want 0600", fi.Mode().Perm(), err)
	}
	if target, err := os.Readlink(link); err != nil || target != linkTarget {
		t.Errorf("link = %q (%v), want %q", target, err, linkTarget)
	}
	if got := string(mustRead(t, dirFile)); got != "in the dir\n" {
		t.Errorf("dir file = %q", got)
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o555 {
		t.Errorf("dir mode = %v (%v), want 0555", fi.Mode().Perm(), err)
	}
	// Never touched: the drift edit, the changed-and-deleted item, the adopt, and the user's file.
	if got := string(mustRead(t, fileB)); got != "my edit\n" {
		t.Errorf("drift edit = %q, want it kept", got)
	}
	if _, err := os.Lstat(changed); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("changed.txt = %v, want still missing", err)
	}
	if got := string(mustRead(t, adopt)); got != "user's own\n" {
		t.Errorf("adopt file = %q, want it untouched", got)
	}

	// The sync bookkeeping is unchanged.
	after := h.state()
	if after.AppliedRevision != before.AppliedRevision || after.Syncs != before.Syncs ||
		!after.LastSync.Equal(before.LastSync) || after.AdoptAllowed != before.AdoptAllowed {
		t.Errorf("state = %+v, want AppliedRevision/Syncs/LastSync/AdoptAllowed as before %+v", after, before)
	}
	if res.AppliedRevision != before.AppliedRevision {
		t.Errorf("res.AppliedRevision = %d, want %d", res.AppliedRevision, before.AppliedRevision)
	}
	// Nothing was backed up.
	if dirs := h.backupDirs(); len(dirs) != 0 {
		t.Errorf("backup dirs = %v, want none", dirs)
	}
	if res.BackupDir != "" {
		t.Errorf("res.BackupDir = %q, want empty", res.BackupDir)
	}
}

// TestRepairWritesStateOnlyWhenItDidSomething: a Repair run with no kept change, or only errors, doesn't write
// (or create) state.json; the file is unchanged byte for byte.
func TestRepairWritesStateOnlyWhenItDidSomething(t *testing.T) {
	// A machine that never synced: nothing to repair leaves no state.json.
	h := newHarness(t)
	h.items = []apply.Item{apply.File(h.p("new.txt"), []byte("v1\n"), 0o644)}
	h.sb.WriteFile(t, h.p("new.txt"), "user's own\n") // an adopt: not repaired
	p := h.plan()
	res, err := h.e.Repair(context.Background(), p, apply.Change.RecreatesAsWritten)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Outcomes) != 0 {
		t.Fatalf("outcomes = %+v, want none", res.Outcomes)
	}
	if _, err := os.Lstat(h.sb.Paths.StateFile()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state.json exists after a Repair that did nothing: %v", err)
	}

	// An error-only run doesn't write state.json either.
	h2 := newHarness(t)
	bad := apply.File(h2.p("bad.txt"), []byte("x"), 0o644)
	bad.Err = errors.New("can't be applied")
	h2.items = []apply.Item{bad}
	p2 := h2.plan()
	res, err = h2.e.Repair(context.Background(), p2, func(apply.Change) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors()) != 1 {
		t.Fatalf("errors = %+v, want the one error", res.Errors())
	}
	if _, err := os.Lstat(h2.sb.Paths.StateFile()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state.json exists after an error-only Repair: %v", err)
	}

	// After a sync: a Repair with nothing to do leaves state.json unchanged (bytes and modification time).
	h3 := newHarness(t)
	h3.items = []apply.Item{apply.File(h3.p("a.txt"), []byte("v1\n"), 0o644)}
	h3.apply(h3.plan(), apply.Options{})
	before, err := os.ReadFile(h3.sb.Paths.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	fiBefore, err := os.Stat(h3.sb.Paths.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h3.p("a.txt"), []byte("my edit\n"), 0o644); err != nil { // #nosec G306 -- test drift
		t.Fatal(err)
	}
	p3 := h3.plan()
	res, err = h3.e.Repair(context.Background(), p3, apply.Change.RecreatesAsWritten)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Outcomes) != 0 {
		t.Fatalf("outcomes = %+v, want none", res.Outcomes)
	}
	after, err := os.ReadFile(h3.sb.Paths.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	fiAfter, err := os.Stat(h3.sb.Paths.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) || !fiBefore.ModTime().Equal(fiAfter.ModTime()) {
		t.Errorf("state.json changed by a Repair that did nothing")
	}
}
