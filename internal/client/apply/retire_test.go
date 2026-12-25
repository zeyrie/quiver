package apply_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/apply/applytest"
)

// alwaysSame is a Verify check that says the path still holds what was imported.
func alwaysSame(string) (bool, string, error) { return true, "", nil }

// retire runs the engine's Retire and fails the test on a returned error.
func (h *harness) retire(rs ...apply.Retirement) []apply.Outcome {
	h.t.Helper()
	h.clk.Advance(time.Minute)
	out, err := h.e.Retire(context.Background(), rs)
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

// backupDirs lists the backup directories under Backups().
func (h *harness) backupDirs() []string {
	h.t.Helper()
	dirs, err := filepath.Glob(filepath.Join(h.sb.Paths.Backups(), "*"))
	if err != nil {
		h.t.Fatal(err)
	}
	return dirs
}

func readBackupIndex(t *testing.T, dir string) []apply.BackupEntry {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entries []apply.BackupEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		t.Fatal(err)
	}
	return entries
}

// TestRetireBacksUpAndRemoves: a retired file and a retired directory are copied into one backup directory,
// listed in its index with reason "retire", and removed from their original places.
func TestRetireBacksUpAndRemoves(t *testing.T) {
	h := newHarness(t)
	notes := h.p("old/notes.md")
	skill := h.p("old/skill")
	const notesContent = "my notes\n"
	const skillMD = "---\nname: skill\n---\nSkill\n"
	const runSh = "#!/bin/sh\necho hi\n"
	h.sb.WriteFile(t, notes, notesContent)
	h.sb.WriteFile(t, filepath.Join(skill, "SKILL.md"), skillMD)
	h.sb.WriteFile(t, filepath.Join(skill, "scripts", "run.sh"), runSh)
	h.plan()

	out := h.retire(
		apply.Retirement{Target: applytest.FakeName, Path: notes, Label: "instructions", ReplacedBy: applytest.FakeName, Verify: alwaysSame},
		apply.Retirement{Target: applytest.FakeName, Path: skill, Label: "skill skill", ReplacedBy: applytest.FakeName, Verify: alwaysSame},
	)
	if len(out) != 2 {
		t.Fatalf("outcomes = %+v, want 2", out)
	}
	for i, o := range out {
		if o.Err != nil || !o.Done || o.Change.Action != apply.ActionRetire {
			t.Errorf("outcome %d: done=%v action=%s err=%v", i, o.Done, o.Change.Action, o.Err)
		}
	}
	if _, err := os.Lstat(notes); !os.IsNotExist(err) {
		t.Errorf("retired file still there: %v", err)
	}
	if _, err := os.Lstat(skill); !os.IsNotExist(err) {
		t.Errorf("retired directory still there: %v", err)
	}

	dirs := h.backupDirs()
	if len(dirs) != 1 {
		t.Fatalf("backup directories = %v, want 1", dirs)
	}
	// Backups keep their path relative to HOME under home/.
	rel := func(p string) string {
		r, err := filepath.Rel(h.sb.Paths.Home, p)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for p, want := range map[string]string{
		filepath.Join(dirs[0], "home", rel(notes)):                      notesContent,
		filepath.Join(dirs[0], "home", rel(skill), "SKILL.md"):          skillMD,
		filepath.Join(dirs[0], "home", rel(skill), "scripts", "run.sh"): runSh,
	} {
		if got := string(mustRead(t, p)); got != want {
			t.Errorf("backup %s = %q, want %q", p, got, want)
		}
	}

	idx := readBackupIndex(t, dirs[0])
	if len(idx) != 2 {
		t.Fatalf("index.json = %+v, want 2 entries", idx)
	}
	for _, e := range idx {
		if e.Reason != apply.ActionRetire || e.Target != applytest.FakeName {
			t.Errorf("index entry %+v, want reason retire for target %s", e, applytest.FakeName)
		}
	}
	seen := map[string]bool{}
	for _, e := range idx {
		seen[e.Path] = true
	}
	if !seen[notes] || !seen[skill] {
		t.Errorf("index paths = %v, want both %s and %s", seen, notes, skill)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestRetireLeavesChangedAndMissing: a path edited since the import is kept and reported, a missing path is
// reported as already gone (done, since there's nothing left to remove), and a failed check is an item error
// with the path kept.
func TestRetireLeavesChangedAndMissing(t *testing.T) {
	h := newHarness(t)
	h.plan()

	changed := h.p("changed.md")
	h.sb.WriteFile(t, changed, "edited since import\n")
	missing := h.p("missing.md")
	checkErr := h.p("check-err.md")
	h.sb.WriteFile(t, checkErr, "kept\n")

	out := h.retire(
		apply.Retirement{Target: applytest.FakeName, Path: changed, Verify: func(string) (bool, string, error) { return false, "changed since it was imported", nil }},
		apply.Retirement{Target: applytest.FakeName, Path: missing, Verify: alwaysSame},
		apply.Retirement{Target: applytest.FakeName, Path: checkErr, Verify: func(string) (bool, string, error) { return false, "", errors.New("check failed") }},
	)
	if len(out) != 3 {
		t.Fatalf("outcomes = %+v, want 3", out)
	}

	o := out[0]
	if o.Done || o.Err != nil || !strings.Contains(o.Note, "changed since") {
		t.Errorf("changed outcome = %+v, want not done, no error, note about changed since", o)
	}
	if _, err := os.Lstat(changed); err != nil {
		t.Errorf("changed file was removed: %v", err)
	}
	if got := h.sb.ReadFile(t, changed); got != "edited since import\n" {
		t.Errorf("changed file content = %q", got)
	}

	o = out[1]
	if !o.Done || o.Err != nil || !strings.Contains(o.Note, "already gone") {
		t.Errorf("missing outcome = %+v, want done with note already gone", o)
	}

	o = out[2]
	if o.Err == nil || o.Done {
		t.Errorf("check-error outcome = %+v, want an item error", o)
	}
	if _, err := os.Lstat(checkErr); err != nil {
		t.Errorf("file whose check failed was removed: %v", err)
	}

	// Nothing was backed up, since nothing was retired.
	for _, d := range h.backupDirs() {
		if _, err := os.Stat(filepath.Join(d, "index.json")); err == nil {
			if idx := readBackupIndex(t, d); len(idx) != 0 {
				t.Errorf("unexpected backups: %+v", idx)
			}
		}
	}
}

// TestRetireRefusesOutsideRootsAndUnknownTarget: Retire never removes a path outside the target's roots or a
// path whose target the plan doesn't know.
func TestRetireRefusesOutsideRootsAndUnknownTarget(t *testing.T) {
	h := newHarness(t)
	h.plan()

	elsewhere := filepath.Join(h.sb.Paths.Home, "elsewhere.md")
	h.sb.WriteFile(t, elsewhere, "not the fake target's\n")
	out := h.retire(
		apply.Retirement{Target: applytest.FakeName, Path: elsewhere, Verify: alwaysSame},
	)
	if len(out) != 1 {
		t.Fatalf("outcomes = %+v, want 1", out)
	}
	if o := out[0]; o.Err == nil || !strings.Contains(o.Err.Error(), "outside") || o.Done {
		t.Errorf("outside-roots outcome = %+v, want an error mentioning outside", o)
	}
	if _, err := os.Lstat(elsewhere); err != nil {
		t.Errorf("file outside roots was removed: %v", err)
	}
	known := h.p("known.md")
	h.sb.WriteFile(t, known, "kept\n")
	out = h.retire(
		apply.Retirement{Target: "nope", Path: known, Verify: alwaysSame},
	)
	if len(out) != 1 {
		t.Fatalf("outcomes = %+v, want 1", out)
	}
	if o := out[0]; o.Err == nil || !strings.Contains(o.Err.Error(), "no target") || o.Done {
		t.Errorf("unknown-target outcome = %+v, want an error mentioning no target", o)
	}
	if got := h.sb.ReadFile(t, known); got != "kept\n" {
		t.Errorf("file of unknown target changed: %q", got)
	}
}

// TestRetireNeedsReplacingTargetEnabled: a path is left alone when the target that would replace it isn't
// enabled in the last plan.
func TestRetireNeedsReplacingTargetEnabled(t *testing.T) {
	h := newHarness(t)
	h.plan()

	path := h.p("old/SKILL.md")
	h.sb.WriteFile(t, path, "---\nname: old\n---\nOld\n")
	out := h.retire(apply.Retirement{Target: applytest.FakeName, Path: path, ReplacedBy: "other-target", Verify: alwaysSame})
	if len(out) != 1 {
		t.Fatalf("outcomes = %+v, want 1", out)
	}
	o := out[0]
	if o.Done || o.Err != nil || !strings.Contains(o.Note, "doesn't sync") {
		t.Errorf("outcome = %+v, want left in place with a note about doesn't sync", o)
	}
	if got := h.sb.ReadFile(t, path); got != "---\nname: old\n---\nOld\n" {
		t.Errorf("file changed: %q", got)
	}
}

// TestRetireSharesBackupDirWithApply: the next Apply after a Retire keeps backing up into the directory Retire
// made, so one sync leaves one backup directory holding both.
func TestRetireSharesBackupDirWithApply(t *testing.T) {
	h := newHarness(t)
	retired := h.p("old.md")
	h.sb.WriteFile(t, retired, "old instructions\n")
	adopted := h.p("adopt.md")
	h.sb.WriteFile(t, adopted, "user's own\n")
	h.items = []apply.Item{apply.File(adopted, []byte("quiver's\n"), 0o644)}
	h.plan()

	out := h.retire(apply.Retirement{Target: applytest.FakeName, Path: retired, Verify: alwaysSame})
	if len(out) != 1 || out[0].Err != nil || !out[0].Done {
		t.Fatalf("retire outcome = %+v", out)
	}
	if _, err := os.Lstat(retired); !os.IsNotExist(err) {
		t.Fatalf("retired path still there: %v", err)
	}

	// Adopt the existing unmanaged file; the adopt must be confirmed.
	p := h.plan()
	c := only(t, p)
	if c.Action != apply.ActionAdopt || !c.NeedsConfirm {
		t.Fatalf("plan = %s (needs confirm %v), want adopt needing confirmation", c.Action, c.NeedsConfirm)
	}
	res := h.apply(p, apply.Options{AdoptConfirmed: true})

	// The apply reused Retire's backup directory.
	dirs := h.backupDirs()
	if len(dirs) != 1 {
		t.Fatalf("backup directories = %v, want 1 shared by Retire and Apply", dirs)
	}
	if res.BackupDir != dirs[0] {
		t.Errorf("apply backup dir = %q, want retire's %q", res.BackupDir, dirs[0])
	}
	if got := h.sb.ReadFile(t, adopted); got != "quiver's\n" {
		t.Errorf("adopted file = %q", got)
	}
	relRetired := filepath.Join("home", ".fake", "old.md")
	relAdopted := filepath.Join("home", ".fake", "adopt.md")
	if got := string(mustRead(t, filepath.Join(dirs[0], relRetired))); got != "old instructions\n" {
		t.Errorf("retired backup = %q", got)
	}
	if got := string(mustRead(t, filepath.Join(dirs[0], relAdopted))); got != "user's own\n" {
		t.Errorf("adopted backup = %q", got)
	}
	idx := readBackupIndex(t, dirs[0])
	reasons := map[string]apply.Action{}
	for _, e := range idx {
		reasons[e.Path] = e.Reason
	}
	if reasons[retired] != apply.ActionRetire || reasons[adopted] != apply.ActionAdopt {
		t.Errorf("index reasons = %v, want retire for %s and adopt for %s", reasons, retired, adopted)
	}
}
