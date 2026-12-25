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
	// Finished, when set, reports that the path already holds what Leave leaves (Codex's AGENTS.md holding only
	// quiver's block): the sync's apply writes that before the retire runs, so after an interrupted retire it's
	// what's at the path, and a path in that state has nothing left to retire.
	Finished func(path string) (bool, error)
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
	// A retire interrupted after its rename left the original renamed aside: deal with that first.
	asides, err := asidesOf(path)
	if err != nil {
		return fail(err)
	}
	var notes []string
	if len(asides) > 0 {
		o, more := e.recoverAside(bs, r, c, path, asides)
		if !more {
			return o
		}
		if o.Note != "" {
			notes = append(notes, o.Note)
		}
	}
	noted := func(o Outcome) Outcome {
		if o.Note != "" {
			notes = append(notes, o.Note)
		}
		o.Note = strings.Join(notes, "; ")
		return o
	}

	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return noted(Outcome{Change: c, Done: true, Note: "already gone"})
	}
	if err != nil {
		return fail(err)
	}
	c.Item.Kind = itemKind(fi)
	if r.Finished != nil {
		finished, err := r.Finished(path)
		if err != nil {
			return fail(err)
		}
		if finished {
			return noted(Outcome{Change: c, Done: true, Note: "already retired: only quiver's part is left"})
		}
	}

	// Check it, and keep its copies, before touching it.
	same, reason, err := r.Verify(path)
	if err != nil {
		return fail(err)
	}
	if !same {
		return noted(Outcome{Change: c, Note: reason})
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
	return noted(e.finish(bs, r, c, path, aside, fi.Mode().Perm()))
}

// RetireLeftover parses a name an interrupted retire left in a path's directory (.<base>.quiver-retire-<suffix>,
// the inverse of asidePrefix) into the base name of the original. The first ".quiver-retire-" after the leading
// dot splits it; the suffix must be non-empty and contain no "/". ok is false for any other name.
func RetireLeftover(name string) (original string, ok bool) {
	if !strings.HasPrefix(name, ".") {
		return "", false
	}
	const marker = ".quiver-retire-"
	i := strings.Index(name[1:], marker)
	if i <= 0 {
		return "", false
	}
	base, suffix := name[1:1+i], name[1+i+len(marker):]
	if suffix == "" || strings.Contains(suffix, "/") {
		return "", false
	}
	return base, true
}

// RecoverRetires finishes interrupted retires for rs that left renamed copies aside (.<name>.quiver-retire-*):
// the same checks as Retire, then the same recovery of the copies (recoverAside). A retirement with no renamed
// copy is skipped (no outcome). It never starts an ordinary retire: when nothing finished it, the outcome's
// Done is false and its note says the rest is left for quiver sync. It needs the target roots from a Plan made
// with this engine first. Failures are per item; the returned error is for a cancelled context.
func (e *Engine) RecoverRetires(ctx context.Context, rs []Retirement) ([]Outcome, error) {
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
		fail := func(err error) Outcome {
			return Outcome{Change: c, Err: fmt.Errorf("%s: %w", c.Item.Describe(e.Paths.Home), err)}
		}
		roots, ok := e.roots[r.Target]
		if !ok {
			out = append(out, fail(fmt.Errorf("no target %q to retire it for", r.Target)))
			continue
		}
		if err := checkSafe(path, roots); err != nil {
			out = append(out, fail(err))
			continue
		}
		// No renamed copy aside: nothing an interrupted retire left, so no outcome (and never an ordinary
		// retire here), whatever the retirement's other checks would say.
		asides, err := asidesOf(path)
		if err != nil {
			out = append(out, fail(err))
			continue
		}
		if len(asides) == 0 {
			continue
		}
		if r.ReplacedBy != "" && !e.enabled[r.ReplacedBy] {
			out = append(out, Outcome{Change: c, Note: fmt.Sprintf("left in place: quiver doesn't sync %s on this machine, so nothing would replace it", r.ReplacedBy)})
			continue
		}
		if r.Verify == nil {
			out = append(out, fail(errors.New("nothing to check it against")))
			continue
		}
		o, more := e.recoverAside(bs, r, c, path, asides)
		if more {
			if o.Err == nil {
				o.Done = false
				o.Note = strings.TrimPrefix(o.Note+"; the rest is left for quiver sync", "; ")
			}
		}
		out = append(out, o)
	}
	return out, nil
}

// asidesOf lists the renamed-aside copies of path that interrupted retires left in its directory.
func asidesOf(path string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Dir(path))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var asides []string
	for _, de := range entries {
		if strings.HasPrefix(de.Name(), asidePrefix(path)) {
			asides = append(asides, filepath.Join(filepath.Dir(path), de.Name()))
		}
	}
	return asides, nil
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
		if e.AfterRetireLeave != nil {
			e.AfterRetireLeave(aside)
		}
	}
	if err := fsx.RemoveAll(aside); err != nil {
		return fail(fmt.Errorf("retired, but the renamed original %s couldn't be removed: %w", Tilde(e.Paths.Home, aside), err))
	}
	return Outcome{Change: c, Done: true}
}

// putBack returns the renamed copy to its place. When something new appeared at the path meanwhile, the copy is
// never left lying around: it's stashed in the backup set (stash), and the error says so.
func (e *Engine) putBack(bs *backupSet, r Retirement, path, aside string) error {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return os.Rename(aside, path)
	}
	if err := e.stash(bs, r, aside); err != nil {
		return fmt.Errorf("something new appeared at the path meanwhile; %w", err)
	}
	return fmt.Errorf("something new appeared at the path meanwhile; left it, and what was there is backed up in %s", Tilde(e.Paths.Home, bs.dir))
}

// stash backs a renamed copy up under its own name and removes it; if that fails, the error says where it is.
func (e *Engine) stash(bs *backupSet, r Retirement, aside string) error {
	if err := bs.saveAs(aside, aside, ActionRetire, r.Target); err != nil {
		return fmt.Errorf("%s couldn't be backed up (%w); it's still there", Tilde(e.Paths.Home, aside), err)
	}
	if err := fsx.RemoveAll(aside); err != nil {
		return fmt.Errorf("%s is backed up in %s, but couldn't be removed (%w)", Tilde(e.Paths.Home, aside), Tilde(e.Paths.Home, bs.dir), err)
	}
	return nil
}

// recoverAside deals with the copies interrupted retires left renamed aside (asides), whether or not something is
// at the path now (the sync's apply runs before the retire, and may have written quiver's file there). A copy
// that still holds what was imported is kept again (backups and the restore record; keeping is idempotent) and
// finished: Leave or removal when the path is free, just removal when the path is already Finished. Otherwise
// it's renamed back when the path is free, or stashed in the backups; nothing is left lying around unreported.
// more means the path still needs the ordinary retire (nothing finished it); the outcome's note says what
// happened.
func (e *Engine) recoverAside(bs *backupSet, r Retirement, c Change, path string, asides []string) (out Outcome, more bool) {
	fail := func(err error) Outcome {
		return Outcome{Change: c, Err: fmt.Errorf("%s: %w", c.Item.Describe(e.Paths.Home), err)}
	}
	var done bool
	var notes, problems []string
	problem := func(aside string, err error) {
		problems = append(problems, fmt.Sprintf("an interrupted retire left %s: %v", Tilde(e.Paths.Home, aside), err))
	}
	for _, aside := range asides {
		fi, err := os.Lstat(aside)
		if err != nil {
			problem(aside, err)
			continue
		}
		c.Item.Kind = itemKind(fi)
		if done {
			// Already finished with another copy: this one is extra.
			if err := e.stash(bs, r, aside); err != nil {
				problem(aside, err)
			}
			continue
		}
		same, reason, err := r.Verify(aside)
		if err != nil {
			problem(aside, err)
			continue
		}
		_, perr := os.Lstat(path)
		free := errors.Is(perr, fs.ErrNotExist)
		finished := false
		if same && !free && r.Finished != nil {
			if finished, err = r.Finished(path); err != nil {
				problem(aside, err)
				continue
			}
		}
		switch {
		case !same && free:
			if err := os.Rename(aside, path); err != nil {
				problem(aside, err)
				continue
			}
			notes = append(notes, "an interrupted retire was undone: "+reason)
		case !same:
			if err := e.stash(bs, r, aside); err != nil {
				problem(aside, err)
				continue
			}
			notes = append(notes, fmt.Sprintf("an interrupted retire left a copy that changed since (%s); it's backed up in %s", reason, Tilde(e.Paths.Home, bs.dir)))
		case free:
			if err := e.keep(bs, r, aside, path); err != nil {
				problem(aside, err)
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
		default:
			// The original, with something at the path now: quiver's own file (finished) or another one.
			if err := e.keep(bs, r, aside, path); err != nil {
				problem(aside, err)
				continue
			}
			if err := fsx.RemoveAll(aside); err != nil {
				problem(aside, err)
				continue
			}
			if finished {
				done = true
				notes = append(notes, "finished an interrupted retire")
			} else {
				notes = append(notes, "an interrupted retire left the original aside; it's in the backups and the restore record")
			}
		}
	}
	if len(problems) > 0 {
		return fail(errors.New(strings.Join(problems, "; "))), false
	}
	note := strings.Join(notes, "; ")
	if done {
		return Outcome{Change: c, Done: true, Note: note}, false
	}
	return Outcome{Change: c, Note: note}, true
}
