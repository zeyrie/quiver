package doctor

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// Leftover is a copy an interrupted retire left renamed aside (.<name>.quiver-retire-<suffix>).
type Leftover struct {
	Path         string // the aside
	Original     string // dir/<name>, where the original was
	OriginalFree bool   // nothing is at Original now
}

// LeftoverDirs are the directories where import retires: Claude Code's, OpenCode's and Codex's config
// directories and the OpenCode and Codex skill directories. Machine adds the parent directory of every pending
// retire entry (see AddLeftoverParents).
func LeftoverDirs(tp targetkit.Paths) []string {
	dirs := []string{tp.ClaudeDir(), tp.OpenCodeConfigDir(), tp.CodexDir()}
	for _, d := range importer.SkillDirs(tp) {
		if d.Tool == manifest.TargetOpenCode || d.Tool == manifest.TargetCodex {
			dirs = append(dirs, d.Path)
		}
	}
	return dedupeDirs(dirs)
}

// AddLeftoverParents adds the parent directory of every path in pending (a journal's pending retire entries).
func AddLeftoverParents(dirs []string, pending []importer.RetireEntry) []string {
	for _, e := range pending {
		if e.Path != "" {
			dirs = append(dirs, filepath.Dir(filepath.Clean(e.Path)))
		}
	}
	return dedupeDirs(dirs)
}

func dedupeDirs(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, d := range in {
		d = filepath.Clean(d)
		if d != "" && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// Leftovers scans dirs for copies an interrupted retire left renamed aside (apply.RetireLeftover). Missing
// directories are skipped. Output is sorted by path.
func Leftovers(dirs []string) ([]Leftover, error) {
	var out []Leftover
	for _, dir := range dedupeDirs(dirs) {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			base, ok := apply.RetireLeftover(e.Name())
			if !ok {
				continue
			}
			original := filepath.Join(dir, base)
			_, lerr := os.Lstat(original)
			out = append(out, Leftover{Path: filepath.Join(dir, e.Name()), Original: original, OriginalFree: errors.Is(lerr, fs.ErrNotExist)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}
