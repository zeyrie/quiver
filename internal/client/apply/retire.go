package apply

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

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
	// Verify checks, on src, that it still holds what was imported and that quiver's replacement gives the tool
	// the same content. It runs on the path itself before anything is touched, and again on the path renamed
	// aside, just before it goes; when it fails (reason says why), the path is left in place. Required.
	Verify func(src string) (ok bool, reason string, err error)
	// Leave, when set, is what stays at the path afterwards, made from src (Codex's AGENTS.md keeps quiver's
	// managed block). Without it the path is removed.
	Leave func(src string) ([]byte, error)
	// Preserve, when set, keeps src somewhere lasting (the restore record) after it was verified and backed up,
	// before the path is renamed aside. It must be idempotent: after a crash the next retire calls it again.
	Preserve func(src string) error
}

// Retire backs up and removes each retirement's path, after checking it's still under its target's roots. In
// this order, so that a crash at any point loses nothing: Verify on the path; a copy in the backup set and
// (Preserve) in the restore record; then the path is renamed aside in its own directory, Verify runs again on the
// renamed copy (nothing else uses it any more, which closes the gap between checking and removing), and only then
// is it removed. Anything wrong after the rename puts it back. A retirement whose path is missing first looks for
// a renamed copy an interrupted retire left (.<name>.quiver-retire-*) and finishes or undoes it. It needs the
// target roots from a Plan made with this engine. The backups go to the same backup directory as the next Apply's.
// Failures are per item; the returned error is for a cancelled context.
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

// asidePrefix is how an entry renamed aside for retiring starts: .<base>.quiver-retire-<random>.
func asidePrefix(path string) string { return "." + filepath.Base(path) + ".quiver-retire-" }

func itemKind(fi fs.FileInfo) Kind {
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		return KindSymlink
	case fi.IsDir():
		return KindDir
	}
	return KindFile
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
		return e.recoverAside(bs, r, c, path)
	}
	if err != nil {
		return fail(err)
	}
	c.Item.Kind = itemKind(fi)

	// Check it, and keep its copies, before touching it.
	same, reason, err := r.Verify(path)
	if err != nil {
		return fail(err)
	}
	if !same {
		return Outcome{Change: c, Note: reason}
	}
	if err := e.keep(bs, r, path, path); err != nil {
		return fail(err)
	}
	aside := filepath.Join(filepath.Dir(path), asidePrefix(path)+rand.Text()[:12])
	if err := os.Rename(path, aside); err != nil {
		return fail(err)
	}
	if e.AfterRetireRename != nil {
		e.AfterRetireRename(aside)
	}
	return e.finish(bs, r, c, path, aside, fi.Mode().Perm())
}

// keep backs src up as path and keeps it in the restore record.
func (e *Engine) keep(bs *backupSet, r Retirement, src, path string) error {
	if err := bs.saveAs(src, path, ActionRetire, r.Target); err != nil {
		return err
	}
	if r.Preserve != nil {
		return r.Preserve(src)
	}
	return nil
}

// finish retires path, renamed aside (already backed up and preserved): Verify once more, then Leave or remove.
func (e *Engine) finish(bs *backupSet, r Retirement, c Change, path, aside string, perm fs.FileMode) Outcome {
	fail := func(err error) Outcome {
		return Outcome{Change: c, Err: fmt.Errorf("%s: %w", c.Item.Describe(e.Paths.Home), err)}
	}
	failBack := func(err error) Outcome {
		if perr := e.putBack(bs, r, path, aside); perr != nil {
			err = fmt.Errorf("%w (%w)", err, perr)
		}
		return fail(err)
	}
	same, reason, err := r.Verify(aside)
	if err != nil {
		return failBack(err)
	}
	if !same {
		if err := e.putBack(bs, r, path, aside); err != nil {
			return fail(err)
		}
		return Outcome{Change: c, Note: reason}
	}
	if r.Leave != nil {
		left, err := r.Leave(aside)
		if err != nil {
			return failBack(err)
		}
		if err := fsx.WriteFileAtomic(path, left, perm, true); err != nil {
			return failBack(err)
		}
	}
	if err := fsx.RemoveAll(aside); err != nil {
		return fail(fmt.Errorf("retired, but the renamed original %s couldn't be removed: %w", Tilde(e.Paths.Home, aside), err))
	}
	return Outcome{Change: c, Done: true}
}

// putBack returns the renamed copy to its place. When something new appeared at the path meanwhile, the copy is
// never left lying around: it goes into the backup set under its own name and is removed (or, if that fails, the
// error says where it is).
func (e *Engine) putBack(bs *backupSet, r Retirement, path, aside string) error {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return os.Rename(aside, path)
	}
	if err := bs.saveAs(aside, aside, ActionRetire, r.Target); err != nil {
		return fmt.Errorf("something new appeared at the path meanwhile, and what was there couldn't be backed up (%w); it's at %s",
			err, Tilde(e.Paths.Home, aside))
	}
	if err := fsx.RemoveAll(aside); err != nil {
		return fmt.Errorf("something new appeared at the path meanwhile; what was there is backed up in %s, and still at %s (%w)",
			Tilde(e.Paths.Home, bs.dir), Tilde(e.Paths.Home, aside), err)
	}
	return fmt.Errorf("something new appeared at the path meanwhile; left it, and what was there is backed up in %s", Tilde(e.Paths.Home, bs.dir))
}

// recoverAside handles a retirement whose path is missing. A retire interrupted after its rename leaves the
// original renamed aside: if that still holds what was imported it's finished (kept again, which is idempotent,
// then removed), otherwise it's renamed back; anything that can't be is reported, never forgotten.
func (e *Engine) recoverAside(bs *backupSet, r Retirement, c Change, path string) Outcome {
	fail := func(err error) Outcome {
		return Outcome{Change: c, Err: fmt.Errorf("%s: %w", c.Item.Describe(e.Paths.Home), err)}
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fail(err)
	}
	var asides []string
	for _, de := range entries {
		if strings.HasPrefix(de.Name(), asidePrefix(path)) {
			asides = append(asides, filepath.Join(filepath.Dir(path), de.Name()))
		}
	}
	if len(asides) == 0 {
		return Outcome{Change: c, Done: true, Note: "already gone"}
	}
	var done bool
	var notes, problems []string
	for _, aside := range asides {
		fi, err := os.Lstat(aside)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", Tilde(e.Paths.Home, aside), err))
			continue
		}
		c.Item.Kind = itemKind(fi)
		if _, err := os.Lstat(path); err == nil {
			// Already back (an earlier one of these, or something new): keep this one as a backup.
			if err := e.putBack(bs, r, path, aside); err != nil {
				problems = append(problems, fmt.Sprintf("an interrupted retire left %s: %v", Tilde(e.Paths.Home, aside), err))
			}
			continue
		}
		same, reason, err := r.Verify(aside)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("an interrupted retire left %s: %v", Tilde(e.Paths.Home, aside), err))
		case !same:
			if err := os.Rename(aside, path); err != nil {
				problems = append(problems, fmt.Sprintf("an interrupted retire left %s: %v", Tilde(e.Paths.Home, aside), err))
				continue
			}
			notes = append(notes, "an interrupted retire was undone: "+reason)
		default:
			if err := e.keep(bs, r, aside, path); err != nil {
				problems = append(problems, fmt.Sprintf("an interrupted retire left %s: %v", Tilde(e.Paths.Home, aside), err))
				continue
			}
			o := e.finish(bs, r, c, path, aside, fi.Mode().Perm())
			switch {
			case o.Err != nil:
				problems = append(problems, o.Err.Error())
			case o.Done:
				done = true
				notes = append(notes, "finished an interrupted retire")
			default:
				notes = append(notes, o.Note)
			}
		}
	}
	if len(problems) > 0 {
		return fail(errors.New(strings.Join(problems, "; ")))
	}
	return Outcome{Change: c, Done: done, Note: strings.Join(notes, "; ")}
}
