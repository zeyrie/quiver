package importer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/content"
)

// The switch-over (docs/05, "Import"): after the upload, `quiver sync` replaces what import took over with
// quiver's managed files. Only those paths: the sync may adopt (back up and replace) the imported skill copies
// in the directories quiver links into, and it retires (backs up and removes) the imported instructions files
// and the skill copies in directories quiver doesn't link into. Nothing else that sync would adopt is replaced
// without the usual confirmation.

// Takeover is what import took over on this machine. It's saved in the journal until a sync has switched over.
type Takeover struct {
	Profile string        `json:"profile"`
	Adopt   []string      `json:"adopt"`  // paths sync may replace with quiver's links
	Retire  []RetireEntry `json:"retire"` // paths removed (after a backup) before sync
}

// RetireEntry is one path to retire, with what it held when it was imported.
type RetireEntry struct {
	Target string `json:"target"`
	Path   string `json:"path"`
	Kind   string `json:"kind"` // file, skill or link
	Hash   string `json:"hash"` // file: sha256 of the bytes; skill: its tree hash; link: where it points
	Label  string `json:"label"`
	// ReplacedBy is the target whose managed files replace it (apply.Retirement.ReplacedBy).
	ReplacedBy string `json:"replaced_by"`
	// Block: quiver keeps a managed block in this file (Codex's AGENTS.md), so a sync between the import and the
	// switch-over may have added one; the unchanged check ignores it.
	Block bool `json:"block,omitempty"`
}

// Takeover lists the paths import took over: every copy of the skills that ended up in the profile, and every
// instructions file whose content became fragments.
func (p *Plan) Takeover(profile string, up *Uploaded) *Takeover {
	t := &Takeover{Profile: profile, Adopt: []string{}, Retire: []RetireEntry{}}
	included := map[string]bool{}
	for _, r := range up.Skills {
		if r.Included() {
			included[r.ID] = true
		}
	}
	for _, g := range p.Skills.Groups {
		if !included[g.ID] {
			continue
		}
		for _, v := range g.Variants {
			for _, c := range v.Copies {
				if c.Dir.Linked {
					t.Adopt = append(t.Adopt, c.Path)
					continue
				}
				e := RetireEntry{Target: c.Dir.Tool, Path: c.Path, Kind: "skill", Hash: v.Tree.Prefixed(), Label: "skill " + g.ID,
					ReplacedBy: manifest.TargetAgents} // OpenCode and Codex read the skills quiver links into ~/.agents/skills
				if c.Link != "" {
					e.Kind, e.Hash = "link", c.Link
				}
				t.Retire = append(t.Retire, e)
			}
		}
	}
	if len(up.Fragments) > 0 {
		for _, f := range p.Instructions {
			if f.Retire {
				t.Retire = append(t.Retire, RetireEntry{Target: f.Tool, Path: f.Path, Kind: "file", Hash: f.Hash(), Label: "instructions",
					ReplacedBy: f.Tool, Block: f.Tool == manifest.TargetCodex})
			}
		}
	}
	return t
}

// AdoptOnly is the apply option that confirms only the adopted paths.
func (t *Takeover) AdoptOnly() func(string) bool {
	set := map[string]bool{}
	for _, p := range t.Adopt {
		set[filepath.Clean(p)] = true
	}
	return func(p string) bool { return set[filepath.Clean(p)] }
}

// Retirements turns the entries into the engine's retirements, each checking the path still holds what was
// imported.
func (t *Takeover) Retirements() []apply.Retirement {
	out := make([]apply.Retirement, 0, len(t.Retire))
	for _, e := range t.Retire {
		out = append(out, apply.Retirement{Target: e.Target, Path: e.Path, Label: e.Label, ReplacedBy: e.ReplacedBy, Unchanged: e.unchanged})
	}
	return out
}

func (e RetireEntry) unchanged() (bool, error) {
	switch e.Kind {
	case "file":
		b, err := os.ReadFile(e.Path) // #nosec G304 -- the instructions file import took over
		if err != nil {
			return false, err
		}
		if e.Block {
			b = withoutBlockLines(b)
			// Appending the block adds a final newline to a file without one.
			return hashOf(b) == e.Hash || hashOf(bytes.TrimSuffix(b, []byte("\n"))) == e.Hash, nil
		}
		return hashOf(b) == e.Hash, nil
	case "link":
		target, err := filepath.EvalSymlinks(e.Path)
		if err != nil {
			return false, nil //nolint:nilerr // a broken link isn't what was imported
		}
		return target == e.Hash, nil
	case "skill":
		var ignored []string
		files, _, reason := readSkill(e.Path, &ignored)
		if reason != "" {
			return false, nil
		}
		tree, err := content.BuildTree(files)
		if err != nil {
			return false, nil //nolint:nilerr // content that can't be stored isn't what was imported
		}
		h, err := tree.Hash()
		if err != nil {
			return false, err
		}
		return h.Prefixed() == e.Hash, nil
	}
	return false, fmt.Errorf("unknown kind %q", e.Kind)
}

// Journal is import.json in quiver's state directory: the profiles import created (so a re-run reuses them) and
// the takeover a sync hasn't switched over yet.
type Journal struct {
	Version         int       `json:"version"`
	ProfilesCreated []string  `json:"profiles_created,omitempty"`
	Pending         *Takeover `json:"pending,omitempty"`
}

// JournalFile is the journal's name in the state directory.
const JournalFile = "import.json"

// LoadJournal reads the journal; a missing file is an empty journal.
func LoadJournal(stateDir string) (*Journal, error) {
	data, err := os.ReadFile(filepath.Join(stateDir, JournalFile)) // #nosec G304 -- quiver's own file
	if errors.Is(err, fs.ErrNotExist) {
		return &Journal{Version: 1}, nil
	}
	if err != nil {
		return nil, err
	}
	var j Journal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, fmt.Errorf("%s is damaged (%w); move it aside to start over", JournalFile, err)
	}
	if j.Version > 1 {
		return nil, fmt.Errorf("%s was written by a newer quiver; update the CLI", JournalFile)
	}
	j.Version = 1
	return &j, nil
}

// Save writes the journal atomically (600).
func (j *Journal) Save(stateDir string) error {
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(filepath.Join(stateDir, JournalFile), append(data, '\n'), 0o600, true)
}

// withoutBlockLines is b without quiver's managed block: the lines from its begin marker through its end marker.
func withoutBlockLines(b []byte) []byte {
	var out []byte
	in := false
	for len(b) > 0 {
		line := b
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			line = b[:i+1]
		}
		b = b[len(line):]
		trimmed := string(bytes.TrimSpace(line))
		switch {
		case !in && trimmed == targetkit.CodexBlockBegin:
			in = true
		case in && trimmed == targetkit.CodexBlockEnd:
			in = false
		case !in:
			out = append(out, line...)
		}
	}
	return out
}
