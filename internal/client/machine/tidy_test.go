package machine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/importer"
)

// tidyLayouts are the three places quiver's files can live (paths.Resolve): the XDG defaults under HOME, four
// separate XDG base directories, and one QUIVER_HOME.
var tidyLayouts = []struct {
	name   string
	layout clienttest.Layout
}{
	{"default", clienttest.LayoutDefault},
	{"xdg", clienttest.LayoutXDG},
	{"quiver-home", clienttest.LayoutQuiverHome},
}

// tidyDeps returns Deps for a sandbox's paths (tidy needs no keychain, HTTP or targets).
func tidyDeps(sb *clienttest.Sandbox) *Deps { return &Deps{Paths: sb.Paths} }

// exists reports whether path exists (a symlink counts as existing).
func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// emptyState saves a state.json with no items (via the real Save).
func emptyState(t *testing.T, p *clienttest.Sandbox) {
	t.Helper()
	if err := (&apply.State{}).Save(p.Paths.StateFile(), true); err != nil {
		t.Fatal(err)
	}
}

// emptyOriginals saves an originals.json with no items (via the real Save).
func emptyOriginals(t *testing.T, p *clienttest.Sandbox) {
	t.Helper()
	o, err := importer.LoadOriginals(p.Paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Save(); err != nil {
		t.Fatal(err)
	}
}

// lockFile creates sync.lock and releases it (the file stays).
func lockFile(t *testing.T, p *clienttest.Sandbox) {
	t.Helper()
	unlock, err := fsx.Lock(p.Paths.Lock())
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}

// TestTidyAllEmpty: a layout holding only empty files and empty directories: state.json with no items,
// originals.json with no items, sync.lock, and quiver's directories that are empty. Tidy removes them all,
// deepest first, leaving the XDG base directories and (with QUIVER_HOME) the QUIVER_HOME directory and its
// marker.
func TestTidyAllEmpty(t *testing.T) {
	for _, tc := range tidyLayouts {
		t.Run(tc.name, func(t *testing.T) {
			sb := clienttest.NewLayout(t, tc.layout)
			p := sb.Paths
			if err := p.Ensure(); err != nil {
				t.Fatal(err)
			}
			emptyState(t, sb)
			emptyOriginals(t, sb)
			lockFile(t, sb)
			markerBefore := ""
			if p.QuiverHome != "" {
				markerBefore = sb.ReadFile(t, filepath.Join(p.QuiverHome, ".quiver-home"))
			}
			// The XDG base directories are the parents of quiver's top-level directories.
			var bases []string
			if p.QuiverHome == "" {
				bases = []string{filepath.Dir(p.ConfigDir), filepath.Dir(p.DataDir), filepath.Dir(p.StateDir), filepath.Dir(p.CacheDir)}
			}

			removed, err := tidyDeps(sb).TidyAfterUnenroll()
			if err != nil {
				t.Fatalf("TidyAfterUnenroll: %v", err)
			}
			// Every file that was empty is gone.
			for _, f := range []string{p.StateFile(), filepath.Join(p.StateDir, importer.OriginalsFile), p.Lock()} {
				if exists(f) {
					t.Errorf("%s left after tidy", f)
				}
			}
			// The removed list holds every removed path, and each is gone now.
			if len(removed) == 0 {
				t.Fatal("tidy removed nothing")
			}
			want := map[string]bool{}
			for _, d := range []string{
				p.Skills(), p.Rendered(), p.Secrets(), p.Work(),
				p.Backups(), p.Logs(), p.BlobStore(),
			} {
				want[d] = true
			}
			if p.QuiverHome == "" {
				for _, d := range []string{p.DataDir, p.StateDir, p.CacheDir, p.ConfigDir} {
					want[d] = true
				}
			}
			// Every path that existed and is empty is in the removed list (some parents may not exist yet).
			got := map[string]bool{}
			for _, r := range removed {
				if !filepath.IsAbs(r) {
					t.Errorf("removed path %q isn't absolute", r)
				}
				if exists(r) {
					t.Errorf("removed path %s still exists", r)
				}
				got[r] = true
			}
			// Every removed subdirectory's parent stays (or is itself removed later): no path is left at all.
			for d := range want {
				if !got[d] {
					t.Errorf("%s wasn't in the removed list (%v)", d, removed)
				}
				if exists(d) {
					t.Errorf("%s still exists after tidy", d)
				}
			}
			for _, d := range []string{p.Skills(), p.Rendered(), p.Secrets(), p.Work(), p.DataDir, p.StateDir, p.CacheDir, p.ConfigDir} {
				if exists(d) && p.QuiverHome == "" {
					t.Errorf("%s still exists after tidy", d)
				}
			}
			if p.QuiverHome != "" {
				// QUIVER_HOME and its marker stay, unchanged, and nothing else is left in it.
				if marker := filepath.Join(p.QuiverHome, ".quiver-home"); sb.ReadFile(t, marker) != markerBefore || markerBefore == "" {
					t.Errorf("the .quiver-home marker changed")
				}
				entries, err := os.ReadDir(p.QuiverHome)
				if err != nil || len(entries) != 1 || entries[0].Name() != ".quiver-home" {
					t.Errorf("QUIVER_HOME after tidy = %v, %v; want only .quiver-home", entries, err)
				}
			} else {
				// None of quiver's directories exist; the XDG base directories still do.
				for _, d := range []string{p.ConfigDir, p.DataDir, p.StateDir, p.CacheDir} {
					if exists(d) {
						t.Errorf("%s still exists after tidy", d)
					}
				}
				for _, b := range bases {
					// ~/.cache itself may not have existed before (the test doesn't create it); the bases quiver
					// made did.
					if b == filepath.Dir(p.CacheDir) && !exists(b) {
						continue
					}
					if !exists(b) {
						t.Errorf("base directory %s was removed by tidy", b)
					}
				}
			}
		})
	}
}

// TestTidyKeepsFiles: everything that holds something stays, with its parent directories; only the empty
// siblings are removed, and state.json / originals.json with items are byte-identical.
func TestTidyKeepsFiles(t *testing.T) {
	for _, tc := range tidyLayouts {
		t.Run(tc.name, func(t *testing.T) {
			sb := clienttest.NewLayout(t, tc.layout)
			p := sb.Paths
			if err := p.Ensure(); err != nil {
				t.Fatal(err)
			}
			// Things that hold files: a backup, a log, a cached blob, a work file, a user's stray file in the
			// data directory, state.json with one item, originals.json with one item plus its copy.
			sb.WriteFile(t, filepath.Join(p.Backups(), "20260101T000000Z", "x"), "backup\n")
			sb.WriteFile(t, filepath.Join(p.Logs(), "agent.log"), "log line\n")
			sb.WriteFile(t, filepath.Join(p.BlobStore(), "ab", "abcd"), "blob\n")
			sb.WriteFile(t, filepath.Join(p.Work(), "w"), "work\n")
			sb.WriteFile(t, filepath.Join(p.DataDir, "mine.txt"), "stray\n")
			if err := (&apply.State{Items: []apply.StateItem{{
				Target: "claude-code", Kind: apply.KindFile, Path: "/home/u/.claude/rules/quiver.md",
				Hash: "sha256:abc", Revision: 1,
			}}}).Save(p.StateFile(), true); err != nil {
				t.Fatal(err)
			}
			o, err := importer.LoadOriginals(p.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			origCopy := filepath.Join(p.StateDir, importer.OriginalsDir, "stored", "CLAUDE.md")
			sb.WriteFile(t, origCopy, "original\n")
			if err := o.Save(); err != nil {
				t.Fatal(err)
			}
			o.Items = append(o.Items, importer.Original{Path: "/home/u/.claude/CLAUDE.md", Kind: "file", Action: "retire",
				Target: "claude-code", Stored: "stored/CLAUDE.md"})
			if err := o.Save(); err != nil {
				t.Fatal(err)
			}
			stateBefore := sb.ReadFile(t, p.StateFile())
			originalsBefore := sb.ReadFile(t, filepath.Join(p.StateDir, importer.OriginalsFile))
			lockFile(t, sb)

			removed, err := tidyDeps(sb).TidyAfterUnenroll()
			if err != nil {
				t.Fatalf("TidyAfterUnenroll: %v", err)
			}
			// Every file that holds something, and its parent chain, is still there.
			for _, f := range []string{
				filepath.Join(p.Backups(), "20260101T000000Z", "x"), p.Backups(), filepath.Join(p.Logs(), "agent.log"), p.Logs(),
				filepath.Join(p.BlobStore(), "ab", "abcd"), p.BlobStore(), filepath.Join(p.Work(), "w"), p.Work(),
				filepath.Join(p.DataDir, "mine.txt"), p.DataDir, p.StateDir, p.CacheDir,
				origCopy, filepath.Join(p.StateDir, importer.OriginalsDir),
			} {
				if !exists(f) {
					t.Errorf("%s was removed, but it holds something", f)
				}
			}
			if got := sb.ReadFile(t, p.StateFile()); got != stateBefore {
				t.Errorf("state.json changed:\n got %q\nwant %q", got, stateBefore)
			}
			if got := sb.ReadFile(t, filepath.Join(p.StateDir, importer.OriginalsFile)); got != originalsBefore {
				t.Errorf("originals.json changed:\n got %q\nwant %q", got, originalsBefore)
			}
			// Only the empty siblings go: Rendered, Skills, Secrets and Keyring; Work holds a file, so it and
			// the cache (which holds the blob) stay; sync.lock goes.
			for _, f := range []string{p.Rendered(), p.Skills(), p.Secrets(), p.Keyring(), p.Lock()} {
				if exists(f) {
					t.Errorf("%s (empty) stayed", f)
				}
			}
			for _, r := range removed {
				switch r {
				case p.Rendered(), p.Skills(), p.Secrets(), p.Keyring(), p.Lock():
				default:
					if p.QuiverHome == "" && r == p.ConfigDir {
						continue
					}
					t.Errorf("tidy removed %s, which should have stayed", r)
				}
			}
		})
	}
}

// TestTidySymlinkedDir: a quiver directory that is a symlink (config linked into a dotfiles repository) stays,
// and so does what it points to.
func TestTidySymlinkedDir(t *testing.T) {
	sb := clienttest.NewLayout(t, clienttest.LayoutDefault)
	p := sb.Paths
	// The config directory is a symlink to an empty directory elsewhere in the sandbox.
	target := filepath.Join(sb.Root, "dotfiles", "quiver")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p.ConfigDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p.ConfigDir); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{p.DataDir, p.StateDir, p.CacheDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := tidyDeps(sb).TidyAfterUnenroll()
	if err != nil {
		t.Fatalf("TidyAfterUnenroll: %v", err)
	}
	if fi, err := os.Lstat(p.ConfigDir); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the config symlink was removed or replaced: %v %v", fi, err)
	}
	if fi, err := os.Stat(target); err != nil || !fi.IsDir() {
		t.Errorf("the symlink's target directory was removed: %v %v", fi, err)
	}
	for _, r := range removed {
		if r == p.ConfigDir || r == target {
			t.Errorf("tidy removed %s", r)
		}
	}
}

// TestTidyFileWhereDirShouldBe: a file named like one of quiver's directories is left alone, no error.
func TestTidyFileWhereDirShouldBe(t *testing.T) {
	sb := clienttest.NewLayout(t, clienttest.LayoutDefault)
	p := sb.Paths
	if err := os.MkdirAll(p.DataDir, 0o750); err != nil {
		t.Fatal(err)
	}
	sb.WriteFile(t, p.Rendered(), "not a directory\n")
	removed, err := tidyDeps(sb).TidyAfterUnenroll()
	if err != nil {
		t.Fatalf("TidyAfterUnenroll: %v", err)
	}
	if got := sb.ReadFile(t, p.Rendered()); got != "not a directory\n" {
		t.Errorf("the file at the rendered path changed: %q", got)
	}
	for _, r := range removed {
		if r == p.Rendered() {
			t.Errorf("tidy removed the file %s", r)
		}
	}
}

// TestTidyTwiceAndDamaged: a second tidy removes nothing and isn't an error; a damaged state.json or
// originals.json is kept, not an error; a symlink at state.json is kept (state.json's target is never touched).
func TestTidyTwiceAndDamaged(t *testing.T) {
	sb := clienttest.NewLayout(t, clienttest.LayoutDefault)
	p := sb.Paths
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	emptyState(t, sb)
	emptyOriginals(t, sb)
	lockFile(t, sb)
	if _, err := tidyDeps(sb).TidyAfterUnenroll(); err != nil {
		t.Fatalf("first tidy: %v", err)
	}
	again, err := tidyDeps(sb).TidyAfterUnenroll()
	if err != nil || len(again) != 0 {
		t.Errorf("second tidy = %v, %v; want nothing removed and no error", again, err)
	}

	// Damaged files and a symlinked state.json are all kept.
	sb2 := clienttest.NewLayout(t, clienttest.LayoutDefault)
	p2 := sb2.Paths
	if err := p2.Ensure(); err != nil {
		t.Fatal(err)
	}
	sb2.WriteFile(t, p2.StateFile(), "{not json\n")
	sb2.WriteFile(t, filepath.Join(p2.StateDir, importer.OriginalsFile), "{not json\n")
	stateTarget := filepath.Join(sb2.Root, "elsewhere", "state.json")
	sb2.WriteFile(t, stateTarget, "{}\n")
	if err := os.Symlink(stateTarget, p2.Manifest()); err != nil {
		t.Fatal(err)
	}
	if _, err := tidyDeps(sb2).TidyAfterUnenroll(); err != nil {
		t.Fatalf("tidy with damaged files: %v", err)
	}
	for _, f := range []string{p2.StateFile(), filepath.Join(p2.StateDir, importer.OriginalsFile), p2.Manifest(), stateTarget} {
		if !exists(f) {
			t.Errorf("%s was removed, but it's damaged or a symlink (or a symlink's target)", f)
		}
	}
}
