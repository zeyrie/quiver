package doctor_test

import (
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/doctor"
	"github.com/zeyrie/quiver/internal/client/importer"
)

// finding checks one finding.
type wantFinding struct {
	status                                              doctor.Status
	kind, path, keyPath, itemKind, target, message, fix string
	fixable                                             bool
}

// having asserts the check holds a finding matching w (fixable false unless set).
func having(t *testing.T, c doctor.Check) func(w wantFinding) {
	t.Helper()
	return func(w wantFinding) {
		t.Helper()
		for _, f := range c.Findings {
			match := f.Status == w.status && f.Kind == w.kind && f.Path == w.path && f.KeyPath == w.keyPath &&
				f.ItemKind == w.itemKind && f.Target == w.target && f.Message == w.message && f.Fix == w.fix && f.Fixable == w.fixable
			if match {
				return
			}
		}
		t.Errorf("check %s has no finding %+v; it has %+v", c.Name, w, c.Findings)
	}
}

func TestChecksAndStatus(t *testing.T) {
	// Info never raises a status: a check with only info findings is ok; warn makes it warn; problem wins.
	if got := doctor.Worst([]doctor.Check{doctor.ServerCheck(true, "")}); got != doctor.StatusOK {
		t.Errorf("Worst(info only) = %q, want ok", got)
	}
	if got := doctor.Worst([]doctor.Check{doctor.ServerCheck(true, ""), doctor.CodexOverrideCheck("/home/u", true, false)}); got != doctor.StatusWarn {
		t.Errorf("Worst(info, warn) = %q, want warn", got)
	}
	if got := doctor.Worst([]doctor.Check{doctor.ServerCheck(true, ""), doctor.LockCheck(true), doctor.DuplicateSkillsCheck("/home/u", []doctor.Duplicate{{Tool: "codex", ID: "x", Paths: []string{"a", "b"}}})}); got != doctor.StatusProblem {
		t.Errorf("Worst(info, warn, problem) = %q, want problem", got)
	}
	if got := doctor.Worst(nil); got != doctor.StatusOK {
		t.Errorf("Worst(nil) = %q, want ok", got)
	}

	server := doctor.ServerCheck(true, "")
	having(t, server)(wantFinding{status: doctor.StatusInfo, kind: doctor.KindCLIVersionUnchecked,
		message: "this CLI is dev; the server doesn't announce a minimum CLI version yet (QVR-14)"})
	if server.Status != doctor.StatusOK {
		t.Errorf("server (reachable) status = %q, want ok (only an info finding)", server.Status)
	}
	off := doctor.ServerCheck(false, "can't reach the server: down")
	if off.Status != doctor.StatusWarn || len(off.Findings) != 2 || off.Findings[0].Status != doctor.StatusWarn ||
		off.Findings[0].Kind != doctor.KindOffline || off.Findings[0].Message != "can't reach the server: down" ||
		off.Findings[1].Kind != doctor.KindCLIVersionUnchecked || off.Findings[1].Status != doctor.StatusInfo {
		t.Errorf("server (offline) = %+v", off)
	}
	if l := doctor.LockCheck(false); l.Status != doctor.StatusOK || l.Summary != "no sync is running" || len(l.Findings) != 0 {
		t.Errorf("lock (free) = %+v", l)
	}
	having(t, doctor.LockCheck(true))(wantFinding{status: doctor.StatusWarn, kind: doctor.KindSyncRunning, message: "a sync is running now; results may change"})

	// codex_override: message when the codex target is active ("there") and when it isn't.
	having(t, doctor.CodexOverrideCheck("/home/u", true, true))(wantFinding{status: doctor.StatusWarn, kind: doctor.KindCodexOverride,
		path: "~/.codex/AGENTS.override.md", target: "codex",
		message: "Codex reads ~/.codex/AGENTS.override.md instead of ~/.codex/AGENTS.md, so it ignores quiver's instructions block there",
		fix:     "merge it into ~/.codex/AGENTS.md and delete it"})
	having(t, doctor.CodexOverrideCheck("/home/u", true, false))(wantFinding{status: doctor.StatusWarn, kind: doctor.KindCodexOverride,
		path: "~/.codex/AGENTS.override.md", target: "codex",
		message: "Codex reads ~/.codex/AGENTS.override.md instead of ~/.codex/AGENTS.md, so Codex ignores ~/.codex/AGENTS.md while it exists",
		fix:     "merge it into ~/.codex/AGENTS.md and delete it"})
	if c := doctor.CodexOverrideCheck("/home/u", false, true); c.Status != doctor.StatusOK || len(c.Findings) != 0 {
		t.Errorf("codex_override without the file = %+v", c)
	}

	// duplicate_skills: per-tool summaries joined with "; ", Codex first; a Codex-only and an OpenCode-only check.
	sk := doctor.DuplicateSkillsCheck("/home/u", []doctor.Duplicate{
		{Tool: "codex", ID: "x", Paths: []string{"~/.agents/skills/x", "~/.codex/skills/x"}},
		{Tool: "opencode", ID: "demo", Paths: []string{"~/.claude/skills/demo", "~/.config/opencode/skills/demo"}, DifferentContent: true},
	})
	have := having(t, sk)
	have(wantFinding{status: doctor.StatusProblem, kind: doctor.KindDuplicateID, target: "codex",
		message: "Codex lists skill x twice: ~/.agents/skills/x and ~/.codex/skills/x", fix: "remove one copy, e.g. rm -r ~/.codex/skills/x"})
	have(wantFinding{status: doctor.StatusProblem, kind: doctor.KindDifferentContent, target: "opencode",
		message: "OpenCode reads skill demo from ~/.claude/skills/demo and ~/.config/opencode/skills/demo with different content and uses only one",
		fix:     "keep one copy: remove or rename the others (quiver import can take one into the library)"})
	if want := "Codex lists 1 skill ID twice; OpenCode sees 1 skill ID more than once, with different content"; sk.Summary != want {
		t.Errorf("duplicate_skills summary = %q, want %q", sk.Summary, want)
	}
	// OpenCode only: two IDs.
	oc := doctor.DuplicateSkillsCheck("/home/u", []doctor.Duplicate{
		{Tool: "opencode", ID: "a", Paths: []string{"~/.claude/skills/a", "~/.config/opencode/skills/a"}, DifferentContent: true},
		{Tool: "opencode", ID: "b", Paths: []string{"~/.agents/skills/b", "~/.config/opencode/skills/b"}, DifferentContent: true},
	})
	if want := "OpenCode sees 2 skill IDs more than once, with different content"; oc.Summary != want {
		t.Errorf("OpenCode-only duplicate_skills summary = %q, want %q", oc.Summary, want)
	}
	if c := doctor.DuplicateSkillsCheck("/home/u", nil); c.Status != doctor.StatusOK || c.Summary != "no skill ID is read twice" || len(c.Findings) != 0 {
		t.Errorf("no duplicates check = %+v", c)
	}

	// unmanaged_skills: info only, never a problem. Only copies get the import fix; links from another tool's
	// directory, links from elsewhere and .git checkouts are left alone.
	un := doctor.UnmanagedSkillsCheck([]doctor.LocalSkill{
		{ID: "a", Paths: []string{"~/.agents/skills/a"}, Origin: doctor.OriginCopy},
		{ID: "b", Paths: []string{"~/.claude/skills/b"}, Origin: doctor.OriginInstaller},
		{ID: "c", Paths: []string{"~/.agents/skills/c"}, Origin: doctor.OriginLocal},
		{ID: "d", Paths: []string{"~/.agents/skills/d"}, Origin: doctor.OriginCheckout},
	})
	if un.Status != doctor.StatusOK {
		t.Errorf("unmanaged_skills status = %q, want ok", un.Status)
	}
	uh := having(t, un)
	uh(wantFinding{status: doctor.StatusInfo, kind: doctor.KindLocalSkill, message: "~/.agents/skills/a (a copy)", fix: "quiver import"})
	uh(wantFinding{status: doctor.StatusInfo, kind: doctor.KindLocalSkill, message: "~/.claude/skills/b (linked from another tool's directory; managed by another tool; left alone)"})
	uh(wantFinding{status: doctor.StatusInfo, kind: doctor.KindLocalSkill, message: "~/.agents/skills/c (linked from outside the tools' skill directories; your own copy; left alone)"})
	uh(wantFinding{status: doctor.StatusInfo, kind: doctor.KindLocalSkill, message: "~/.agents/skills/d (your own checkout, with a .git directory; left alone)"})
	if want := "1 unmanaged skill quiver import can take; 3 unmanaged skills left alone (another tool's or your own)"; un.Summary != want {
		t.Errorf("unmanaged_skills summary (both) = %q, want %q", un.Summary, want)
	}
	// Summary for each group alone, and none.
	if c := doctor.UnmanagedSkillsCheck([]doctor.LocalSkill{
		{ID: "a", Paths: []string{"~/.agents/skills/a"}, Origin: doctor.OriginCopy},
		{ID: "b", Paths: []string{"~/.agents/skills/b"}, Origin: doctor.OriginCopy},
	}); c.Summary != "2 unmanaged skills quiver import can take" {
		t.Errorf("importable-only summary = %q", c.Summary)
	}
	if c := doctor.UnmanagedSkillsCheck([]doctor.LocalSkill{
		{ID: "c", Paths: []string{"~/.agents/skills/c"}, Origin: doctor.OriginLocal},
	}); c.Summary != "1 unmanaged skill left alone (another tool's or your own)" {
		t.Errorf("left-alone-only summary = %q", c.Summary)
	}
	// An unknown origin: the paths alone, no fix, left alone.
	if c := doctor.UnmanagedSkillsCheck([]doctor.LocalSkill{{ID: "e", Paths: []string{"~/.agents/skills/e"}}}); c.Summary != "1 unmanaged skill left alone (another tool's or your own)" || len(c.Findings) != 1 || c.Findings[0].Message != "~/.agents/skills/e" || c.Findings[0].Fix != "" {
		t.Errorf("unknown-origin unmanaged_skills = %+v", c)
	}
	if c := doctor.UnmanagedSkillsCheck(nil); c.Status != doctor.StatusOK || c.Summary != "no unmanaged skills found" || len(c.Findings) != 0 {
		t.Errorf("no unmanaged skills check = %+v", c)
	}

	// import: stale journal, pending switch-over, kept retirements, leftovers, originals.
	ic := doctor.ImportCheck("/home/u", doctor.ImportOptions{
		StaleJournal: true, JournalPath: "/home/u/.local/state/quiver/import.json",
		OriginalsPath: "/home/u/.local/state/quiver/originals.json",
		Pending: &importer.Takeover{
			Adopt:  []string{"/home/u/.agents/skills/demo"},
			Retire: []importer.RetireEntry{{Target: "claude-code", Path: "/home/u/.claude/CLAUDE.md", Kind: "file", ReplacedBy: "claude-code"}},
		},
		Kept: []importer.RetireEntry{
			{Target: "claude-code", Path: "/home/u/.claude/CLAUDE.md", Kind: "file"},
			{Target: "opencode", Path: "/home/u/.config/opencode/skills/demo", Kind: "skill"},
			{Target: "codex", Path: "/home/u/.codex/AGENTS.md", Kind: "file"}, // gone: not shown
		},
		KeptPresent:    func(p string) bool { return p != "/home/u/.codex/AGENTS.md" },
		OriginalsCount: 2,
		Plan:           &apply.Plan{},
	})
	if ic.Status != doctor.StatusProblem {
		t.Errorf("import check status = %q, want problem", ic.Status)
	}
	ih := having(t, ic)
	ih(wantFinding{status: doctor.StatusWarn, kind: doctor.KindStaleJournal, path: "~/.local/state/quiver/import.json",
		message: "import.json belongs to another enrollment", fix: "quiver doctor --fix removes it", fixable: true})
	ih(wantFinding{status: doctor.StatusProblem, kind: doctor.KindPendingSwitchOver, path: "~/.agents/skills/demo",
		message: "import took this over; the switch-over hasn't replaced it yet", fix: "quiver sync --adopt"})
	ih(wantFinding{status: doctor.StatusProblem, kind: doctor.KindPendingSwitchOver, path: "~/.claude/CLAUDE.md",
		message: "import took this over; the switch-over hasn't replaced it yet", fix: "quiver sync --adopt"})
	ih(wantFinding{status: doctor.StatusWarn, kind: doctor.KindKeptRetirement, path: "~/.claude/CLAUDE.md",
		message: "Claude Code reads these instructions twice: quiver's and ~/.claude/CLAUDE.md",
		fix:     "delete ~/.claude/CLAUDE.md, or run quiver import again after undoing your edit"})
	ih(wantFinding{status: doctor.StatusWarn, kind: doctor.KindKeptRetirement, path: "~/.config/opencode/skills/demo",
		message: "a skill copy import took over is still here", fix: "delete it, or run quiver import again"})
	ih(wantFinding{status: doctor.StatusInfo, kind: doctor.KindOriginals, path: "~/.local/state/quiver/originals.json",
		message: "2 files and skills quiver import replaced are kept", fix: "quiver unenroll --restore puts them back"})
	for _, f := range ic.Findings {
		if f.Path == "~/.codex/AGENTS.md" {
			t.Errorf("a kept retirement whose path is gone was shown: %+v", f)
		}
	}

	// Leftovers: fixable (pending retire, replacing target has nothing to write), mv when free, check otherwise.
	lc := doctor.ImportCheck("/home/u", doctor.ImportOptions{
		Pending: &importer.Takeover{Retire: []importer.RetireEntry{{Target: "claude-code", Path: "/home/u/.claude/CLAUDE.md", Kind: "file", ReplacedBy: "claude-code"}}},
		Leftovers: []doctor.Leftover{
			{Path: "/home/u/.claude/.CLAUDE.md.quiver-retire-abc", Original: "/home/u/.claude/CLAUDE.md", OriginalFree: true},
			{Path: "/home/u/.claude/.CLAUDE.md.quiver-retire-def", Original: "/home/u/.claude/CLAUDE.md", OriginalFree: false},
		},
		Plan: &apply.Plan{Changes: []apply.Change{{Action: apply.ActionNone, Target: "claude-code"}}},
	})
	lh := having(t, lc)
	lh(wantFinding{status: doctor.StatusProblem, kind: doctor.KindRetireLeftover, path: "~/.claude/.CLAUDE.md.quiver-retire-abc",
		message: "an interrupted switch-over left a renamed copy of ~/.claude/CLAUDE.md", fix: "quiver doctor --fix", fixable: true})
	lh(wantFinding{status: doctor.StatusProblem, kind: doctor.KindRetireLeftover, path: "~/.claude/.CLAUDE.md.quiver-retire-def",
		message: "an interrupted switch-over left a renamed copy of ~/.claude/CLAUDE.md", fix: "quiver doctor --fix", fixable: true})
	lc = doctor.ImportCheck("/home/u", doctor.ImportOptions{
		Leftovers: []doctor.Leftover{
			{Path: "/home/u/.claude/.CLAUDE.md.quiver-retire-abc", Original: "/home/u/.claude/CLAUDE.md", OriginalFree: true},
			{Path: "/home/u/.claude/.CLAUDE.md.quiver-retire-def", Original: "/home/u/.claude/CLAUDE.md", OriginalFree: false},
		},
	})
	lh = having(t, lc)
	lh(wantFinding{status: doctor.StatusProblem, kind: doctor.KindRetireLeftover, path: "~/.claude/.CLAUDE.md.quiver-retire-abc",
		message: "an interrupted switch-over left a renamed copy of ~/.claude/CLAUDE.md",
		fix:     "mv ~/.claude/.CLAUDE.md.quiver-retire-abc ~/.claude/CLAUDE.md"})
	lh(wantFinding{status: doctor.StatusProblem, kind: doctor.KindRetireLeftover, path: "~/.claude/.CLAUDE.md.quiver-retire-def",
		message: "an interrupted switch-over left a renamed copy of ~/.claude/CLAUDE.md",
		fix:     "check it and delete it (it's a copy of your old ~/.claude/CLAUDE.md)"})
}
