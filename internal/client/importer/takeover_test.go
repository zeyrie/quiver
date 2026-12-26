package importer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/content"
)

// TestWithoutBlockLines: the managed block (from the begin marker line through the end marker line) is
// dropped; everything outside it is kept byte-for-byte.
func TestWithoutBlockLines(t *testing.T) {
	begin, end := targetkit.CodexBlockBegin, targetkit.CodexBlockEnd
	cases := []struct {
		name, in, want string
	}{
		{"no block", "just text\n", "just text\n"},
		{"empty", "", ""},
		{"block only", begin + "\nx\n" + end + "\n", ""},
		{"text before block", "a\n\n" + begin + "\nx\n" + end + "\n", "a\n\n"},
		{"text after block", begin + "\nx\n" + end + "\nbelow\n", "below\n"},
		{"text around block", "a\n" + begin + "\nx\n" + end + "\nb\n", "a\nb\n"},
		{"markers with surrounding spaces", "a\n  " + begin + "  \nx\n\t" + end + "\t\nb\n", "a\nb\n"},
		{"multi-line block body", "a\n" + begin + "\nx\n\n  y\n" + end + "\n", "a\n"},
		// A begin marker without an end marker drops everything from the marker to the end of the text.
		{"begin without end", "a\n" + begin + "\nx\ny\n", "a\n"},
		// An end marker without a begin marker is ordinary text and is kept.
		{"end without begin", "a\n" + end + "\n", "a\n" + end + "\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := string(withoutBlockLines([]byte(c.in))); got != c.want {
				t.Fatalf("withoutBlockLines(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// TestRetireEntryUnchanged: the unchanged check compares what was imported with what's on disk now, for
// files (with and without a managed block), links and skills.
func TestRetireEntryUnchanged(t *testing.T) {
	sb := clienttest.New(t)

	t.Run("file", func(t *testing.T) {
		path := filepath.Join(sb.Root, "file.md")
		sb.WriteFile(t, path, "rules\n")
		e := RetireEntry{Kind: "file", Path: path, Hash: hashOf([]byte("rules\n"))}
		if ok, err := e.unchanged(); err != nil || !ok {
			t.Fatalf("unchanged = %v, %v; want true", ok, err)
		}
		sb.WriteFile(t, path, "rules edited\n")
		if ok, err := e.unchanged(); err != nil || ok {
			t.Fatalf("after edit: unchanged = %v, %v; want false, nil", ok, err)
		}
	})

	t.Run("file/block", func(t *testing.T) {
		block := "\n" + targetkit.CodexBlockBegin + "\nbody\n" + targetkit.CodexBlockEnd + "\n"
		path := filepath.Join(sb.Root, "codex", "AGENTS.md")

		sb.WriteFile(t, path, "rules\n"+block)
		e := RetireEntry{Kind: "file", Path: path, Hash: hashOf([]byte("rules\n")), Block: true}
		if ok, err := e.unchanged(); err != nil || !ok {
			t.Fatalf("block appended: unchanged = %v, %v; want true", ok, err)
		}

		// A file imported without a final newline gets one when the block is appended.
		sb.WriteFile(t, path, "rules"+block)
		e = RetireEntry{Kind: "file", Path: path, Hash: hashOf([]byte("rules")), Block: true}
		if ok, err := e.unchanged(); err != nil || !ok {
			t.Fatalf("no final newline: unchanged = %v, %v; want true", ok, err)
		}

		// A user edit outside the block counts as changed.
		sb.WriteFile(t, path, "rules\n\nmy own text\n"+block)
		if ok, err := e.unchanged(); err != nil || ok {
			t.Fatalf("edit outside the block: unchanged = %v, %v; want false, nil", ok, err)
		}

		// Without a block, the content is compared as written.
		sb.WriteFile(t, path, "rules\n")
		e = RetireEntry{Kind: "file", Path: path, Hash: hashOf([]byte("rules\n")), Block: true}
		if ok, err := e.unchanged(); err != nil || !ok {
			t.Fatalf("no block: unchanged = %v, %v; want true", ok, err)
		}
	})

	t.Run("link", func(t *testing.T) {
		dir := filepath.Join(sb.Root, "target")
		sb.WriteFile(t, filepath.Join(dir, "SKILL.md"), "x\n")
		other := filepath.Join(sb.Root, "other")
		sb.WriteFile(t, filepath.Join(other, "SKILL.md"), "y\n")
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
		e := RetireEntry{Kind: "link", Path: link, Hash: resolved}
		if ok, err := e.unchanged(); err != nil || !ok {
			t.Fatalf("unchanged = %v, %v; want true", ok, err)
		}
		// Repoint the link: not where it pointed at import.
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, link); err != nil {
			t.Fatal(err)
		}
		if ok, err := e.unchanged(); err != nil || ok {
			t.Fatalf("repointed link: unchanged = %v, %v; want false, nil", ok, err)
		}
		// A broken link is a change, not an error.
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(sb.Root, "does-not-exist"), link); err != nil {
			t.Fatal(err)
		}
		if ok, err := e.unchanged(); err != nil || ok {
			t.Fatalf("broken link: unchanged = %v, %v; want false, nil", ok, err)
		}
	})

	t.Run("skill", func(t *testing.T) {
		dir := filepath.Join(sb.Root, "skills", "demo")
		sb.WriteFile(t, filepath.Join(dir, "SKILL.md"), "---\nname: demo\n---\nDemo\n")
		treeHash := func() string {
			var ignored []string
			files, _, reason := readSkill(dir, &ignored)
			if reason != "" {
				t.Fatalf("readSkill: %s", reason)
			}
			tree, err := content.BuildTree(files)
			if err != nil {
				t.Fatal(err)
			}
			h, err := tree.Hash()
			if err != nil {
				t.Fatal(err)
			}
			return h.Prefixed()
		}
		e := RetireEntry{Kind: "skill", Path: dir, Hash: treeHash()}
		if ok, err := e.unchanged(); err != nil || !ok {
			t.Fatalf("unchanged = %v, %v; want true", ok, err)
		}
		sb.WriteFile(t, filepath.Join(dir, "SKILL.md"), "---\nname: demo\n---\nEdited\n")
		if ok, err := e.unchanged(); err != nil || ok {
			t.Fatalf("edited SKILL.md: unchanged = %v, %v; want false, nil", ok, err)
		}
	})

	t.Run("unknown kind", func(t *testing.T) {
		e := RetireEntry{Kind: "bogus", Path: filepath.Join(sb.Root, "x")}
		if _, err := e.unchanged(); err == nil || !strings.Contains(err.Error(), "unknown kind") {
			t.Fatalf("err = %v, want unknown kind", err)
		}
	})
}

// takeoverPlan builds a sandbox with two skills (a in agents and claude-code, b in OpenCode) and instruction
// files for claude-code and codex, scans it and returns the plan plus the paths the test checks against.
func takeoverPlan(t *testing.T) (sb *clienttest.Sandbox, p *Plan, paths map[string]string) {
	t.Helper()
	sb = clienttest.New(t)
	tk := targetkit.For(sb.Paths)
	const skillA = "---\nname: a\ndescription: A\n---\nA\n"
	const skillB = "---\nname: b\ndescription: B\n---\nB\n"
	aAgents := filepath.Join(tk.AgentsSkills(), "a")
	aClaude := filepath.Join(tk.ClaudeSkills(), "a")
	bOpenCode := filepath.Join(tk.OpenCodeConfigDir(), "skills", "b")
	sb.WriteFile(t, filepath.Join(aAgents, "SKILL.md"), skillA)
	sb.WriteFile(t, filepath.Join(aClaude, "SKILL.md"), skillA)
	sb.WriteFile(t, filepath.Join(bOpenCode, "SKILL.md"), skillB)
	sb.WriteFile(t, filepath.Join(tk.ClaudeDir(), "CLAUDE.md"), "# A\n\nx\n\n# B\n\ny\n")
	sb.WriteFile(t, tk.CodexAgentsMD(), "# C\n\nz\n")

	p, err := NewPlan(tk, sb.Paths, nil)
	if err != nil {
		t.Fatalf("NewPlan: %v", err)
	}
	if len(p.Fragments) == 0 {
		t.Fatal("plan has no instruction fragments")
	}
	paths = map[string]string{
		"aAgents": aAgents, "aClaude": aClaude, "bOpenCode": bOpenCode,
		"claudeMD": filepath.Join(tk.ClaudeDir(), "CLAUDE.md"), "codexMD": tk.CodexAgentsMD(),
	}
	return sb, p, paths
}

// TestTakeoverFromPlan: Takeover lists the skill copies quiver links into as adopts and the rest of what
// import took over (skill copies elsewhere, instructions files whose fragments were uploaded) as retires.
func TestTakeoverFromPlan(t *testing.T) {
	_, p, paths := takeoverPlan(t)

	up := &Uploaded{
		Skills: []SkillResult{
			{ID: "a", Action: "created"},
			{ID: "b", Action: "created"},
		},
		Fragments: []FragmentResult{{Slug: "a", Action: "created"}},
	}
	tk := p.Takeover("prof", up)

	// Adopt: exactly the two copies of a, in the directories quiver links into.
	wantAdopt := []string{paths["aAgents"], paths["aClaude"]}
	if len(tk.Adopt) != len(wantAdopt) {
		t.Fatalf("Adopt = %v, want %v", tk.Adopt, wantAdopt)
	}
	for _, w := range wantAdopt {
		found := false
		for _, g := range tk.Adopt {
			if g == w {
				found = true
			}
		}
		if !found {
			t.Errorf("Adopt = %v, missing %s", tk.Adopt, w)
		}
	}

	// Retire: b's OpenCode copy, CLAUDE.md (claude-code's own file only, even though OpenCode falls back to
	// it), and Codex's AGENTS.md with its block check.
	byPath := map[string]RetireEntry{}
	for _, e := range tk.Retire {
		byPath[e.Path] = e
	}
	if len(tk.Retire) != 3 || len(byPath) != 3 {
		t.Fatalf("Retire = %+v, want 3 distinct entries", tk.Retire)
	}
	claudeCount := 0
	for _, e := range tk.Retire {
		if e.Path == paths["claudeMD"] {
			claudeCount++
		}
	}
	if claudeCount != 1 {
		t.Errorf("CLAUDE.md appears %d times in Retire, want once", claudeCount)
	}

	b := byPath[paths["bOpenCode"]]
	if b.Kind != "skill" || b.ReplacedBy != manifest.TargetAgents || b.Target != manifest.TargetOpenCode || b.Path != paths["bOpenCode"] {
		t.Errorf("b entry = %+v, want skill for opencode replaced by agents", b)
	}
	if b.Hash == "" || !strings.HasPrefix(b.Hash, "sha256:") {
		t.Errorf("b hash = %q, want a tree hash", b.Hash)
	}
	// b's hash is the skill's tree hash, so the same skill still on disk is unchanged.
	if ok, err := b.unchanged(); err != nil || !ok {
		t.Errorf("b unchanged = %v, %v; want true", ok, err)
	}

	c := byPath[paths["claudeMD"]]
	if c.Kind != "file" || c.ReplacedBy != manifest.TargetClaudeCode || c.Block || c.Target != manifest.TargetClaudeCode {
		t.Errorf("CLAUDE.md entry = %+v, want file for claude-code, no block", c)
	}

	x := byPath[paths["codexMD"]]
	if x.Kind != "file" || x.ReplacedBy != manifest.TargetCodex || !x.Block || x.Target != manifest.TargetCodex {
		t.Errorf("codex AGENTS.md entry = %+v, want file for codex with Block", x)
	}

	// A skipped skill isn't taken over: its copies stay as they are.
	skipped := &Uploaded{
		Skills:    []SkillResult{{ID: "a", Action: "created"}, {ID: "b", Action: "skipped"}},
		Fragments: up.Fragments,
	}
	for _, e := range p.Takeover("prof", skipped).Retire {
		if e.Path == paths["bOpenCode"] {
			t.Errorf("skipped skill b is in Retire: %+v", e)
		}
	}

	// With no fragments uploaded, no instructions files are retired.
	noFrags := &Uploaded{Skills: up.Skills}
	for _, e := range p.Takeover("prof", noFrags).Retire {
		if strings.HasSuffix(e.Path, "CLAUDE.md") || strings.HasSuffix(e.Path, "AGENTS.md") {
			t.Errorf("instructions file retired without fragments: %+v", e)
		}
	}

	// AdoptOnly accepts the adopt paths (cleaned) and nothing else.
	allow := tk.AdoptOnly()
	for _, a := range tk.Adopt {
		if !allow(a) || !allow(a+"/.") || !allow(a+"//") {
			t.Errorf("AdoptOnly rejects adopt path %s or a cleaned form of it", a)
		}
	}
	for _, other := range []string{paths["bOpenCode"], paths["claudeMD"], paths["codexMD"], filepath.Join(paths["aAgents"], "child"), ""} {
		if allow(other) {
			t.Errorf("AdoptOnly accepts %q, want only the adopt paths", other)
		}
	}

	// Retirements carry the same paths, targets and replacement targets, each with its unchanged check.
	rs := tk.Retirements(nil, nil)
	if len(rs) != len(tk.Retire) {
		t.Fatalf("Retirements = %d, want %d", len(rs), len(tk.Retire))
	}
	for i, r := range rs {
		e := tk.Retire[i]
		if r.Target != e.Target || r.Path != e.Path || r.Label != e.Label || r.ReplacedBy != e.ReplacedBy || r.Verify == nil || (r.Leave != nil) != e.Block {
			t.Errorf("retirement %d = %+v, want from %+v", i, r, e)
		}
	}
}

// TestJournalRoundTrip: a missing journal is empty (version 1); Save writes it 0600 and Load reads it back; a
// damaged or newer journal is an error with a helpful message.
func TestJournalRoundTrip(t *testing.T) {
	sb := clienttest.New(t)
	dir := sb.Paths.StateDir
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}

	bind := Binding{Server: "https://q.example", Account: "ann", MachineID: "m-1"}
	j, cleared, err := LoadJournal(dir, bind)
	if err != nil || cleared {
		t.Fatalf("LoadJournal on empty dir: %v, %v", cleared, err)
	}
	if j.Version != 1 || j.Pending != nil || len(j.Profiles) != 0 || j.Binding != bind {
		t.Fatalf("empty journal = %+v, want version 1 with nothing pending", j)
	}

	want := &Journal{
		Version:  1,
		Binding:  bind,
		Profiles: []CreatedProfile{{Slug: "prof-a", ID: "id-a"}, {Slug: "prof-b", ID: "id-b"}},
		Pending: &Takeover{
			Profile: "prof-a",
			Adopt:   []string{"/x/.agents/skills/a"},
			Retire: []RetireEntry{{
				Target: manifest.TargetClaudeCode, Path: "/x/.claude/CLAUDE.md", Kind: "file",
				Hash: hashOf([]byte("rules\n")), Label: "instructions", ReplacedBy: manifest.TargetClaudeCode,
			}},
		},
	}
	if err := want.Save(dir); err != nil {
		t.Fatalf("Save: %v", err)
	}
	fi, err := os.Stat(filepath.Join(dir, JournalFile))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("journal mode = %v, want 0600", fi.Mode().Perm())
	}
	got, _, err := LoadJournal(dir, bind)
	if err != nil {
		t.Fatalf("LoadJournal after Save: %v", err)
	}
	if id, ok := got.Created("prof-b"); len(got.Profiles) != 2 || !ok || id != "id-b" {
		t.Errorf("Profiles = %v, want prof-a and prof-b", got.Profiles)
	}
	if got.Pending == nil || got.Pending.Profile != "prof-a" || len(got.Pending.Adopt) != 1 || len(got.Pending.Retire) != 1 {
		t.Fatalf("Pending = %+v, want the saved takeover", got.Pending)
	}
	re := got.Pending.Retire[0]
	if re.Target != manifest.TargetClaudeCode || re.Path != "/x/.claude/CLAUDE.md" || re.Kind != "file" ||
		re.Hash != hashOf([]byte("rules\n")) || re.Label != "instructions" || re.ReplacedBy != manifest.TargetClaudeCode {
		t.Errorf("Pending.Retire[0] = %+v, want the saved entry", re)
	}

	// A damaged file is an error that says so.
	sb.WriteFile(t, filepath.Join(dir, JournalFile), "{not json\n")
	if _, _, err := LoadJournal(dir, bind); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("damaged journal: err = %v, want an error mentioning damaged", err)
	}
	// A journal from a newer quiver is refused.
	sb.WriteFile(t, filepath.Join(dir, JournalFile), `{"version":2}`+"\n")
	if _, _, err := LoadJournal(dir, bind); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Errorf("newer journal: err = %v, want an error mentioning newer", err)
	}
}
