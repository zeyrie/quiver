package apply

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/zeyrie/quiver/internal/client/fsx"
)

// ActionRetire is a file or directory that `quiver import` took over, backed up and removed during the
// switch-over to quiver's managed files (docs/05, "Import"): an instructions file whose content now lives in
// fragments, or a skill copy in a directory quiver doesn't link into.
const ActionRetire Action = "retire"

// Retirement is one path import took over.
type Retirement struct {
	Target string // whose path it is (decides the roots it must be under)
	Path   string
	Label  string
	// ReplacedBy is the target whose files take its place (the instructions file's own tool; the agents target
	// for skill copies in directories quiver doesn't link into). The path is retired only when the last Plan
	// planned that target, so a tool never loses its instructions or skills without quiver's replacing them.
	ReplacedBy string
	// Unchanged re-checks, just before removing, that the path still holds what was imported. Anything else
	// (an edit since the import) is left in place and reported.
	Unchanged func() (bool, error)
}

// Retire backs up and removes each retirement's path, after checking it's still under its target's roots and
// unchanged since the import. It needs the target roots from a Plan made with this engine. The backups go to the
// same backup directory as the next Apply's. Failures are per item; the returned error is for a cancelled context.
func (e *Engine) Retire(ctx context.Context, rs []Retirement) ([]Outcome, error) {
	if e.retired == nil {
		e.retired = &backupSet{e: e}
	}
	bs := e.retired
	var out []Outcome
	for _, r := range rs {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		path := filepath.Clean(r.Path)
		c := Change{Action: ActionRetire, Target: r.Target, Item: Item{Path: path, Label: r.Label}}
		fail := func(err error) {
			out = append(out, Outcome{Change: c, Err: fmt.Errorf("%s: %w", c.Item.Describe(e.Paths.Home), err)})
		}
		roots, ok := e.roots[r.Target]
		if !ok {
			fail(fmt.Errorf("no target %q to retire it for", r.Target))
			continue
		}
		if err := checkSafe(path, roots); err != nil {
			fail(err)
			continue
		}
		if r.ReplacedBy != "" && !e.enabled[r.ReplacedBy] {
			out = append(out, Outcome{Change: c, Note: fmt.Sprintf("left in place: quiver doesn't sync %s on this machine, so nothing would replace it", r.ReplacedBy)})
			continue
		}
		fi, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			out = append(out, Outcome{Change: c, Done: true, Note: "already gone"})
			continue
		}
		if err != nil {
			fail(err)
			continue
		}
		c.Item.Kind = KindFile
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			c.Item.Kind = KindSymlink
		case fi.IsDir():
			c.Item.Kind = KindDir
		}
		if r.Unchanged != nil {
			same, err := r.Unchanged()
			if err != nil {
				fail(err)
				continue
			}
			if !same {
				out = append(out, Outcome{Change: c, Note: "changed since it was imported; left in place (run quiver import again)"})
				continue
			}
		}
		if err := bs.save(path, ActionRetire, r.Target); err != nil {
			fail(err)
			continue
		}
		if err := fsx.RemoveAll(path); err != nil {
			fail(err)
			continue
		}
		out = append(out, Outcome{Change: c, Done: true})
	}
	return out, nil
}
