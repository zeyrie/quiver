package apply

import (
	"context"
	"crypto/rand"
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
	// Verify checks, on the path renamed aside to src, that it still holds what was imported and that quiver's
	// replacement gives the tool the same content. When it doesn't (reason says why), the path is renamed back
	// and left in place. Required.
	Verify func(src string) (ok bool, reason string, err error)
	// Leave, when set, is what stays at the path afterwards, made from src (Codex's AGENTS.md keeps quiver's
	// managed block). Without it the path is removed.
	Leave func(src string) ([]byte, error)
	// Preserve, when set, keeps src somewhere lasting (the restore record) after it was verified and backed up,
	// before it goes. If it fails, the path is renamed back.
	Preserve func(src string) error
}

// Retire backs up and removes each retirement's path, after checking it's still under its target's roots. To
// close the gap between checking and removing, the path is first renamed aside in its own directory, and
// everything after (Verify, the backup, Preserve) works on that renamed copy, which nothing else is using any
// more; anything wrong puts it back. It needs the target roots from a Plan made with this engine. The backups go
// to the same backup directory as the next Apply's. Failures are per item; the returned error is for a cancelled
// context.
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
		out = append(out, e.retire(bs, r))
	}
	return out, nil
}

func (e *Engine) retire(bs *backupSet, r Retirement) Outcome {
	path := filepath.Clean(r.Path)
	c := Change{Action: ActionRetire, Target: r.Target, Item: Item{Path: path, Label: r.Label}}
	fail := func(err error) Outcome {
		return Outcome{Change: c, Err: fmt.Errorf("%s: %w", c.Item.Describe(e.Paths.Home), err)}
	}
	roots, ok := e.roots[r.Target]
	if !ok {
		return fail(fmt.Errorf("no target %q to retire it for", r.Target))
	}
	if err := checkSafe(path, roots); err != nil {
		return fail(err)
	}
	if r.ReplacedBy != "" && !e.enabled[r.ReplacedBy] {
		return Outcome{Change: c, Note: fmt.Sprintf("left in place: quiver doesn't sync %s on this machine, so nothing would replace it", r.ReplacedBy)}
	}
	if r.Verify == nil {
		return fail(errors.New("nothing to check it against"))
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Outcome{Change: c, Done: true, Note: "already gone"}
	}
	if err != nil {
		return fail(err)
	}
	c.Item.Kind = KindFile
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		c.Item.Kind = KindSymlink
	case fi.IsDir():
		c.Item.Kind = KindDir
	}

	aside := filepath.Join(filepath.Dir(path), fmt.Sprintf(".%s.quiver-retire-%s", filepath.Base(path), rand.Text()[:12]))
	if err := os.Rename(path, aside); err != nil {
		return fail(err)
	}
	// putBack returns the renamed copy to its place, unless something new appeared there meanwhile.
	putBack := func() error {
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("something new appeared at the path meanwhile; the original is at %s", Tilde(e.Paths.Home, aside))
		}
		return os.Rename(aside, path)
	}
	failBack := func(err error) Outcome {
		if perr := putBack(); perr != nil {
			err = fmt.Errorf("%w (%w)", err, perr)
		}
		return fail(err)
	}

	same, reason, err := r.Verify(aside)
	if err != nil {
		return failBack(err)
	}
	if !same {
		if err := putBack(); err != nil {
			return fail(err)
		}
		return Outcome{Change: c, Note: reason}
	}
	if err := bs.saveAs(aside, path, ActionRetire, r.Target); err != nil {
		return failBack(err)
	}
	if r.Preserve != nil {
		if err := r.Preserve(aside); err != nil {
			return failBack(err)
		}
	}
	if r.Leave != nil {
		left, err := r.Leave(aside)
		if err != nil {
			return failBack(err)
		}
		if err := fsx.WriteFileAtomic(path, left, fi.Mode().Perm(), true); err != nil {
			return failBack(err)
		}
	}
	if err := fsx.RemoveAll(aside); err != nil {
		return fail(fmt.Errorf("retired, but the renamed original %s couldn't be removed: %w", Tilde(e.Paths.Home, aside), err))
	}
	return Outcome{Change: c, Done: true}
}
