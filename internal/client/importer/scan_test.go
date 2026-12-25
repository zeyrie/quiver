package importer

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/content"
)

// findGroup returns the group with id, or nil when the scan has none.
func findGroup(scan *SkillScan, id string) *SkillGroup {
	for i := range scan.Groups {
		if scan.Groups[i].ID == id {
			return &scan.Groups[i]
		}
	}
	return nil
}

// skippedFor returns the Skipped entries whose Path is path.
func skippedFor(scan *SkillScan, path string) []Skipped {
	var out []Skipped
	for _, s := range scan.Skipped {
		if s.Path == path {
			out = append(out, s)
		}
	}
	return out
}

func TestScanSkillsGroups(t *testing.T) {
	sb := clienttest.New(t)
	p := targetkit.For(sb.Paths)
	home := sb.Paths.Home

	const alphaMD = "---\nname: alpha\ndescription: A\n---\nAlpha\n"
	sb.WriteFile(t, filepath.Join(p.AgentsSkills(), "alpha", "SKILL.md"), alphaMD)
	sb.WriteFile(t, filepath.Join(p.ClaudeSkills(), "alpha", "SKILL.md"), alphaMD)

	sb.WriteFile(t, filepath.Join(p.AgentsSkills(), "beta", "SKILL.md"), "beta one\n")
	sb.WriteFile(t, filepath.Join(p.OpenCodeConfigDir(), "skills", "beta", "SKILL.md"), "beta two\n")

	gamma := filepath.Join(p.CodexDir(), "skills", "gamma")
	sb.WriteFile(t, filepath.Join(gamma, "SKILL.md"), "---\nname: gamma\ndescription: G\n---\nGamma\n")
	runSh := filepath.Join(gamma, "scripts", "run.sh")
	sb.WriteFile(t, runSh, "#!/bin/sh\necho hi\n")
	if err := os.Chmod(runSh, 0o755); err != nil {
		t.Fatal(err)
	}

	scan, err := ScanSkills(p, sb.Paths)
	if err != nil {
		t.Fatalf("ScanSkills: %v", err)
	}
	if len(scan.Skipped) != 0 {
		t.Fatalf("unexpected skipped entries: %+v", scan.Skipped)
	}

	// Groups come out sorted by ID.
	var ids []string
	for _, g := range scan.Groups {
		ids = append(ids, g.ID)
	}
	if !slices.Equal(ids, []string{"alpha", "beta", "gamma"}) {
		t.Fatalf("group IDs = %v, want [alpha beta gamma]", ids)
	}

	// alpha: two identical copies fold into one variant, listed agents then claude-code.
	ag := findGroup(scan, "alpha")
	if ag == nil || len(ag.Variants) != 1 || len(ag.Variants[0].Copies) != 2 {
		t.Fatalf("alpha group = %+v, want 1 variant with 2 copies", ag)
	}
	if ag.Conflict() {
		t.Errorf("alpha reported a conflict, want identical copies to agree")
	}
	copies := ag.Variants[0].Copies
	if copies[0].Dir.Tool != manifest.TargetAgents || copies[1].Dir.Tool != manifest.TargetClaudeCode {
		t.Errorf("alpha copy tools = %q, %q; want agents, claude-code", copies[0].Dir.Tool, copies[1].Dir.Tool)
	}
	if copies[0].Path != filepath.Join(p.AgentsSkills(), "alpha") || copies[1].Path != filepath.Join(p.ClaudeSkills(), "alpha") {
		t.Errorf("alpha copy paths = %q, %q", copies[0].Path, copies[1].Path)
	}
	if len(ag.Variants[0].Files) != 1 || ag.Variants[0].Files[0].Path != "SKILL.md" {
		t.Errorf("alpha files = %+v", ag.Variants[0].Files)
	}

	// beta: different content in two directories is a conflict.
	bg := findGroup(scan, "beta")
	if bg == nil || len(bg.Variants) != 2 {
		t.Fatalf("beta group = %+v, want 2 variants", bg)
	}
	if !bg.Conflict() {
		t.Errorf("beta did not report a conflict")
	}
	if bg.Variants[0].Tree == bg.Variants[1].Tree {
		t.Errorf("beta variants have equal trees for different content")
	}
	if ag2 := findGroup(scan, "alpha"); ag2 != nil && ag2.Variants[0].Tree == bg.Variants[0].Tree {
		t.Errorf("alpha and beta trees are equal")
	}

	// gamma: one codex copy with an executable script.
	gg := findGroup(scan, "gamma")
	if gg == nil || len(gg.Variants) != 1 || len(gg.Variants[0].Copies) != 1 {
		t.Fatalf("gamma group = %+v, want 1 variant with 1 copy", gg)
	}
	if gg.Variants[0].Copies[0].Dir.Tool != manifest.TargetCodex {
		t.Errorf("gamma tool = %q, want codex", gg.Variants[0].Copies[0].Dir.Tool)
	}
	modes := map[string]string{}
	for _, f := range gg.Variants[0].Files {
		modes[f.Path] = f.Mode
	}
	if modes["scripts/run.sh"] != content.ModeExecutable {
		t.Errorf("run.sh mode = %q, want %q", modes["scripts/run.sh"], content.ModeExecutable)
	}
	if modes["SKILL.md"] != content.ModeRegular {
		t.Errorf("SKILL.md mode = %q, want %q", modes["SKILL.md"], content.ModeRegular)
	}
	if _, ok := modes["run.sh"]; ok {
		t.Errorf("run.sh found at the skill root, want scripts/run.sh")
	}
	// Tiny sanity check on the test home being used rather than the developer's.
	if !strings.HasPrefix(home, sb.Root) {
		t.Fatalf("sandbox home %q is outside its root %q", home, sb.Root)
	}
}

func TestScanSkillsSkipsAndExternal(t *testing.T) {
	sb := clienttest.New(t)
	p := targetkit.For(sb.Paths)
	home := sb.Paths.Home
	mustSymlink := func(target, link string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(link), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}

	// Reserved IDs in Claude Code's and Codex's directories.
	synced := filepath.Join(p.ClaudeSkills(), "synced")
	sb.WriteFile(t, filepath.Join(synced, "SKILL.md"), "x\n")
	anthropic := filepath.Join(p.ClaudeSkills(), "anthropic-skills-x")
	sb.WriteFile(t, filepath.Join(anthropic, "SKILL.md"), "x\n")
	system := filepath.Join(p.CodexDir(), "skills", ".system")
	sb.WriteFile(t, filepath.Join(system, "SKILL.md"), "x\n")

	// Invalid skill ID.
	badID := filepath.Join(p.AgentsSkills(), "Bad_Name")
	sb.WriteFile(t, filepath.Join(badID, "SKILL.md"), "x\n")

	// A directory with no SKILL.md.
	empty := filepath.Join(p.AgentsSkills(), "empty")
	sb.WriteFile(t, filepath.Join(empty, "readme.md"), "no skill here\n")

	// A symlink inside a skill.
	linky := filepath.Join(p.AgentsSkills(), "linky")
	sb.WriteFile(t, filepath.Join(linky, "SKILL.md"), "x\n")
	if err := os.Symlink("SKILL.md", filepath.Join(linky, "alias.md")); err != nil {
		t.Fatal(err)
	}

	// External installer link: into another tool's hidden directory.
	extDir := filepath.Join(home, ".some-installer", "skills", "ext")
	sb.WriteFile(t, filepath.Join(extDir, "SKILL.md"), "ext\n")
	extLink := filepath.Join(p.ClaudeSkills(), "ext")
	mustSymlink(extDir, extLink)

	// External local link: into the user's own checkout.
	mineDir := filepath.Join(home, "code", "skills", "mine")
	sb.WriteFile(t, filepath.Join(mineDir, "SKILL.md"), "mine\n")
	mineLink := filepath.Join(p.AgentsSkills(), "mine")
	mustSymlink(mineDir, mineLink)

	// Alias link between two scanned directories: one skill in two places.
	sharedDir := filepath.Join(p.AgentsSkills(), "shared")
	sb.WriteFile(t, filepath.Join(sharedDir, "SKILL.md"), "shared\n")
	sharedLink := filepath.Join(p.ClaudeSkills(), "shared")
	mustSymlink(sharedDir, sharedLink)

	// Already managed: a link into quiver's store.
	keptStore := sb.Paths.SkillDir("kept")
	sb.WriteFile(t, filepath.Join(keptStore, "SKILL.md"), "kept\n")
	keptLink := filepath.Join(p.AgentsSkills(), "kept")
	mustSymlink(keptStore, keptLink)

	// Finder metadata in a real skill is ignored, not uploaded.
	alpha := filepath.Join(p.AgentsSkills(), "alpha")
	sb.WriteFile(t, filepath.Join(alpha, "SKILL.md"), "---\nname: alpha\ndescription: A\n---\nAlpha\n")
	sb.WriteFile(t, filepath.Join(alpha, ".DS_Store"), "\x00\x00\x00\x01Bud1")

	// A broken symlink.
	gone := filepath.Join(p.AgentsSkills(), "gone")
	mustSymlink(filepath.Join(home, "does-not-exist"), gone)

	// A file over the per-file limit (MaxFileSize+1 bytes).
	huge := filepath.Join(p.AgentsSkills(), "huge")
	sb.WriteFile(t, filepath.Join(huge, "SKILL.md"), "huge\n")
	sb.WriteFile(t, filepath.Join(huge, "big.bin"), strings.Repeat("a", content.MaxFileSize+1))

	scan, err := ScanSkills(p, sb.Paths)
	if err != nil {
		t.Fatalf("ScanSkills: %v", err)
	}

	for _, tc := range []struct {
		name, path, reason string
	}{
		{"synced", synced, "reserved"},
		{"anthropic-skills-x", anthropic, "reserved"},
		{".system", system, "reserved"},
		{"Bad_Name", badID, "valid skill ID"},
		{"empty", empty, "no SKILL.md"},
		{"linky", linky, "symlink"},
		{"gone", gone, "leads nowhere"},
		{"huge", huge, "larger than"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			skips := skippedFor(scan, tc.path)
			if len(skips) != 1 {
				t.Fatalf("skipped entries for %s = %+v, want exactly one", tc.path, skips)
			}
			if !strings.Contains(skips[0].Reason, tc.reason) {
				t.Errorf("reason for %s = %q, want it to contain %q", tc.name, skips[0].Reason, tc.reason)
			}
		})
	}

	// External skills: origin distinguishes installers from local checkouts.
	checkExternal := func(id, path, target, origin string) {
		t.Helper()
		var found []External
		for _, e := range scan.External {
			if e.ID == id {
				found = append(found, e)
			}
		}
		if len(found) != 1 {
			t.Fatalf("external entries for %s = %+v, want exactly one", id, found)
		}
		e := found[0]
		if e.Path != path || e.Target != target || e.Origin != origin {
			t.Errorf("external %s = %+v, want path %q, target %q, origin %q", id, e, path, target, origin)
		}
		if findGroup(scan, id) != nil {
			t.Errorf("external %s also appears in Groups", id)
		}
	}
	checkExternal("ext", extLink, extDir, "installer")
	checkExternal("mine", mineLink, mineDir, "local")

	// shared: alias link resolves to the real directory and folds into one variant with two copies.
	sg := findGroup(scan, "shared")
	if sg == nil || len(sg.Variants) != 1 || len(sg.Variants[0].Copies) != 2 {
		t.Fatalf("shared group = %+v, want 1 variant with 2 copies", sg)
	}
	var agentsCopy, claudeCopy Copy
	for _, c := range sg.Variants[0].Copies {
		switch c.Dir.Tool {
		case manifest.TargetAgents:
			agentsCopy = c
		case manifest.TargetClaudeCode:
			claudeCopy = c
		}
	}
	if agentsCopy.Path != sharedDir || agentsCopy.Link != "" {
		t.Errorf("agents copy = %+v, want real directory with no link", agentsCopy)
	}
	if claudeCopy.Path != sharedLink || claudeCopy.Link == "" {
		t.Errorf("claude copy = %+v, want symlink with a non-empty Link", claudeCopy)
	}

	// kept: a link into quiver's store is already managed.
	if !slices.Contains(scan.Managed, keptLink) {
		t.Errorf("managed paths = %v, want %s", scan.Managed, keptLink)
	}
	if findGroup(scan, "kept") != nil {
		t.Errorf("managed skill kept appears in Groups")
	}

	// alpha: only SKILL.md is kept; .DS_Store is recorded as ignored.
	ag := findGroup(scan, "alpha")
	if ag == nil || len(ag.Variants) != 1 {
		t.Fatalf("alpha group = %+v, want 1 variant", ag)
	}
	for _, f := range ag.Variants[0].Files {
		if strings.Contains(f.Path, ".DS_Store") {
			t.Errorf("ignored .DS_Store included in alpha files: %+v", ag.Variants[0].Files)
		}
	}
	if len(ag.Variants[0].Files) != 1 || ag.Variants[0].Files[0].Path != "SKILL.md" {
		t.Errorf("alpha files = %+v, want only SKILL.md", ag.Variants[0].Files)
	}
	if !slices.Contains(scan.Ignored, ".DS_Store") {
		t.Errorf("Ignored = %v, want it to contain .DS_Store", scan.Ignored)
	}
}

func TestScanSkillsNoDirs(t *testing.T) {
	sb := clienttest.New(t)
	p := targetkit.For(sb.Paths)

	scan, err := ScanSkills(p, sb.Paths)
	if err != nil {
		t.Fatalf("ScanSkills: %v", err)
	}
	if len(scan.Groups) != 0 || len(scan.External) != 0 || len(scan.Managed) != 0 ||
		len(scan.Skipped) != 0 || len(scan.Ignored) != 0 {
		t.Errorf("scan of an empty home = %+v, want everything empty", scan)
	}
}
