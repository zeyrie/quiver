package importer

import (
	"fmt"
	"strings"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/paths"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/content"
)

// Plan is what import found on this machine and would upload. It's built from the disk alone; what the library
// already holds is added once the upload has access to it (Library).
type Plan struct {
	Home               string
	Skills             *SkillScan
	Instructions       []InstructionFile
	InstructionSkipped []Skipped
	Fragments          []Fragment
	FragmentNotes      []string // e.g. a file too long to look for shared sections in
	MCP                MCPCount
}

// NewPlan scans the machine. p is where the agent tools keep their files, own is quiver's layout (its skill
// store's links count as already managed), and hasSecret is the rule that decides which MCP servers hold
// plain-text secrets (doctor.HasPlainTextSecret in the CLI; nil counts servers only).
func NewPlan(p targetkit.Paths, own paths.Paths, hasSecret SecretRule) (*Plan, error) {
	skills, err := ScanSkills(p, own)
	if err != nil {
		return nil, err
	}
	files, skipped := ScanInstructions(p)
	frags, notes := MergeFragments(files)
	return &Plan{
		Home: p.Home, Skills: skills, Instructions: files, InstructionSkipped: skipped,
		Fragments: frags, FragmentNotes: notes, MCP: ScanMCP(p, hasSecret),
	}, nil
}

// Empty reports whether there's nothing to import.
func (p *Plan) Empty() bool { return len(p.Skills.Groups) == 0 && len(p.Fragments) == 0 }

// Tilde shortens a path for display.
func (p *Plan) Tilde(path string) string { return apply.Tilde(p.Home, path) }

// LibraryTool is the name --prefer uses for the copy already in the library.
const LibraryTool = "library"

// LibrarySkill is a skill the library already has under an ID import found.
type LibrarySkill struct {
	ID       string // the skill's library ID
	Version  int
	Tree     content.Hash
	Archived bool
	SkillMD  []byte // fetched only when it differs from every local copy
}

// Candidate is one content a skill ID could get: a local variant or the library's current version.
type Candidate struct {
	Variant int // index into the group's variants; -1 for the library's version
	Label   string
	Tools   []string // the tools whose directories hold it, or "library"
	Tree    content.Hash
	SkillMD []byte
	Files   int
	Size    int64
	Paths   []string
	InLib   bool // the library's current version has this content
}

// Candidates lists the contents a skill ID could get: its local variants and, when it differs from all of them,
// the library's version. lib is nil when the library doesn't have the ID (or isn't known yet: a dry run).
func (p *Plan) Candidates(g SkillGroup, lib *LibrarySkill) []Candidate {
	var out []Candidate
	libSame := false
	for i, v := range g.Variants {
		c := Candidate{Variant: i, Tree: v.Tree, SkillMD: v.SkillMD(), Files: len(v.Files), Size: v.Size}
		seen := map[string]bool{}
		for _, cp := range v.Copies {
			c.Paths = append(c.Paths, p.Tilde(cp.Path))
			if !seen[cp.Dir.Tool] {
				seen[cp.Dir.Tool] = true
				c.Tools = append(c.Tools, cp.Dir.Tool)
			}
		}
		c.Label = c.Paths[0]
		if len(c.Paths) > 1 {
			c.Label += " (also " + strings.Join(c.Paths[1:], ", ") + ")"
		}
		if lib != nil && !lib.Archived && lib.Tree == v.Tree {
			c.InLib, libSame = true, true
			c.Tools = append(c.Tools, LibraryTool)
			c.Label += fmt.Sprintf(" (same as your library's version %d)", lib.Version)
		}
		out = append(out, c)
	}
	if lib != nil && !lib.Archived && !libSame {
		out = append(out, Candidate{Variant: -1, Label: fmt.Sprintf("your library's version %d", lib.Version),
			Tools: []string{LibraryTool}, Tree: lib.Tree, SkillMD: lib.SkillMD, InLib: true})
	}
	return out
}

// Decision is the answer for one skill ID: which candidate to keep, or skip the skill (its copies stay as they
// are and nothing is uploaded).
type Decision struct {
	Candidate int // index into Candidates
	Skip      bool
}

// Prefer picks a candidate by preference: the first entry of prefer (tool names, "library") that a candidate's
// copies are in. ok is false when none matches.
func Prefer(cands []Candidate, prefer []string) (int, bool) {
	for _, want := range prefer {
		for i, c := range cands {
			for _, t := range c.Tools {
				if t == want {
					return i, true
				}
			}
		}
	}
	return 0, false
}

// PreferValues are the values --prefer accepts.
var PreferValues = []string{"agents", "claude-code", "opencode", "codex", LibraryTool}

// ValidPrefer reports whether v is a --prefer value.
func ValidPrefer(v string) bool {
	for _, p := range PreferValues {
		if p == v {
			return true
		}
	}
	return false
}
