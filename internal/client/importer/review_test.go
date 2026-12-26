package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeyrie/quiver/internal/client/api"
	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	libmanifest "github.com/zeyrie/quiver/internal/manifest"
)

// TestReadInstructionsRejectsNonUTF8: an instructions file that isn't UTF-8 can't be stored byte-for-byte, so
// ScanInstructions skips it with that reason; a UTF-8 file is imported.
func TestReadInstructionsRejectsNonUTF8(t *testing.T) {
	sb := clienttest.New(t)
	tk := targetkit.For(sb.Paths)
	latin1 := filepath.Join(tk.ClaudeDir(), "CLAUDE.md")
	sb.WriteFile(t, latin1, "")
	if err := os.WriteFile(latin1, []byte("Caf\xe9 au lait\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	files, skipped := ScanInstructions(tk)
	if len(files) != 0 {
		t.Errorf("files = %+v, want the non-UTF-8 file left out", files)
	}
	// Claude Code's file is OpenCode's fallback too: reported once.
	const wantReason = "not UTF-8; save it as UTF-8 and run import again"
	if len(skipped) != 1 {
		t.Fatalf("skipped = %+v, want one entry for %s", skipped, latin1)
	}
	for _, s := range skipped {
		if s.Path != latin1 || s.Reason != wantReason {
			t.Errorf("skipped entry = %+v, want %s with reason %q", s, latin1, wantReason)
		}
	}

	// A valid UTF-8 file in the same place is imported.
	sb.WriteFile(t, latin1, "Café\n")
	files, skipped = ScanInstructions(tk)
	if len(skipped) != 0 {
		t.Errorf("unexpected skipped entries for a UTF-8 file: %+v", skipped)
	}
	if len(files) != 2 { // claude-code's own file, and OpenCode falling back to it
		t.Fatalf("files = %+v, want claude-code and opencode", files)
	}
	if files[0].Tool != manifest.TargetClaudeCode || string(files[0].Content) != "Café\n" || files[0].Path != latin1 {
		t.Errorf("claude-code file = %+v, want %s with Café", files[0], latin1)
	}
	if files[1].Tool != manifest.TargetOpenCode || files[1].Path != latin1 || files[1].Retire {
		t.Errorf("opencode file = %+v, want the read-only fallback to %s", files[1], latin1)
	}
}

// localFor returns the Local entries whose ID is id.
func localFor(scan *SkillScan, id string) []Skipped {
	var out []Skipped
	for _, l := range scan.Local {
		if l.ID == id {
			out = append(out, l)
		}
	}
	return out
}

// TestSkillWithGitIsKeptLocal: a skill with a .git directory (or a .git file, as a worktree has) is the user's
// own checkout; its copies are kept local and no copy is adopted or retired by the takeover.
func TestSkillWithGitIsKeptLocal(t *testing.T) {
	sb := clienttest.New(t)
	tk := targetkit.For(sb.Paths)
	const skill = "---\nname: mine\ndescription: M\n---\nMine\n"

	mine := filepath.Join(tk.AgentsSkills(), "mine")
	sb.WriteFile(t, filepath.Join(mine, "SKILL.md"), skill)
	sb.WriteFile(t, filepath.Join(mine, ".git", "HEAD"), "ref: refs/heads/main\n")

	codexMine := filepath.Join(tk.CodexDir(), "skills", "mine")
	sb.WriteFile(t, filepath.Join(codexMine, "SKILL.md"), skill)

	other := filepath.Join(tk.AgentsSkills(), "other")
	sb.WriteFile(t, filepath.Join(other, "SKILL.md"), "---\nname: other\ndescription: O\n---\nOther\n")

	scan, err := ScanSkills(tk, sb.Paths)
	if err != nil {
		t.Fatalf("ScanSkills: %v", err)
	}
	if len(scan.Groups) != 1 || scan.Groups[0].ID != "other" {
		t.Fatalf("Groups = %+v, want only other", scan.Groups)
	}
	if findGroup(scan, "mine") != nil {
		t.Errorf("mine appears in Groups, want it kept local")
	}

	mineLocal := localFor(scan, "mine")
	if len(mineLocal) != 2 {
		t.Fatalf("Local entries for mine = %+v, want 2 (the .git copy and its other copy)", mineLocal)
	}
	var gotGit, gotCodex *Skipped
	for i := range mineLocal {
		switch mineLocal[i].Path {
		case mine:
			gotGit = &mineLocal[i]
		case codexMine:
			gotCodex = &mineLocal[i]
		}
	}
	if gotGit == nil || gotGit.Reason != "kept: has a .git directory" {
		t.Errorf("agents copy = %+v, want reason %q", gotGit, "kept: has a .git directory")
	}
	if gotCodex == nil {
		t.Fatalf("codex copy %s not listed in Local: %+v", codexMine, mineLocal)
	}
	if !strings.HasPrefix(gotCodex.Reason, "kept: another copy (") || !strings.Contains(gotCodex.Reason, "has a .git directory") {
		t.Errorf("codex copy reason = %q, want 'kept: another copy (…)' naming the .git directory", gotCodex.Reason)
	}
	if len(skippedFor(scan, mine)) != 0 || len(skippedFor(scan, codexMine)) != 0 {
		t.Errorf("mine copies were skipped as bad, want them local: %+v", scan.Skipped)
	}

	// A .git FILE (a worktree's gitdir pointer) counts as a .git directory too.
	wt := filepath.Join(tk.AgentsSkills(), "worktree")
	sb.WriteFile(t, filepath.Join(wt, "SKILL.md"), "---\nname: worktree\ndescription: W\n---\nWorktree\n")
	sb.WriteFile(t, filepath.Join(wt, ".git"), "gitdir: /elsewhere/.git/worktrees/worktree\n")
	scan, err = ScanSkills(tk, sb.Paths)
	if err != nil {
		t.Fatalf("ScanSkills: %v", err)
	}
	if findGroup(scan, "worktree") != nil {
		t.Errorf("worktree (a .git file) appears in Groups, want it kept local")
	}
	wtLocal := localFor(scan, "worktree")
	if len(wtLocal) != 1 || wtLocal[0].Path != wt || wtLocal[0].Reason != "kept: has a .git directory" {
		t.Errorf("worktree Local = %+v, want one entry with reason %q", wtLocal, "kept: has a .git directory")
	}

	// The takeover of a full upload, where every skill group is included, touches no copy of mine.
	p, err := NewPlan(tk, sb.Paths, nil)
	if err != nil {
		t.Fatalf("NewPlan: %v", err)
	}
	var results []SkillResult
	for _, g := range p.Skills.Groups {
		results = append(results, SkillResult{ID: g.ID, Action: "created"})
	}
	tkOver := p.Takeover("prof", &Uploaded{Skills: results, Fragments: []FragmentResult{{Slug: "x", Action: "created"}}})
	for _, a := range tkOver.Adopt {
		if a == mine || a == codexMine || a == wt {
			t.Errorf("Adopt lists a local skill copy: %s", a)
		}
	}
	for _, e := range tkOver.Retire {
		if e.Path == mine || e.Path == codexMine || e.Path == wt || strings.Contains(e.Label, "mine") || strings.Contains(e.Label, "worktree") {
			t.Errorf("Retire lists a local skill copy: %+v", e)
		}
	}
	if len(tkOver.Adopt) != 1 || tkOver.Adopt[0] != other {
		t.Errorf("Adopt = %v, want only %s", tkOver.Adopt, other)
	}
}

// TestMergeFragmentsSameFileNotCompared: OpenCode falling back to Claude Code's CLAUDE.md reads the same file;
// every fragment is shared by both without comparing the file to itself, and the targets come out canonical.
func TestMergeFragmentsSameFileNotCompared(t *testing.T) {
	sb := clienttest.New(t)
	tk := targetkit.For(sb.Paths)
	path := filepath.Join(tk.ClaudeDir(), "CLAUDE.md")
	content := "# A\n\na\n\n# B\n\nb\n\n# C\n\nc\n"
	sb.WriteFile(t, path, content)
	files, skipped := ScanInstructions(tk)
	if len(skipped) != 0 {
		t.Fatalf("skipped = %+v", skipped)
	}
	if len(files) != 2 {
		t.Fatalf("files = %+v, want claude-code and opencode", files)
	}
	if files[0].Path != path || files[1].Path != path {
		t.Fatalf("paths = %q, %q; want both %s", files[0].Path, files[1].Path, path)
	}

	segs := Split([]byte(content))
	if len(segs) != 3 {
		t.Fatalf("Split gave %d segments, want 3", len(segs))
	}
	frags, notes := MergeFragments(files)
	if len(notes) != 0 {
		t.Errorf("notes = %v, want none", notes)
	}
	if len(frags) != len(segs) {
		t.Fatalf("fragments = %d, want %d", len(frags), len(segs))
	}
	wantTargets, err := libmanifest.CanonicalTargets([]string{manifest.TargetOpenCode, manifest.TargetClaudeCode})
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range frags {
		if !slices.Equal(f.Targets, wantTargets) {
			t.Errorf("fragment %d targets = %v, want %v", i, f.Targets, wantTargets)
		}
		if !slices.Equal(f.Targets, []string{"opencode", "claude-code"}) {
			t.Errorf("fragment %d targets = %v, want [opencode claude-code]", i, f.Targets)
		}
		if !slices.Equal(f.Tools, []string{"claude-code", "opencode"}) {
			t.Errorf("fragment %d tools = %v, want [claude-code opencode]", i, f.Tools)
		}
		if !bytes.Equal(f.Body, segs[i].Body) {
			t.Errorf("fragment %d body = %q, want %q", i, f.Body, segs[i].Body)
		}
	}
}

// TestMergeFragmentsCapsLongFiles: above MaxShareSegments sections, a file isn't compared with the others;
// its fragments stay its own, a note says so, and the merge stays fast and bounded in memory.
func TestMergeFragmentsCapsLongFiles(t *testing.T) {
	const sections = 20000
	var b strings.Builder
	for i := 0; i < sections; i++ {
		b.WriteString("# S")
		b.WriteString(itoa(i))
		b.WriteString("\n\nbody ")
		b.WriteString(itoa(i))
		b.WriteString("\n\n")
	}
	content := []byte(b.String())
	segs := Split(content)
	if len(segs) <= MaxShareSegments {
		t.Fatalf("Split gave %d segments, want more than %d", len(segs), MaxShareSegments)
	}
	if len(segs) != sections {
		t.Fatalf("Split gave %d segments, want %d", len(segs), sections)
	}

	files := []InstructionFile{
		{Tool: manifest.TargetClaudeCode, Path: "/home/u/.claude/CLAUDE.md", Content: content, Segments: segs},
		{Tool: manifest.TargetCodex, Path: "/home/u/.codex/AGENTS.md", Content: content, Segments: Split(content)},
	}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	frags, notes := MergeFragments(files)
	elapsed := time.Since(start)
	runtime.ReadMemStats(&after)
	alloc := after.TotalAlloc - before.TotalAlloc

	if elapsed > 5*time.Second {
		t.Errorf("MergeFragments took %v, want under 5s", elapsed)
	}
	const maxAlloc = 512 << 20
	if alloc > maxAlloc {
		t.Errorf("MergeFragments allocated %d MiB, want under %d MiB", alloc>>20, maxAlloc>>20)
	}
	// Exactly one note, for codex (Claude Code's file came first, with nothing to compare it with).
	if len(notes) != 1 || !strings.Contains(notes[0], "codex") || !strings.Contains(notes[0], "2000") {
		t.Errorf("notes = %v, want exactly one note about codex and 2000", notes)
	}
	if len(frags) != 2*len(segs) {
		t.Fatalf("fragments = %d, want %d (2 * %d segments, none shared)", len(frags), 2*len(segs), len(segs))
	}
	for i, f := range frags {
		if len(f.Tools) != 1 {
			t.Fatalf("fragment %d tools = %v, want exactly one tool (no fragment shared)", i, f.Tools)
		}
		if !slices.Equal(f.Targets, f.Tools) {
			t.Fatalf("fragment %d targets = %v, want just its tool %v", i, f.Targets, f.Tools)
		}
	}
}

// itoa formats a small non-negative int without pulling in strconv in the hot loop above.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// TestRetirementsRenderGuard: a retired instructions file is removed only when quiver's rendering for its
// tool gives back exactly the imported text (header, blank line, then the file, with a final newline added);
// a link entry only checks where it points, and Codex's block is what stays of its file.
func TestRetirementsRenderGuard(t *testing.T) {
	sb := clienttest.New(t)
	claudeMD := filepath.Join(sb.Paths.Home, ".claude", "CLAUDE.md")
	const content = "# A\n\nx\n"
	sb.WriteFile(t, claudeMD, content)
	entry := RetireEntry{Target: manifest.TargetClaudeCode, Path: claudeMD, Kind: "file", Hash: hashOf([]byte(content)),
		Label: "instructions", ReplacedBy: manifest.TargetClaudeCode}
	tk := &Takeover{Retire: []RetireEntry{entry}}

	t.Run("same text passes", func(t *testing.T) {
		rs := tk.Retirements(func(string) ([]byte, error) { return []byte("<!-- header -->\n\n# A\n\nx\n"), nil }, nil)
		if ok, reason, err := rs[0].Verify(claudeMD); err != nil || !ok {
			t.Fatalf("Verify = %v, %q, %v; want true", ok, reason, err)
		}
	})

	t.Run("different text is refused", func(t *testing.T) {
		rs := tk.Retirements(func(string) ([]byte, error) { return []byte("<!-- header -->\n\n# A\n\ny\n"), nil }, nil)
		ok, reason, err := rs[0].Verify(claudeMD)
		if err != nil || ok || !strings.Contains(reason, "aren't exactly this file's text") {
			t.Fatalf("Verify = %v, %q, %v; want false with reason about the text", ok, reason, err)
		}
	})

	t.Run("no fragments is refused", func(t *testing.T) {
		rs := tk.Retirements(func(string) ([]byte, error) { return []byte("<!-- header -->\n"), nil }, nil)
		if ok, _, err := rs[0].Verify(claudeMD); err != nil || ok {
			t.Fatalf("Verify = %v, %v; want false", ok, err)
		}
	})

	t.Run("missing final newline in the file", func(t *testing.T) {
		sb := clienttest.New(t)
		path := filepath.Join(sb.Paths.Home, ".claude", "CLAUDE.md")
		sb.WriteFile(t, path, "# A\n\nx")
		e := RetireEntry{Target: manifest.TargetClaudeCode, Path: path, Kind: "file", Hash: hashOf([]byte("# A\n\nx")),
			Label: "instructions", ReplacedBy: manifest.TargetClaudeCode}
		rs := (&Takeover{Retire: []RetireEntry{e}}).Retirements(func(string) ([]byte, error) {
			return []byte("<!-- h -->\n\n# A\n\nx\n"), nil
		}, nil)
		if ok, reason, err := rs[0].Verify(path); err != nil || !ok {
			t.Fatalf("Verify = %v, %q, %v; want true (the renderer adds the final newline)", ok, reason, err)
		}
	})

	t.Run("render error is returned", func(t *testing.T) {
		boom := errors.New("no manifest")
		rs := tk.Retirements(func(string) ([]byte, error) { return nil, boom }, nil)
		if ok, _, err := rs[0].Verify(claudeMD); !errors.Is(err, boom) || ok {
			t.Fatalf("Verify = %v, %v; want the render error", ok, err)
		}
	})

	t.Run("edited after import", func(t *testing.T) {
		sb := clienttest.New(t)
		path := filepath.Join(sb.Paths.Home, ".claude", "CLAUDE.md")
		sb.WriteFile(t, path, "# A\n\nx\n")
		e := RetireEntry{Target: manifest.TargetClaudeCode, Path: path, Kind: "file", Hash: hashOf([]byte("# A\n\nx\n")),
			Label: "instructions", ReplacedBy: manifest.TargetClaudeCode}
		rs := (&Takeover{Retire: []RetireEntry{e}}).Retirements(func(string) ([]byte, error) {
			return []byte("<!-- header -->\n\n# A\n\nx\n"), nil
		}, nil)
		sb.WriteFile(t, path, "# A\n\nx edited\n")
		ok, reason, err := rs[0].Verify(path)
		if err != nil || ok || !strings.Contains(reason, "changed since it was imported") {
			t.Fatalf("Verify = %v, %q, %v; want false with reason about changed", ok, reason, err)
		}
	})

	t.Run("nil render", func(t *testing.T) {
		rs := tk.Retirements(nil, nil)
		if ok, _, err := rs[0].Verify(claudeMD); err == nil || ok {
			t.Fatalf("file entry with nil render: Verify = %v, %v; want an error", ok, err)
		}
		// A link entry doesn't need a rendering: it only checks where it points.
		dir := filepath.Join(sb.Root, "target")
		sb.WriteFile(t, filepath.Join(dir, "SKILL.md"), "x\n")
		link := filepath.Join(sb.Root, "claude", "skills", "linked")
		if err := os.MkdirAll(filepath.Dir(link), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(dir, link); err != nil {
			t.Fatal(err)
		}
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatal(err)
		}
		lt := &Takeover{Retire: []RetireEntry{{Target: manifest.TargetClaudeCode, Path: link, Kind: "link", Hash: resolved,
			Label: "skill x", ReplacedBy: manifest.TargetAgents}}}
		lrs := lt.Retirements(nil, nil)
		if ok, reason, err := lrs[0].Verify(link); err != nil || !ok {
			t.Fatalf("link entry with nil render: Verify = %v, %q, %v; want true", ok, reason, err)
		}
	})

	t.Run("codex block is kept", func(t *testing.T) {
		sb := clienttest.New(t)
		path := filepath.Join(sb.Paths.Home, ".codex", "AGENTS.md")
		const original = "# Mine\n\nmine\n"
		block := targetkit.CodexBlockBegin + "\n<!-- h -->\n\nORIGINAL\n" + targetkit.CodexBlockEnd + "\n"
		// The targetkit block writer put the block after the original's text, adding a blank line first.
		sb.WriteFile(t, path, original+"\n"+block)
		e := RetireEntry{Target: manifest.TargetCodex, Path: path, Kind: "file", Hash: hashOf([]byte(original)),
			Label: "instructions", ReplacedBy: manifest.TargetCodex, Block: true}
		// For Codex the rendering is the fragments' text (the header, a blank line, then the file), which the
		// file's managed block holds; the unchanged check compares it with the text outside the block.
		rs := (&Takeover{Retire: []RetireEntry{e}}).Retirements(func(string) ([]byte, error) {
			return []byte("<!-- header -->\n\n" + original), nil
		}, nil)
		if rs[0].Leave == nil {
			t.Fatal("Block entry has no Leave")
		}
		if ok, reason, err := rs[0].Verify(path); err != nil || !ok {
			t.Fatalf("Verify = %v, %q, %v; want true with the block ignored", ok, reason, err)
		}
		left, err := rs[0].Leave(path)
		if err != nil {
			t.Fatalf("Leave: %v", err)
		}
		want := targetkit.CodexBlockBegin + "\n<!-- h -->\n\nORIGINAL\n" + targetkit.CodexBlockEnd + "\n"
		if string(left) != want {
			t.Errorf("Leave = %q, want exactly the block %q", left, want)
		}
	})
}

// TestLoadJournalBinding: a journal belongs to one enrollment (server, account, machine). Another binding
// doesn't read it; a missing journal is empty; RemoveJournal deletes it and tolerates a missing one.
func TestLoadJournalBinding(t *testing.T) {
	sb := clienttest.New(t)
	dir := sb.Paths.StateDir
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	bind := Binding{Server: "https://a.example", Account: "ann", MachineID: "m1"}
	want := &Journal{
		Version:   1,
		Binding:   bind,
		Profiles:  []CreatedProfile{{Slug: "p", ID: "id1"}},
		Fragments: map[string][]string{"id1": {"f1"}},
	}
	if err := want.Save(dir); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, cleared, err := LoadJournal(dir, bind)
	if err != nil || cleared {
		t.Fatalf("LoadJournal same binding: cleared=%v err=%v", cleared, err)
	}
	if got.Binding != bind || len(got.Profiles) != 1 || got.Profiles[0] != (CreatedProfile{Slug: "p", ID: "id1"}) ||
		!slices.Equal(got.Fragments["id1"], []string{"f1"}) {
		t.Errorf("journal = %+v, want the saved one", got)
	}
	if id, ok := got.Created("p"); !ok || id != "id1" {
		t.Errorf("Created(p) = %q, %v; want id1, true", id, ok)
	}

	for _, c := range []struct {
		name string
		b    Binding
	}{
		{"other server", Binding{Server: "https://b.example", Account: "ann", MachineID: "m1"}},
		{"other account", Binding{Server: "https://a.example", Account: "bob", MachineID: "m1"}},
		{"other machine", Binding{Server: "https://a.example", Account: "ann", MachineID: "m2"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, cleared, err := LoadJournal(dir, c.b)
			if err != nil {
				t.Fatalf("LoadJournal: %v", err)
			}
			if !cleared {
				t.Errorf("cleared = false, want true for another binding")
			}
			if len(got.Profiles) != 0 || len(got.Fragments) != 0 || got.Pending != nil || got.Binding != c.b || got.Version != 1 {
				t.Errorf("journal = %+v, want empty for the new binding", got)
			}
			if _, ok := got.Created("p"); ok {
				t.Errorf("Created(p) = true, want false in a fresh journal")
			}
		})
	}

	// An empty journal is nobody's data: loaded with another binding it isn't "cleared" (nothing to clear).
	emptyDir := t.TempDir()
	empty := &Journal{Version: 1, Binding: bind}
	if err := empty.Save(emptyDir); err != nil {
		t.Fatal(err)
	}
	other := Binding{Server: "https://b.example", Account: "bob", MachineID: "m9"}
	got, cleared, err = LoadJournal(emptyDir, other)
	if err != nil || cleared {
		t.Errorf("empty journal with another binding: cleared=%v err=%v, want cleared=false", cleared, err)
	}
	if got.Binding != other {
		t.Errorf("binding = %+v, want the requested %+v", got.Binding, other)
	}

	// RemoveJournal deletes the file, and is fine when it's missing.
	if err := RemoveJournal(dir); err != nil {
		t.Fatalf("RemoveJournal: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, JournalFile)); !os.IsNotExist(err) {
		t.Errorf("journal still there after RemoveJournal: %v", err)
	}
	if err := RemoveJournal(dir); err != nil {
		t.Errorf("RemoveJournal on a missing journal: %v", err)
	}
	if err := RemoveJournal(t.TempDir()); err != nil {
		t.Errorf("RemoveJournal in an empty dir: %v", err)
	}
}

// fakeLibrary is a scripted importer.Library for the upload tests; the methods Upload doesn't reach return an
// error so an unexpected call fails the test.
type fakeLibrary struct {
	profile    *api.Profile
	profileErr error

	created    []api.Profile
	insts      []api.Instruction
	createdIns []api.NewInstruction
	badHash    bool // CreateInstruction answers a body hash that isn't the body's

	items     []api.ProfileItem
	rev       int64
	setCalls  int
	moveCalls int
	movedTo   []string
}

func (f *fakeLibrary) ListSkills(context.Context) ([]api.Skill, error) {
	return nil, errors.New("fakeLibrary: ListSkills not expected")
}

func (f *fakeLibrary) GetSkill(context.Context, string) (*api.SkillDetail, error) {
	return nil, errors.New("fakeLibrary: GetSkill not expected")
}

func (f *fakeLibrary) CreateSkill(context.Context, string, api.SkillPush) (*api.Skill, error) {
	return nil, errors.New("fakeLibrary: CreateSkill not expected")
}

func (f *fakeLibrary) AddSkillVersion(context.Context, string, api.SkillPush) error {
	return errors.New("fakeLibrary: AddSkillVersion not expected")
}

func (f *fakeLibrary) Blob(context.Context, string) ([]byte, error) {
	return nil, errors.New("fakeLibrary: Blob not expected")
}

func (f *fakeLibrary) ListInstructions(context.Context) ([]api.Instruction, error) {
	return nil, nil
}

func (f *fakeLibrary) GetInstruction(_ context.Context, slug string) (*api.InstructionDetail, error) {
	for _, in := range f.insts {
		if in.Slug == slug {
			return &api.InstructionDetail{Instruction: in}, nil
		}
	}
	return nil, &api.Problem{Status: 404, Code: "not_found"}
}

func (f *fakeLibrary) CreateInstruction(_ context.Context, in api.NewInstruction) (*api.CreatedInstruction, error) {
	f.createdIns = append(f.createdIns, in)
	ins := api.Instruction{ID: "frag-" + in.Slug, Slug: in.Slug, Title: in.Title, Targets: in.Targets, Position: in.Position, CurrentVersion: 1}
	f.insts = append(f.insts, ins)
	hash := hashOf([]byte(in.Body))
	if f.badHash {
		hash = "sha256:" + strings.Repeat("0", 64)
	}
	return &api.CreatedInstruction{Instruction: ins, BodySHA256: hash}, nil
}

func (f *fakeLibrary) GetProfile(context.Context, string) (*api.Profile, error) {
	if f.profileErr != nil {
		return nil, f.profileErr
	}
	return f.profile, nil
}

func (f *fakeLibrary) CreateProfile(_ context.Context, slug, name string) (*api.Profile, error) {
	f.created = append(f.created, api.Profile{Slug: slug, Name: name})
	return &api.Profile{ID: "new-id", Slug: slug, Name: name}, nil
}

func (f *fakeLibrary) ProfileItems(context.Context, string) (int64, []api.ProfileItem, error) {
	return f.rev, f.items, nil
}

func (f *fakeLibrary) SetProfileItems(_ context.Context, _ string, base int64, items []api.ProfileItem) (int64, error) {
	f.setCalls++
	f.items = items
	f.rev = base + 1
	return f.rev, nil
}

func (f *fakeLibrary) MoveMachine(_ context.Context, machineID, profile string) error {
	f.moveCalls++
	f.movedTo = append(f.movedTo, machineID+"->"+profile)
	return nil
}

// uploadPlan is a plan with one instruction file and one fragment, for the upload tests.
func uploadPlan(sb *clienttest.Sandbox) *Plan {
	const doc = "# A\n\nbody a\n"
	path := filepath.Join(sb.Paths.Home, ".claude", "CLAUDE.md")
	f := InstructionFile{Tool: manifest.TargetClaudeCode, Path: path, Content: []byte(doc), Retire: true, Segments: Split([]byte(doc))}
	frags, _ := MergeFragments([]InstructionFile{f})
	return &Plan{
		Home:         sb.Paths.Home,
		Skills:       &SkillScan{},
		Instructions: []InstructionFile{f},
		Fragments:    frags,
	}
}

// TestUploadRefusesForeignProfileAndBadHash: Upload never puts this machine on a profile import didn't create
// under the same enrollment, and stops (before touching the profile or the machine) when the server stored a
// different fragment body than the file's. The happy path records the fragments, saves the journal and moves
// the machine.
func TestUploadRefusesForeignProfileAndBadHash(t *testing.T) {
	ctx := context.Background()
	bind := Binding{Server: "https://a.example", Account: "ann", MachineID: "m1"}
	newInput := func(j *Journal, save func(*Journal) error) UploadInput {
		return UploadInput{Library: map[string]*LibrarySkill{}, Decisions: map[string]Decision{}, Profile: "p",
			MachineID: "m1", Message: "Imported", Journal: j, SaveJournal: save}
	}

	t.Run("foreign profile", func(t *testing.T) {
		sb := clienttest.New(t)
		p := uploadPlan(sb)
		lib := &fakeLibrary{profile: &api.Profile{ID: "other-id", Slug: "p"}}
		j := &Journal{Version: 1, Binding: bind, Profiles: []CreatedProfile{{Slug: "p", ID: "mine"}}}
		_, err := p.Upload(ctx, lib, newInput(j, nil))
		if err == nil || !strings.Contains(err.Error(), "wasn't created by quiver import") {
			t.Fatalf("Upload err = %v, want it to refuse a profile import didn't create", err)
		}
		if lib.moveCalls != 0 || lib.setCalls != 0 || len(lib.createdIns) != 0 {
			t.Errorf("upload continued after refusing the profile: moves=%d sets=%d creates=%d", lib.moveCalls, lib.setCalls, len(lib.createdIns))
		}
	})

	t.Run("server stored a different body", func(t *testing.T) {
		sb := clienttest.New(t)
		p := uploadPlan(sb)
		lib := &fakeLibrary{profileErr: &api.Problem{Status: 404, Code: "not_found"}, badHash: true}
		j := &Journal{Version: 1, Binding: bind}
		saves := 0
		_, err := p.Upload(ctx, lib, newInput(j, func(*Journal) error { saves++; return nil }))
		if err == nil || !strings.Contains(err.Error(), "stored a different body") {
			t.Fatalf("Upload err = %v, want it to notice the server stored a different body", err)
		}
		if len(lib.created) != 1 {
			t.Errorf("CreateProfile called %d times, want 1", len(lib.created))
		}
		if len(lib.createdIns) != 1 {
			t.Errorf("CreateInstruction called %d times, want 1", len(lib.createdIns))
		}
		if lib.moveCalls != 0 {
			t.Errorf("MoveMachine called %d times, want 0 after a bad body hash", lib.moveCalls)
		}
		if lib.setCalls != 0 {
			t.Errorf("SetProfileItems called %d times, want 0 after a bad body hash", lib.setCalls)
		}
	})

	t.Run("happy path", func(t *testing.T) {
		sb := clienttest.New(t)
		p := uploadPlan(sb)
		if len(p.Fragments) != 1 {
			t.Fatalf("plan fragments = %d, want 1", len(p.Fragments))
		}
		lib := &fakeLibrary{profileErr: &api.Problem{Status: 404, Code: "not_found"}}
		j := &Journal{Version: 1, Binding: bind}
		saved := 0
		var savedJournal *Journal
		up, err := p.Upload(ctx, lib, newInput(j, func(jj *Journal) error { saved++; savedJournal = jj; return nil }))
		if err != nil {
			t.Fatalf("Upload: %v", err)
		}
		id, ok := j.Created("p")
		if !ok || id != "new-id" {
			t.Fatalf("journal Created(p) = %q, %v; want the created profile new-id", id, ok)
		}
		if up.Profile != "p" || up.Revision == 0 {
			t.Errorf("uploaded = %+v, want profile p with a revision", up)
		}
		frags := j.Fragments[id]
		if len(frags) != 1 || !strings.HasPrefix(frags[0], "frag-") {
			t.Errorf("journal.Fragments[%s] = %v, want the created fragment ID", id, frags)
		}
		if saved == 0 || savedJournal != j {
			t.Errorf("SaveJournal called %d times (same journal %v), want it saved", saved, savedJournal == j)
		}
		if lib.moveCalls != 1 || len(lib.movedTo) != 1 || lib.movedTo[0] != "m1->p" {
			t.Errorf("MoveMachine calls = %d %v, want once with m1->p", lib.moveCalls, lib.movedTo)
		}
		if lib.setCalls != 1 {
			t.Errorf("SetProfileItems called %d times, want 1", lib.setCalls)
		}
	})

	// A journal saved and loaded gives back the same fragments: the JSON round-trip keeps the profile's list.
	t.Run("journal persisted", func(t *testing.T) {
		dir := t.TempDir()
		j := &Journal{Version: 1, Binding: bind, Profiles: []CreatedProfile{{Slug: "p", ID: "new-id"}},
			Fragments: map[string][]string{"new-id": {"frag-a-claude-code"}}}
		if err := j.Save(dir); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, JournalFile))
		if err != nil {
			t.Fatal(err)
		}
		var check map[string]json.RawMessage
		if err := json.Unmarshal(data, &check); err != nil {
			t.Fatalf("journal isn't JSON: %v", err)
		}
		if _, ok := check["fragments"]; !ok {
			t.Errorf("journal JSON has no fragments field: %s", data)
		}
		got, cleared, err := LoadJournal(dir, bind)
		if err != nil || cleared || !slices.Equal(got.Fragments["new-id"], []string{"frag-a-claude-code"}) {
			t.Errorf("LoadJournal = %+v, cleared=%v, err=%v; want the saved fragments", got, cleared, err)
		}
	})
}

// TestOriginalsRestore: Restore puts each original back when its place is free, empty or occupied only by what
// quiver wrote; something else there is left alone and the original stays in the record. Directories come back
// as trees, the record round-trips through disk, and a damaged index says so.
func TestOriginalsRestore(t *testing.T) {
	sb := clienttest.New(t)
	stateDir := t.TempDir()
	o, err := LoadOriginals(stateDir)
	if err != nil {
		t.Fatalf("LoadOriginals on an empty dir: %v", err)
	}
	if len(o.Items) != 0 || o.Version != 1 {
		t.Fatalf("empty originals = %+v", o)
	}

	// Keep originals from real files, then remove them as the switch-over would.
	p1 := filepath.Join(sb.Paths.Home, ".claude", "one.md")
	p2 := filepath.Join(sb.Paths.Home, ".claude", "two.md")
	p3 := filepath.Join(sb.Paths.Home, ".claude", "three.md")
	p4 := filepath.Join(sb.Paths.Home, ".claude", "four.md")
	skill := filepath.Join(sb.Paths.Home, ".codex", "skills", "demo")

	keepFile := func(path, content string) {
		t.Helper()
		sb.WriteFile(t, path, content)
		if err := o.Keep(Original{Path: path, Kind: "file", Action: "retire", Target: manifest.TargetClaudeCode, Hash: hashOf([]byte(content))}, path); err != nil {
			t.Fatalf("Keep %s: %v", path, err)
		}
	}
	keepFile(p1, "orig\n")
	keepFile(p2, "two orig\n")
	keepFile(p3, "three orig\n")
	keepFile(p4, "four orig\n")
	sb.WriteFile(t, filepath.Join(skill, "SKILL.md"), "---\nname: demo\n---\nDemo\n")
	sb.WriteFile(t, filepath.Join(skill, "scripts", "run.sh"), "#!/bin/sh\necho hi\n")
	if err := o.Keep(Original{Path: skill, Kind: "skill", Action: "retire", Target: manifest.TargetCodex}, skill); err != nil {
		t.Fatalf("Keep skill: %v", err)
	}
	for _, p := range []string{p1, p2, p3, p4, skill} {
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}

	// What's there now: p1 absent, p2 a different user file, p3 an empty file, p4 something quiver wrote.
	sb.WriteFile(t, p2, "user's new text\n")
	sb.WriteFile(t, p3, "")
	sb.WriteFile(t, p4, "quiver wrote this\n")

	restored, err := o.Restore(func(path string) bool { return path == p4 })
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if len(restored) != 5 {
		t.Fatalf("Restore results = %+v, want 5", restored)
	}
	byPath := map[string]Restored{}
	for _, r := range restored {
		byPath[r.Path] = r
	}

	// P1: absent, put back byte for byte.
	if r := byPath[p1]; !r.Done || r.Reason != "" {
		t.Errorf("p1 = %+v, want restored", r)
	}
	if got := sb.ReadFile(t, p1); got != "orig\n" {
		t.Errorf("p1 content = %q, want %q", got, "orig\n")
	}
	// P2: occupied by something else, left alone.
	if r := byPath[p2]; r.Done || !strings.Contains(r.Reason, "something else") {
		t.Errorf("p2 = %+v, want not restored with a reason about something else", r)
	}
	if got := sb.ReadFile(t, p2); got != "user's new text\n" {
		t.Errorf("p2 content = %q, want the user's file untouched", got)
	}
	// P3: an empty file is free to replace.
	if r := byPath[p3]; !r.Done {
		t.Errorf("p3 = %+v, want restored over an empty file", r)
	}
	if got := sb.ReadFile(t, p3); got != "three orig\n" {
		t.Errorf("p3 content = %q, want %q", got, "three orig\n")
	}
	// P4: occupied by quiver's own file, replaced by the original.
	if r := byPath[p4]; !r.Done {
		t.Errorf("p4 = %+v, want restored over quiver's file", r)
	}
	if got := sb.ReadFile(t, p4); got != "four orig\n" {
		t.Errorf("p4 content = %q, want %q", got, "four orig\n")
	}
	// Skill directory: restored as a tree.
	if r := byPath[skill]; !r.Done {
		t.Errorf("skill = %+v, want restored", r)
	}
	if got := sb.ReadFile(t, filepath.Join(skill, "SKILL.md")); got != "---\nname: demo\n---\nDemo\n" {
		t.Errorf("skill SKILL.md = %q", got)
	}
	if got := sb.ReadFile(t, filepath.Join(skill, "scripts", "run.sh")); got != "#!/bin/sh\necho hi\n" {
		t.Errorf("skill scripts/run.sh = %q", got)
	}

	// The record now holds only P2, with its reason; the index was saved with just that.
	onDisk, err := LoadOriginals(stateDir)
	if err != nil {
		t.Fatalf("LoadOriginals after Restore: %v", err)
	}
	if len(onDisk.Items) != 1 || onDisk.Items[0].Path != p2 {
		t.Fatalf("originals after Restore = %+v, want only %s", onDisk.Items, p2)
	}
	if onDisk.Items[0].Hash != hashOf([]byte("two orig\n")) || onDisk.Items[0].Kind != "file" || onDisk.Items[0].Action != "retire" ||
		onDisk.Items[0].Target != manifest.TargetClaudeCode || onDisk.Items[0].Stored == "" {
		t.Errorf("kept original = %+v, want its fields round-tripped", onDisk.Items[0])
	}

	// LoadOriginals after Save round-trips the whole record.
	o2, err := LoadOriginals(stateDir)
	if err != nil {
		t.Fatalf("LoadOriginals: %v", err)
	}
	if len(o2.Items) != len(o.Items) {
		t.Errorf("round-trip items = %d, want %d", len(o2.Items), len(o.Items))
	}

	// A damaged index is an error that says so.
	if err := os.WriteFile(filepath.Join(stateDir, OriginalsFile), []byte("{not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOriginals(stateDir); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("damaged originals: err = %v, want an error mentioning damaged", err)
	}
}

// A rendered instructions file, which starts with the generated header (internal/manifest.InstructionHeader,
// the same line the server renders), is recognised as quiver's and not imported back; so is the rendered header
// with an older wording that other files might still carry, as long as it is a "Managed by quiver" header.
func TestReadInstructionsSkipsQuiverHeader(t *testing.T) {
	sb := clienttest.New(t)
	tk := targetkit.For(sb.Paths)
	header := libmanifest.InstructionHeader("personal", 2)
	if header != targetkit.InstructionHeader("personal", 2) {
		t.Fatalf("server and CLI headers differ: %q vs %q", header, targetkit.InstructionHeader("personal", 2))
	}
	if !strings.HasPrefix(header, "<!-- Managed by quiver (profile: personal, revision 2)") {
		t.Fatalf("header = %q", header)
	}
	// The file is the header line, a blank line and a body, as the CLI renders it.
	rendered := filepath.Join(tk.ClaudeDir(), "CLAUDE.md")
	sb.WriteFile(t, rendered, header+"\n\nBe kind.\n")
	files, skipped := ScanInstructions(tk)
	if len(files) != 0 {
		t.Errorf("files = %+v, want a rendered file left out", files)
	}
	if len(skipped) != 1 || skipped[0].Path != rendered || skipped[0].Reason != "already written by quiver" {
		t.Errorf("skipped = %+v, want %s already written by quiver", skipped, rendered)
	}

	// The same header followed by a fragment body without a blank line is still quiver's.
	sb.WriteFile(t, rendered, header+"\nBe kind.\n")
	if b, reason := readInstructions(rendered); b != nil || reason != "already written by quiver" {
		t.Errorf("readInstructions(rendered) = %q, %q", b, reason)
	}
	// A plain user file is still read.
	sb.WriteFile(t, rendered, "# My rules\n\nBe kind.\n")
	if b, reason := readInstructions(rendered); reason != "" || string(b) != "# My rules\n\nBe kind.\n" {
		t.Errorf("readInstructions(user) = %q, %q", b, reason)
	}
}
