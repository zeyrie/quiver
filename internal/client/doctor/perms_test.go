package doctor

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/zeyrie/quiver/internal/client/clienttest"
)

// TestCheckPerms: loosened quiver files and directories are listed; a symlink inside backups isn't followed
// nor listed; config.toml and manifest.json aren't checked; FixPerms tightens only what it should and leaves the
// symlink target's mode alone.
func TestCheckPerms(t *testing.T) {
	sb := clienttest.New(t)
	p := sb.Paths
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	// Write something quiver would have in state, backups, keyring and secrets.
	state := p.StateFile()
	if err := os.WriteFile(state, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bdir := filepath.Join(p.Backups(), "20261225T120000Z")
	if err := os.MkdirAll(bdir, 0o700); err != nil {
		t.Fatal(err)
	}
	bfile := filepath.Join(bdir, "file")
	if err := os.WriteFile(bfile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	bsub := filepath.Join(bdir, "sub")
	if err := os.MkdirAll(bsub, 0o700); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(bsub, "f")
	if err := os.WriteFile(inside, []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(sb.Root, "outside")
	if err := os.WriteFile(outside, []byte("z"), 0o644); err != nil { // #nosec G306 -- test file
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(bsub, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.Keyring(), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := p.Manifest()
	if err := os.WriteFile(manifest, []byte("{}"), 0o644); err != nil { // #nosec G306 -- manifest is 0644
		t.Fatal(err)
	}

	// Clean: no issues.
	issues, err := CheckPerms(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 0 {
		t.Fatalf("clean layout issues = %+v, want none", issues)
	}

	// Loosen: state.json, a backup file, a backup subdir, keyring/, and check the symlink target stays listed
	// only if it is under a checked tree (it isn't: outside).
	for path, mode := range map[string]os.FileMode{
		state: 0o644, bfile: 0o644, bsub: 0o755, p.Keyring(): 0o755,
	} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	issues, err = CheckPerms(p)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]PermIssue{}
	for _, i := range issues {
		got[i.Path] = i
	}
	wantIssues := map[string]struct {
		mode fs.FileMode
		dir  bool
	}{
		state:       {0o644, false},
		bfile:       {0o644, false},
		bsub:        {0o755, true},
		p.Keyring(): {0o755, true},
	}
	if len(issues) != len(wantIssues) {
		t.Fatalf("issues = %+v, want %d (%v)", issues, len(wantIssues), wantIssues)
	}
	for path, w := range wantIssues {
		i, ok := got[filepath.Clean(path)]
		if !ok {
			t.Errorf("missing issue for %s", path)
			continue
		}
		if i.Mode != w.mode || i.Dir != w.dir {
			t.Errorf("%s = %+v, want mode %04o dir %v", path, i, w.mode, w.dir)
		}
	}
	if _, ok := got[filepath.Join(bsub, "link")]; ok {
		t.Errorf("symlink in backups listed as a permission issue")
	}
	if _, ok := got[p.ConfigFile()]; ok {
		t.Errorf("config.toml listed")
	}
	if _, ok := got[p.Manifest()]; ok {
		t.Errorf("manifest.json listed")
	}

	// Fix: the listed entries become 0600/0700; the symlink target outside keeps 0644.
	fixed, errs := FixPerms(issues)
	if len(errs) != 0 || len(fixed) != len(issues) {
		t.Fatalf("FixPerms fixed %d errs %v, want %d and no errors", len(fixed), errs, len(issues))
	}
	for path, mode := range map[string]os.FileMode{state: 0o600, bfile: 0o600, bsub: 0o700, p.Keyring(): 0o700} {
		fi, err := os.Lstat(path)
		if err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s mode = %04o (%v), want %04o", path, fi.Mode().Perm(), err, mode)
		}
	}
	if fi, err := os.Lstat(outside); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("symlink target mode changed: %v (%v), want 0644", fi.Mode().Perm(), err)
	}
	issues, err = CheckPerms(p)
	if err != nil || len(issues) != 0 {
		t.Errorf("after FixPerms: issues %+v err %v, want none", issues, err)
	}
}

// TestCheckPermsSymlinkedDirectory (N3): a top-level quiver directory that is a symlink with loose permissions on
// its target is a finding that isn't fixable (quiver never chmods through a link); the fix is to chmod the
// real path, and FixPerms leaves the link and its target alone.
func TestCheckPermsSymlinkedDirectory(t *testing.T) {
	sb := clienttest.New(t)
	p := sb.Paths
	if err := os.MkdirAll(filepath.Dir(p.StateDir), 0o750); err != nil {
		t.Fatal(err)
	}
	realState := filepath.Join(sb.Root, "real-state")
	if err := os.MkdirAll(realState, 0o755); err != nil { // #nosec G301 -- test loosened dir
		t.Fatal(err)
	}
	if err := os.Symlink(realState, p.StateDir); err != nil {
		t.Fatal(err)
	}
	issues, err := CheckPerms(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 1 {
		t.Fatalf("issues = %+v, want one (the symlinked state directory)", issues)
	}
	is := issues[0]
	resolved, rerr := filepath.EvalSymlinks(realState)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if is.Path != filepath.Clean(p.StateDir) || !is.Link || !is.Dir || is.Mode.Perm() != 0o755 || is.RealPath != resolved {
		t.Errorf("issue = %+v, want the state dir link, mode 0755, real path %s", is, resolved)
	}
	c := PermissionsCheck(sb.Paths.Home, issues)
	if len(c.Findings) != 1 {
		t.Fatalf("findings = %+v", c.Findings)
	}
	f := c.Findings[0]
	wantMsg := "is a link to a directory with mode 0755; quiver keeps it 0700"
	wantFix := "chmod 700 " + shellPath(Tilde(sb.Paths.Home, resolved))
	if f.Status != StatusProblem || f.Message != wantMsg || f.Fix != wantFix || f.Fixable {
		t.Errorf("finding = %+v, want not fixable, %q, %q", f, wantMsg, wantFix)
	}
	if fixed, errs := FixPerms(issues); len(fixed) != 0 || len(errs) != 0 {
		t.Errorf("FixPerms = %+v, %v; want nothing fixed", fixed, errs)
	}
	if fi, err := os.Stat(realState); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("target mode changed: %v %v", fi.Mode().Perm(), err)
	}
}

// TestPermSummaryPlural (N1): singular and plural wording.
func TestPermSummaryPlural(t *testing.T) {
	one := PermissionsCheck("/home/u", []PermIssue{{Path: "/home/u/x", Mode: 0o644, Want: 0o600}})
	if one.Summary != "1 quiver file or directory has looser permissions than quiver keeps" {
		t.Errorf("one = %q", one.Summary)
	}
	three := PermissionsCheck("/home/u", []PermIssue{{Path: "/a", Mode: 0o644, Want: 0o600}, {Path: "/b", Mode: 0o644, Want: 0o600}, {Path: "/c", Mode: 0o644, Want: 0o600}})
	if three.Summary != "3 quiver files or directories have looser permissions than quiver keeps" {
		t.Errorf("three = %q", three.Summary)
	}
}
