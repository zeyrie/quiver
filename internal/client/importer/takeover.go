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

// RetiresClaudeMD reports whether the takeover retires Claude Code's instructions file.
func (t *Takeover) RetiresClaudeMD() bool {
	for _, e := range t.Retire {
		if e.Kind == "file" && e.Target == manifest.TargetClaudeCode {
			return true
		}
	}
	return false
}

// AdoptOnly is the apply option that confirms only the adopted paths.
func (t *Takeover) AdoptOnly() func(string) bool {
	set := map[string]bool{}
	for _, p := range t.Adopt {
		set[filepath.Clean(p)] = true
	}
	return func(p string) bool { return set[filepath.Clean(p)] }
}

// Retirements turns the entries into the engine's retirements. Each checks that the path still holds what was
// imported and, for an instructions file, that quiver's rendering for its tool (render, from the manifest being
// applied) is the same text: the header line, a blank line, then exactly the file (a final newline added if it
// had none). Otherwise the file stays, since removing it would change what the tool reads. Codex's AGENTS.md
// keeps quiver's block. preserve (optional) keeps each original before it goes (the restore record): src is the
// path renamed aside; original, for Codex's AGENTS.md, is the file as imported (without the block quiver added
// since), nil otherwise.
func (t *Takeover) Retirements(render func(target string) ([]byte, error), preserve func(e RetireEntry, src string, original []byte) error) []apply.Retirement {
	out := make([]apply.Retirement, 0, len(t.Retire))
	for _, e := range t.Retire {
		r := apply.Retirement{Target: e.Target, Path: e.Path, Label: e.Label, ReplacedBy: e.ReplacedBy}
		r.Verify = func(src string) (bool, string, error) {
			same, original, err := e.unchangedAt(src)
			if err != nil || !same {
				return false, "changed since it was imported; left in place", err
			}
			if e.Kind != "file" {
				return true, "", nil
			}
			if render == nil {
				return false, "", errors.New("no rendering to compare it with")
			}
			rendered, err := render(e.ReplacedBy)
			if err != nil {
				return false, "", err
			}
			if !bytes.Equal(RenderedBody(rendered), Rendered(original)) {
				return false, fmt.Sprintf("quiver's instructions for %s aren't exactly this file's text; left in place", e.ReplacedBy), nil
			}
			return true, "", nil
		}
		if e.Block {
			r.Leave = func(src string) ([]byte, error) {
				b, err := os.ReadFile(src) // #nosec G304 -- the renamed instructions file
				if err != nil {
					return nil, err
				}
				return blockLines(b), nil
			}
			r.Finished = func(path string) (bool, error) {
				b, err := os.ReadFile(path) // #nosec G304 -- the instructions file import took over
				if err != nil {
					return false, err
				}
				return len(b) > 0 && bytes.Equal(b, blockLines(b)), nil
			}
		}
		if preserve != nil {
			r.Preserve = func(src string) error {
				var original []byte
				if e.Block {
					same, b, err := e.unchangedAt(src)
					if err != nil {
						return err
					}
					if !same {
						return errors.New("changed while it was being retired")
					}
					original = b
				}
				return preserve(e, src, original)
			}
		}
		out = append(out, r)
	}
	return out
}

// RenderedBody is what a rendering of instructions holds below its header line and the blank line after it.
func RenderedBody(rendered []byte) []byte {
	i := bytes.IndexByte(rendered, '\n')
	if i < 0 {
		return nil
	}
	return bytes.TrimPrefix(rendered[i+1:], []byte("\n"))
}

func (e RetireEntry) unchanged() (bool, error) {
	ok, _, err := e.unchangedAt(e.Path)
	return ok, err
}

// unchangedAt checks that path (the entry's path, or where the switch-over renamed it) holds what was imported.
// For a file, original is its content as imported (without a quiver block added since).
func (e RetireEntry) unchangedAt(path string) (ok bool, original []byte, err error) {
	switch e.Kind {
	case "file":
		b, err := os.ReadFile(path) // #nosec G304 -- the instructions file import took over
		if err != nil {
			return false, nil, err
		}
		if e.Block {
			b = withoutBlockLines(b)
			if hashOf(b) == e.Hash {
				return true, b, nil
			}
			// Appending the block adds a final newline to a file without one.
			b = bytes.TrimSuffix(b, []byte("\n"))
		}
		return hashOf(b) == e.Hash, b, nil
	case "link":
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			return false, nil, nil //nolint:nilerr // a broken link isn't what was imported
		}
		return target == e.Hash, nil, nil
	case "skill":
		var ignored []string
		files, _, reason := readSkill(path, &ignored)
		if reason != "" {
			return false, nil, nil
		}
		tree, err := content.BuildTree(files)
		if err != nil {
			return false, nil, nil //nolint:nilerr // content that can't be stored isn't what was imported
		}
		h, err := tree.Hash()
		if err != nil {
			return false, nil, err
		}
		return h.Prefixed() == e.Hash, nil, nil
	}
	return false, nil, fmt.Errorf("unknown kind %q", e.Kind)
}

// Journal is import.json in quiver's state directory: the profiles import created and the fragments it put in
// them (so a re-run reuses and replaces them), and the takeover a sync hasn't switched over yet. It belongs to one
// enrollment (Binding): read for another server, account or machine, it's ignored and starts over, so a profile
// with the same name in another account is never taken for import's own.
type Journal struct {
	Version int `json:"version"`
	Binding
	Profiles []CreatedProfile `json:"profiles,omitempty"`
	// Fragments are, per profile ID, the instruction fragments import put in that profile.
	Fragments map[string][]string `json:"fragments,omitempty"`
	Pending   *Takeover           `json:"pending,omitempty"`
	// Kept are retirements a switch-over left in place (their path changed since the import, or quiver's
	// rendering differs): doctor warns about them until their path is gone, and a re-import takes them over
	// again.
	Kept []RetireEntry `json:"kept,omitempty"`
}

// Binding is the enrollment a journal belongs to.
type Binding struct {
	Server    string `json:"server,omitempty"`
	Account   string `json:"account,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
}

// CreatedProfile is a profile import created: its slug and the server's ID for it.
type CreatedProfile struct {
	Slug string `json:"slug"`
	ID   string `json:"id"`
}

// PutKept records a retirement left in place, replacing an entry for the same (cleaned) path.
func (j *Journal) PutKept(e RetireEntry) {
	e.Path = filepath.Clean(e.Path)
	for i := range j.Kept {
		if filepath.Clean(j.Kept[i].Path) == e.Path {
			j.Kept[i] = e
			return
		}
	}
	j.Kept = append(j.Kept, e)
}

// DropKept removes the kept retirements for these paths (a re-import takes them over again).
func (j *Journal) DropKept(paths []string) {
	if len(j.Kept) == 0 || len(paths) == 0 {
		return
	}
	drop := map[string]bool{}
	for _, p := range paths {
		drop[filepath.Clean(p)] = true
	}
	left := j.Kept[:0]
	for _, e := range j.Kept {
		if !drop[filepath.Clean(e.Path)] {
			left = append(left, e)
		}
	}
	if len(left) == 0 {
		j.Kept = nil
		return
	}
	j.Kept = left
}

// Created returns the ID of the profile import created under slug, if it did.
func (j *Journal) Created(slug string) (string, bool) {
	for _, p := range j.Profiles {
		if p.Slug == slug {
			return p.ID, true
		}
	}
	return "", false
}

func (j *Journal) empty() bool {
	return len(j.Profiles) == 0 && len(j.Fragments) == 0 && j.Pending == nil && len(j.Kept) == 0
}

// JournalFile is the journal's name in the state directory.
const JournalFile = "import.json"

// LoadJournal reads the journal for the enrollment b. A missing file, or one written for another enrollment
// (cleared is true then), is an empty journal for b; the caller saves it to clear the old one.
func LoadJournal(stateDir string, b Binding) (j *Journal, cleared bool, err error) {
	data, err := os.ReadFile(filepath.Join(stateDir, JournalFile)) // #nosec G304 -- quiver's own file
	if errors.Is(err, fs.ErrNotExist) {
		return &Journal{Version: 1, Binding: b}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var got Journal
	if err := json.Unmarshal(data, &got); err != nil {
		// Quiver's own journal: encoding/json's error quotes at most one character.
		return nil, false, fmt.Errorf("%s is damaged (%w); move it aside to start over", JournalFile, err)
	}
	if got.Version > 1 {
		return nil, false, fmt.Errorf("%s was written by a newer quiver; update the CLI", JournalFile)
	}
	if got.Binding != b {
		return &Journal{Version: 1, Binding: b}, !got.empty(), nil
	}
	got.Version = 1
	return &got, false, nil
}

// RemoveJournal deletes the journal (unenroll, and a revoked machine's wipe). The restore record stays.
func RemoveJournal(stateDir string) error {
	err := fsx.Remove(filepath.Join(stateDir, JournalFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Save writes the journal atomically (600).
func (j *Journal) Save(stateDir string) error {
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(filepath.Join(stateDir, JournalFile), append(data, '\n'), 0o600, true)
}

// blockLines is quiver's managed block in b: the lines from its begin marker through its end marker.
func blockLines(b []byte) []byte {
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
			out = append(out, line...)
		case in:
			out = append(out, line...)
			in = trimmed != targetkit.CodexBlockEnd
		}
	}
	if len(out) > 0 && !bytes.HasSuffix(out, []byte("\n")) {
		out = append(out, '\n')
	}
	return out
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
