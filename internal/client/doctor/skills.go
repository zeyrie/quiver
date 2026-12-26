package doctor

import (
	"path/filepath"
	"sort"
	"strings"

	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/paths"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// SkillReport is the skill directories as doctor sees them.
type SkillReport struct {
	Duplicates []Duplicate  // per tool
	Local      []LocalSkill // unmanaged, by ID
}

// Duplicate is a skill ID a tool reads from more than one place. For OpenCode only copies with different
// content count (identical copies are fine); DifferentContent says so.
type Duplicate struct {
	Tool             string
	ID               string
	Paths            []string // tilde paths
	DifferentContent bool
}

// LocalSkill is a skill ID found in the tools' skill directories that quiver doesn't manage.
type LocalSkill struct {
	ID     string
	Paths  []string // tilde paths
	Origin string   // copy | installer | local | checkout
}

// Local skill origins.
const (
	OriginCopy      = "copy"      // a real directory in a tool's skill directory
	OriginInstaller = "installer" // a link into another tool's or app's own directory
	OriginLocal     = "local"     // a link elsewhere (the user's own checkout, say)
	OriginCheckout  = "checkout"  // a directory with a .git directory
)

// skillEntry is one skill copy doctor looks at: a path and its content identity.
type skillEntry struct {
	id       string
	tool     string // the directory's tool (agents, claude-code, opencode, codex)
	path     string // the path as found (tilde for display)
	realPath string // path with symlinks resolved
	identity string // tree hash, or "path:" + realPath when it can't be read
}

// Skills scans the skill directories once (importer.ScanSkills) and reports, per tool that installed[tool]
// says is detected: Codex duplicates (an ID in both ~/.agents/skills and ~/.codex/skills), OpenCode duplicates
// with different content (an ID in two or more of ~/.agents/skills, ~/.claude/skills and its own skills/ at
// different real paths, with ≥ 2 distinct content identities), and every unmanaged skill ID with where it is
// and its origin.
func Skills(tp targetkit.Paths, own paths.Paths, installed map[string]bool) (*SkillReport, error) {
	scan, err := importer.ScanSkills(tp, own)
	if err != nil {
		return nil, err
	}
	home := tp.Home
	dirTool := map[string]string{}
	for _, d := range importer.SkillDirs(tp) {
		dirTool[filepath.Clean(d.Path)] = d.Tool
	}
	out := &SkillReport{Duplicates: []Duplicate{}, Local: []LocalSkill{}}

	// Every skill copy: the valid-ID ones matter for duplicate checks. A copy's tool is the tool of the
	// directory it was found in (importer.SkillDirs).
	var entries []skillEntry
	add := func(id, dir, path string) {
		if !manifest.ValidSkillID(id) {
			return
		}
		resolved := path
		if r, err := filepath.EvalSymlinks(path); err == nil {
			resolved = r
		}
		idn := "path:" + resolved
		if h, reason := importer.SkillTree(resolved); reason == "" {
			idn = h.Prefixed()
		}
		entries = append(entries, skillEntry{id: id, tool: dirTool[filepath.Clean(dir)], path: Tilde(home, path), realPath: resolved, identity: idn})
	}
	for _, g := range scan.Groups {
		for _, v := range g.Variants {
			for _, c := range v.Copies {
				if !manifest.ValidSkillID(g.ID) {
					continue
				}
				resolved := c.Path
				if r, err := filepath.EvalSymlinks(c.Path); err == nil {
					resolved = r
				}
				entries = append(entries, skillEntry{id: g.ID, tool: c.Dir.Tool, path: Tilde(home, c.Path), realPath: resolved, identity: v.Tree.Prefixed()})
			}
		}
	}
	for _, p := range scan.Managed {
		add(filepath.Base(p), filepath.Dir(p), p)
	}
	for _, e := range scan.External {
		add(e.ID, filepath.Dir(e.Path), e.Path)
	}
	for _, l := range scan.Local {
		add(l.ID, filepath.Dir(l.Path), l.Path)
	}

	byToolID := map[string]map[string][]skillEntry{}
	for _, e := range entries {
		m := byToolID[e.tool]
		if m == nil {
			m = map[string][]skillEntry{}
			byToolID[e.tool] = m
		}
		m[e.id] = append(m[e.id], e)
	}
	// A tool reads the skill directories of several targets: Codex reads agents' and its own, OpenCode reads
	// agents', claude-code's and its own. Viewed per tool (readsByTool), each of those directories' entries
	// count for it; byToolID stays the untouched per-directory map.
	readBy := map[string][]string{
		manifest.TargetCodex:    {manifest.TargetAgents, manifest.TargetCodex},
		manifest.TargetOpenCode: {manifest.TargetAgents, manifest.TargetClaudeCode, manifest.TargetOpenCode},
	}
	readsByTool := map[string]map[string][]skillEntry{}
	for tool, from := range readBy {
		if !installed[tool] {
			continue
		}
		m := map[string][]skillEntry{}
		for _, src := range from {
			for id, list := range byToolID[src] {
				m[id] = append(m[id], list...)
			}
		}
		readsByTool[tool] = m
	}

	// Codex reads ~/.agents/skills and its legacy ~/.codex/skills: an ID present in both is listed twice.
	if installed[manifest.TargetCodex] {
		for id, list := range readsByTool[manifest.TargetCodex] {
			byTool := map[string]bool{}
			for _, e := range list {
				byTool[e.tool] = true
			}
			if byTool[manifest.TargetAgents] && byTool[manifest.TargetCodex] {
				paths := []string{}
				for _, e := range list {
					paths = append(paths, e.path)
				}
				out.Duplicates = append(out.Duplicates, Duplicate{Tool: manifest.TargetCodex, ID: id, Paths: sortedUnique(paths)})
			}
		}
	}
	// OpenCode reads ~/.agents/skills, ~/.claude/skills and its own skills/ directory. Different real paths with
	// different content: it uses only one.
	if installed[manifest.TargetOpenCode] {
		for id, list := range readsByTool[manifest.TargetOpenCode] {
			type copyAt struct {
				path, identity string
			}
			var copies []copyAt
			seenReal := map[string]bool{}
			for _, e := range list {
				if seenReal[e.realPath] {
					continue
				}
				seenReal[e.realPath] = true
				copies = append(copies, copyAt{path: e.path, identity: e.identity})
			}
			if len(copies) < 2 {
				continue
			}
			ids := map[string]bool{}
			var paths []string
			for _, c := range copies {
				ids[c.identity] = true
				paths = append(paths, c.path)
			}
			if len(ids) >= 2 {
				out.Duplicates = append(out.Duplicates, Duplicate{Tool: manifest.TargetOpenCode, ID: id, Paths: sortedUnique(paths), DifferentContent: true})
			}
		}
	}
	sort.SliceStable(out.Duplicates, func(i, j int) bool {
		if out.Duplicates[i].Tool != out.Duplicates[j].Tool {
			return out.Duplicates[i].Tool < out.Duplicates[j].Tool
		}
		return out.Duplicates[i].ID < out.Duplicates[j].ID
	})

	// Unmanaged skills, by ID, with where they are and where they came from.
	type localAcc struct {
		paths  map[string]bool
		origin string
	}
	locals := map[string]*localAcc{}
	note := func(id, path, origin string) {
		if !manifest.ValidSkillID(id) {
			return
		}
		acc := locals[id]
		if acc == nil {
			acc = &localAcc{paths: map[string]bool{}}
			locals[id] = acc
		}
		acc.paths[Tilde(home, path)] = true
		// checkout beats copy, and a link's own origin stays.
		if origin == OriginCheckout || acc.origin == "" {
			acc.origin = origin
		}
	}
	for _, g := range scan.Groups {
		for _, v := range g.Variants {
			for _, c := range v.Copies {
				note(g.ID, c.Path, OriginCopy)
			}
		}
	}
	for _, e := range scan.External {
		note(e.ID, e.Path, e.Origin)
	}
	for _, l := range scan.Local {
		note(l.ID, l.Path, OriginCheckout)
	}
	ids := make([]string, 0, len(locals))
	for id := range locals {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		acc := locals[id]
		paths := make([]string, 0, len(acc.paths))
		for p := range acc.paths {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		out.Local = append(out.Local, LocalSkill{ID: id, Paths: paths, Origin: acc.origin})
	}
	return out, nil
}

func sortedUnique(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// LocalSkillIDs returns the unmanaged skill IDs (valid, sorted, unique) for the machine report's local_skills.
// Sync uses the same function so a sync after a doctor doesn't replace them with an empty list.
func LocalSkillIDs(s *importer.SkillScan) []string {
	seen := map[string]bool{}
	add := func(id string) {
		if manifest.ValidSkillID(id) {
			seen[id] = true
		}
	}
	for _, g := range s.Groups {
		add(g.ID)
	}
	for _, e := range s.External {
		add(e.ID)
	}
	for _, l := range s.Local {
		add(l.ID)
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// DuplicateSkillsCheck builds the duplicate_skills check. Its summary names each tool: Codex reads exactly two
// skill directories, so a duplicate there is listed twice; OpenCode reads up to three and reports only copies
// with different content.
func DuplicateSkillsCheck(home string, dups []Duplicate) Check {
	c := newCheck(CheckDuplicateSkills, "no skill ID is read twice")
	codex, opencode := 0, 0
	for _, d := range dups {
		a, b := "", ""
		if len(d.Paths) > 0 {
			a = d.Paths[0]
		}
		if len(d.Paths) > 1 {
			b = d.Paths[1]
		}
		switch d.Tool {
		case manifest.TargetCodex:
			codex++
			c.add(Finding{Status: StatusProblem, Kind: KindDuplicateID, Target: manifest.TargetCodex,
				Message: "Codex lists skill " + d.ID + " twice: " + a + " and " + b,
				Fix:     "remove one copy, e.g. rm -r " + shellPath(codexSkillCopy(home, d))})
		default:
			opencode++
			c.add(Finding{Status: StatusProblem, Kind: KindDifferentContent, Target: d.Tool,
				Message: "OpenCode reads skill " + d.ID + " from " + joinAnd(d.Paths) + " with different content and uses only one",
				Fix:     "keep one copy: remove or rename the others (quiver import can take one into the library)"})
		}
	}
	var parts []string
	if codex > 0 {
		parts = append(parts, "Codex lists "+Plural(codex, "skill ID", "skill IDs")+" twice")
	}
	if opencode > 0 {
		parts = append(parts, "OpenCode sees "+Plural(opencode, "skill ID", "skill IDs")+" more than once, with different content")
	}
	if len(parts) > 0 {
		c.Summary = strings.Join(parts, "; ")
	}
	return c
}

// codexSkillCopy returns the ~/.codex/skills copy of a duplicate skill if it is one of the paths (the one to
// suggest removing: the legacy directory), else the last path.
func codexSkillCopy(home string, d Duplicate) string {
	dir := Tilde(home, filepath.Join(home, ".codex", "skills"))
	for _, p := range d.Paths {
		if rest, ok := strings.CutPrefix(p, dir+"/"); ok && !strings.Contains(rest, "/") {
			return p
		}
	}
	if len(d.Paths) > 0 {
		return d.Paths[len(d.Paths)-1]
	}
	return ""
}

// Unmanaged skill origin messages, for origins that are left alone (a copy is "a copy" and gets the import
// fix). Kept here so the finding text has one source.
const (
	originInstallerNote = "linked from another tool's directory; managed by another tool; left alone"
	originLocalNote     = "linked from outside the tools' skill directories; your own copy; left alone"
	originCheckoutNote  = "your own checkout, with a .git directory; left alone"
)

// unmanagedLeaveNote is what a finding for an unmanaged skill that import leaves alone says: why it is left
// alone. "" for a copy (import can take it) and for an unknown origin.
func unmanagedLeaveNote(origin string) string {
	switch origin {
	case OriginInstaller:
		return originInstallerNote
	case OriginLocal:
		return originLocalNote
	case OriginCheckout:
		return originCheckoutNote
	}
	return ""
}

// UnmanagedSkillsCheck builds the unmanaged_skills check (info: never a problem; only copies get the quiver
// import fix; links from another tool's directory, links from elsewhere and .git checkouts are left alone).
func UnmanagedSkillsCheck(local []LocalSkill) Check {
	c := newCheck(CheckUnmanagedSkills, "no unmanaged skills found")
	importable, leftAlone := 0, 0
	for _, l := range local {
		f := Finding{Status: StatusInfo, Kind: KindLocalSkill}
		msg := joinAnd(l.Paths)
		if l.Origin == OriginCopy {
			importable++
			f.Message, f.Fix = msg+" (a copy)", "quiver import"
		} else {
			leftAlone++
			if note := unmanagedLeaveNote(l.Origin); note != "" {
				msg += " (" + note + ")"
			}
			f.Message = msg
		}
		c.add(f)
	}
	var parts []string
	if importable > 0 {
		parts = append(parts, Plural(importable, "unmanaged skill quiver import can take", "unmanaged skills quiver import can take"))
	}
	if leftAlone > 0 {
		parts = append(parts, Plural(leftAlone, "unmanaged skill left alone (another tool's or your own)", "unmanaged skills left alone (another tool's or your own)"))
	}
	if len(parts) > 0 {
		c.Summary = strings.Join(parts, "; ")
	}
	return c
}

// joinAnd joins paths as "a, b and c" / "a and b".
func joinAnd(parts []string) string {
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// shellPath quotes a tilde path with single quotes when it contains spaces or shell characters.
func shellPath(p string) string {
	if p != "" && !strings.ContainsAny(p, " \t'\"\\$`!&|;()<>*?[]{}") {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}
