package apply

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/zeyrie/quiver/internal/client/fsx"
)

var (
	errDirNotEmpty = errors.New("directory isn't empty")
	// errReplanned means the disk changed since planning and the re-planned change no longer writes (or
	// isn't allowed to); the caller settles it instead.
	errReplanned = errors.New("re-planned")
)

// maxReplans bounds re-read-before-write: an item whose path keeps changing under us is given up on.
const maxReplans = 3

// Options control one apply.
type Options struct {
	// AdoptConfirmed lets the engine replace existing files that quiver doesn't manage yet (after backing
	// them up). Without it, adopt changes that need confirmation are skipped and reported.
	// The confirmation covers only the items that were adopts when it was given: an item that turns into an
	// adopt while being applied (a file appeared after the prompt) is skipped and reported.
	AdoptConfirmed bool
	// AdoptOnly, when set, narrows AdoptConfirmed to the adopts whose path it accepts (`quiver import` confirms
	// only the paths it took over); the others are skipped and reported as without confirmation.
	AdoptOnly func(path string) bool

	adoptListed bool // set per change: it was planned (and shown) as an adopt
}

// Outcome is what happened to one change.
type Outcome struct {
	Change Change
	Done   bool   // the change was applied (or recorded)
	Note   string // skipped/kept reason, for reports
	Err    error
}

// Result summarises an apply.
type Result struct {
	Outcomes        []Outcome
	BackupDir       string // where replaced files went, if anything was backed up
	PrunedBackups   []string
	AppliedRevision int64
}

// Errors returns the outcomes that failed.
func (r *Result) Errors() []Outcome { return r.filter(func(o Outcome) bool { return o.Err != nil }) }

// Drift returns local edits that were kept.
func (r *Result) Drift() []Outcome {
	return r.filter(func(o Outcome) bool { return o.Change.Action == ActionDrift })
}

// Conflicts returns local edits that were backed up and replaced.
func (r *Result) Conflicts() []Outcome {
	return r.filter(func(o Outcome) bool { return o.Change.Action == ActionConflict && o.Done })
}

// Skipped returns adopt changes that weren't allowed.
func (r *Result) Skipped() []Outcome {
	return r.filter(func(o Outcome) bool { return o.Change.Action == ActionAdopt && !o.Done && o.Err == nil })
}

// Applied returns changes that changed the disk.
func (r *Result) Applied() []Outcome {
	return r.filter(func(o Outcome) bool { return o.Done && o.Change.Action.Writes() })
}

func (r *Result) filter(f func(Outcome) bool) []Outcome {
	var out []Outcome
	for _, o := range r.Outcomes {
		if f(o) {
			out = append(out, o)
		}
	}
	return out
}

// dirMode is a directory whose permissions are set at the end of apply.
type dirMode struct {
	item  Item
	roots []string
}

// Repair applies only the changes keep accepts, for `quiver doctor --fix`: it does what Apply does (re-read
// before write, backups, state.json after every item, directory permissions at the end), but it isn't a sync.
// The applied revision, the sync count, the last sync time and AdoptAllowed stay as they were, and old backups
// aren't pruned. Changes keep rejects get no outcome and aren't settled (drift, conflicts, adopts, updates,
// removals, blocks and config keys are never touched). Options are Options{}: nothing is adopted.
func (e *Engine) Repair(ctx context.Context, plan *Plan, keep func(Change) bool) (*Result, error) {
	e.ensureRoots()
	res, _, err := e.applyChanges(ctx, plan, Options{}, keep)
	if err != nil {
		return res, err
	}
	st := plan.state
	res.AppliedRevision = st.AppliedRevision
	// state.json is written only when something was repaired: a run with nothing to do (or only errors) leaves
	// it as it was, and doesn't create it on a machine that never synced.
	done := false
	for _, o := range res.Outcomes {
		if o.Done {
			done = true
			break
		}
	}
	if done {
		if err := st.Save(e.StatePath, true); err != nil {
			return res, fmt.Errorf("saving state.json: %w", err)
		}
	}
	return res, nil
}

// Apply carries out the plan. state.json is saved after every item, so an interrupted apply can run again.
// Item failures are collected in the result; the returned error is for failures that stop the whole apply
// (state.json can't be written, the context was cancelled).
func (e *Engine) Apply(ctx context.Context, plan *Plan, opts Options) (*Result, error) {
	st := plan.state
	res, failed, err := e.applyChanges(ctx, plan, opts, nil)
	if err != nil {
		return res, err
	}

	st.LastSync = e.Clock.Now()
	st.Syncs++
	if !failed {
		st.AppliedRevision = plan.Revision
		st.AdoptAllowed = false
	}
	res.AppliedRevision = st.AppliedRevision
	if err := st.Save(e.StatePath, true); err != nil {
		return res, fmt.Errorf("saving state.json: %w", err)
	}
	if e.ShareBackups {
		e.retired = e.lastBackupSet
	}
	pruned, err := PruneBackups(e.BackupDir, e.Clock.Now())
	if err != nil {
		res.Outcomes = append(res.Outcomes, Outcome{Change: Change{Action: ActionError}, Err: fmt.Errorf("pruning old backups: %w", err)})
	}
	res.PrunedBackups = pruned
	return res, nil
}

// ensureRoots makes sure Plan ran on this engine (roots and editors are known); a plan from another engine
// would have none.
func (e *Engine) ensureRoots() {
	if e.roots == nil {
		e.roots = map[string][]string{}
	}
	if e.editors == nil {
		e.editors = map[string]ConfigEditor{}
	}
}

// applyChanges is the per-change loop of Apply and Repair: each change keep accepts (all of them when keep is
// nil) is applied, state.json saved after every item, and directory permissions set at the end. The caller
// does the rest of the bookkeeping. The returned error stops the whole apply.
func (e *Engine) applyChanges(ctx context.Context, plan *Plan, opts Options, keep func(Change) bool) (res *Result, failed bool, err error) {
	st := plan.state
	e.madeDirs = map[string]bool{}
	bs := e.retired
	if bs == nil {
		bs = &backupSet{e: e}
	}
	e.retired = nil
	e.lastBackupSet = bs
	res = &Result{}
	var dirs []dirMode

	for i := range plan.Changes {
		if err := ctx.Err(); err != nil {
			return res, failed, err
		}
		if keep != nil && !keep(plan.Changes[i]) {
			continue
		}
		out := e.applyChange(st, bs, plan.Changes[i], plan.Revision, opts)
		if out.Err != nil {
			failed = true
		}
		c := out.Change
		if out.Done && c.Action != ActionNone {
			if err := st.Save(e.StatePath, false); err != nil {
				return res, failed, fmt.Errorf("saving state.json: %w", err)
			}
		}
		// Only directories quiver created, whose change went through, get their permissions set.
		if out.Done && out.Err == nil && c.Item.Kind == KindDir && c.Action != ActionRemove && c.Action != ActionForget {
			if _, si := st.find(c.Item.key()); si != nil && si.Created {
				dirs = append(dirs, dirMode{item: c.Item, roots: c.roots})
			}
		}
		res.Outcomes = append(res.Outcomes, out)
		if e.afterItem != nil {
			if err := e.afterItem(c); err != nil {
				return res, failed, err
			}
		}
	}

	// Directory permissions last: a read-only skill directory gets 0555 only after its files are in place.
	for _, d := range dirs {
		err := checkSafe(d.item.Path, d.roots)
		if err == nil {
			if fi, lerr := os.Lstat(d.item.Path); lerr == nil && fi.IsDir() && fi.Mode().Perm() != d.item.fileMode() {
				err = fsx.Chmod(d.item.Path, d.item.fileMode())
			}
		}
		if err != nil {
			res.Outcomes = append(res.Outcomes, Outcome{Change: Change{Action: ActionError, Item: d.item}, Err: err})
			failed = true
		}
	}
	res.BackupDir = bs.dir
	return res, failed, nil
}

// needsBackup: everything outside quiver's own rebuildable areas that is replaced, modified or removed is
// backed up first.
func (e *Engine) needsBackup(path string) bool { return !e.ownedArea(path) }

func (e *Engine) record(st *State, c Change, rev int64) {
	it := c.Item
	si := StateItem{
		Target:   c.Target,
		Kind:     it.Kind,
		Path:     it.Path,
		KeyPath:  it.subKey(),
		Editor:   it.Editor,
		Hash:     c.desiredHash,
		Revision: rev,
		Applied:  e.Clock.Now(),
	}
	switch it.Kind {
	case KindManagedBlock:
		si.End = it.End
	case KindFile:
		si.Mode = it.fileMode()
	case KindDir:
		si.Mode = it.fileMode()
	case KindConfigEdit:
		si.Entries = slices.Clone(it.Entries)
	}
	switch {
	case it.Kind == KindDir && c.Prev != nil && c.Prev.Kind == KindDir:
		si.Created = c.Prev.Created
	case it.Kind == KindDir:
		// Quiver created it unless a directory was already there before this apply. Directories in quiver's own
		// areas (the skill store) are always quiver's, even if they survived a lost state.json or a crash
		// between mkdir and the state save.
		existed := c.obs.exists && c.obs.hash == "dir"
		si.Created = !existed || e.madeDirs[it.Path] || e.ownedArea(it.Path)
	case it.Kind == KindManagedBlock || it.Kind == KindConfigEdit:
		if c.Prev != nil && c.Prev.Path == it.Path {
			si.Created = c.Prev.Created
		} else {
			si.Created = !c.obs.fileExists
		}
	}
	if c.Prev != nil && c.Prev.Hash == c.desiredHash && c.Prev.Revision != 0 {
		si.Revision, si.Applied = c.Prev.Revision, c.Prev.Applied
	}
	st.put(si)
}

// settle handles a change that doesn't write: nothing to do, a record to add or drop, a kept edit, a skipped
// adopt or an error.
func (e *Engine) settle(st *State, c Change, rev int64) Outcome {
	out := Outcome{Change: c, Note: c.Note}
	switch c.Action {
	case ActionNone:
		out.Done = true
	case ActionRecord:
		e.record(st, c, rev)
		out.Done = true
	case ActionForget:
		st.drop(c.Prev.key())
		out.Done = true
	case ActionDrift:
		out.Note = "local edit kept"
	case ActionLeave:
	case ActionAdopt:
		out.Note = "exists and isn't managed by quiver; not replaced without confirmation"
	case ActionError:
		out.Err = c.Err
	}
	return out
}

func blocked(c Change, opts Options) bool {
	confirmed := opts.AdoptConfirmed && opts.adoptListed && (opts.AdoptOnly == nil || opts.AdoptOnly(c.Item.Path))
	return c.Action == ActionAdopt && c.NeedsConfirm && !confirmed
}

func (e *Engine) applyChange(st *State, bs *backupSet, c Change, rev int64, opts Options) (out Outcome) {
	defer func() {
		if r := recover(); r != nil {
			out = Outcome{Change: c, Err: fmt.Errorf("applying %s: %v", c.Item.Path, r)}
		}
	}()
	opts.adoptListed = c.Action == ActionAdopt
	if !c.Action.Writes() || blocked(c, opts) {
		return e.settle(st, c, rev)
	}
	if e.beforeWrite != nil {
		e.beforeWrite(c)
	}

	var err error
	switch c.Item.Kind {
	case KindFile, KindSymlink, KindDir:
		c, err = e.applyPath(st, bs, c, opts)
	case KindManagedBlock, KindConfigEdit:
		c, err = e.applyInFile(st, bs, c, opts)
	default:
		err = fmt.Errorf("unknown item kind %q", c.Item.Kind)
	}
	switch {
	case errors.Is(err, errReplanned):
		return e.settle(st, c, rev)
	case errors.Is(err, errDirNotEmpty):
		st.drop(c.Prev.key())
		return Outcome{Change: c, Done: true, Note: "directory isn't empty (it has files quiver didn't write), left in place"}
	case err != nil:
		return Outcome{Change: c, Err: fmt.Errorf("%s: %w", c.Item.Describe(e.Paths.Home), err)}
	}
	if c.Action == ActionRemove {
		st.drop(c.Prev.key())
	} else {
		e.record(st, c, rev)
	}
	return Outcome{Change: c, Done: true}
}

// recheck re-reads the disk just before writing and, if it changed since planning, plans the item again (up
// to maxReplans times). It returns errReplanned when the new plan doesn't write or isn't allowed to.
func (e *Engine) recheck(st *State, c Change, opts Options) (Change, error) {
	for attempt := 0; ; attempt++ {
		if err := checkSafe(c.Item.Path, c.roots); err != nil {
			return c, err
		}
		changed, err := e.changedSincePlan(c)
		if err != nil {
			return c, err
		}
		if !changed {
			return c, nil
		}
		if attempt >= maxReplans {
			return c, errors.New("it kept changing while quiver was writing it; try again")
		}
		c = e.replan(st, c)
		if !c.Action.Writes() || blocked(c, opts) {
			return c, errReplanned
		}
	}
}

// applyPath writes, replaces or removes a whole-path item.
func (e *Engine) applyPath(st *State, bs *backupSet, c Change, opts Options) (Change, error) {
	c, err := e.recheck(st, c, opts)
	if err != nil {
		return c, err
	}
	it := c.Item
	// Read the content first: if the blob is missing, fail before anything is backed up or changed.
	var data []byte
	if it.Kind == KindFile && c.Action != ActionRemove {
		if data, err = e.content(it); err != nil {
			return c, err
		}
	}
	_, lerr := os.Lstat(it.Path)
	exists := lerr == nil
	if exists && e.needsBackup(it.Path) && (c.Action != ActionRemove || it.Kind != KindDir) {
		if err := bs.save(it.Path, c.Action, c.Target); err != nil {
			return c, err
		}
	}
	parent := filepath.Dir(it.Path)

	if c.Action == ActionRemove {
		return c, e.withWritableDir(parent, func() error {
			if it.Kind == KindDir {
				if entries, err := os.ReadDir(it.Path); err == nil && len(entries) > 0 {
					return errDirNotEmpty
				}
			}
			err := fsx.Remove(it.Path)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		})
	}

	if err := e.mkdirParents(parent); err != nil {
		return c, err
	}
	return c, e.withWritableDir(parent, func() error {
		// Something of another kind in the way (a real directory where a file or link goes) was backed up
		// above; clear it.
		if fi, err := os.Lstat(it.Path); err == nil {
			isDir := fi.IsDir()
			if (it.Kind != KindDir && isDir) || (it.Kind == KindDir && !isDir) {
				if err := fsx.RemoveAll(it.Path); err != nil {
					return err
				}
			}
		}
		switch it.Kind {
		case KindFile:
			return fsx.WriteFileAtomic(it.Path, data, it.fileMode(), true)
		case KindSymlink:
			return fsx.SymlinkAtomic(it.LinkTarget, it.Path)
		default: // KindDir: created writable; the final pass sets its permissions
			return fsx.MkdirAll(it.Path, 0o755)
		}
	})
}

// applyInFile applies a managed block or config key with re-read-before-write: if the file changed since
// planning, the item is re-planned against the new content (up to maxReplans times).
func (e *Engine) applyInFile(st *State, bs *backupSet, c Change, opts Options) (Change, error) {
	for attempt := 0; ; attempt++ {
		it := c.Item
		if err := checkSafe(it.Path, c.roots); err != nil {
			return c, err
		}
		h, doc, exists, err := currentFileHash(it.Path)
		if err != nil {
			return c, err
		}
		if h != c.obs.fileHash {
			if attempt >= maxReplans {
				return c, errors.New("the file kept changing while quiver was writing it; try again")
			}
			c = e.replan(st, c)
			if !c.Action.Writes() || blocked(c, opts) {
				return c, errReplanned
			}
			continue
		}

		var next []byte
		var ed ConfigEditor
		if it.Kind == KindConfigEdit {
			if ed, err = e.editor(it.Editor); err != nil {
				return c, err
			}
		}
		switch {
		case c.Action == ActionRemove && it.Kind == KindManagedBlock:
			next, err = removeBlock(doc, it.Begin, it.End)
		case c.Action == ActionRemove:
			next, err = ed.Delete(doc, it.KeyPath)
		case it.Kind == KindManagedBlock:
			next, err = SetBlock(doc, it.Begin, it.End, it.Content)
		default:
			next, err = ed.Set(doc, it.KeyPath, it.Value)
		}
		if err != nil {
			return c, err
		}
		removesOwnFile := c.Action == ActionRemove && c.Prev != nil && c.Prev.Created
		if ed != nil && len(bytes.TrimSpace(next)) == 0 && len(bytes.TrimSpace(doc)) > 0 && !removesOwnFile {
			// An editor must return the format's empty document, never zero bytes, for a file that had
			// content: zero bytes would break the file for its tool.
			return c, fmt.Errorf("the %s editor returned an empty file for %s; nothing was written", it.Editor, it.KeyPath)
		}
		if exists && e.needsBackup(it.Path) {
			if err := bs.save(it.Path, c.Action, c.Target); err != nil {
				return c, err
			}
		}
		parent := filepath.Dir(it.Path)
		if ownFileGoes(c, ed, next) {
			// Quiver created this file and nothing else is left in it.
			return c, e.withWritableDir(parent, func() error { return fsx.Remove(it.Path) })
		}
		mode := it.fileMode()
		if exists {
			mode = c.obs.fileMode
			if fi, err := os.Lstat(it.Path); err == nil {
				mode = fi.Mode().Perm()
			}
		}
		if err := e.mkdirParents(parent); err != nil {
			return c, err
		}
		return c, e.withWritableDir(parent, func() error {
			return fsx.WriteFileAtomic(it.Path, next, mode, true)
		})
	}
}

// ownFileGoes reports whether a managed block or config edit removes the file rather than writing next: the
// change removes quiver's part of a file quiver created, and nothing else is left in it (only whitespace, or
// the editor's empty document). Apply and Preview both decide by it, so `quiver diff` shows what apply does.
func ownFileGoes(c Change, ed ConfigEditor, next []byte) bool {
	if c.Action != ActionRemove || c.Prev == nil || !c.Prev.Created {
		return false
	}
	return len(bytes.TrimSpace(next)) == 0 || (ed != nil && ed.Empty(next))
}

// mkdirParents creates missing parent directories.
func (e *Engine) mkdirParents(dir string) error {
	if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
		return nil
	}
	// The nearest existing ancestor may be a read-only store directory.
	anc := filepath.Dir(dir)
	for {
		if _, err := os.Stat(anc); err == nil || anc == filepath.Dir(anc) {
			break
		}
		anc = filepath.Dir(anc)
	}
	var missing []string
	for d := dir; d != anc; d = filepath.Dir(d) {
		missing = append(missing, d)
	}
	if err := e.withWritableDir(anc, func() error { return fsx.MkdirAll(dir, 0o755) }); err != nil {
		return err
	}
	if e.madeDirs == nil {
		e.madeDirs = map[string]bool{}
	}
	for _, d := range missing {
		e.madeDirs[d] = true
	}
	return nil
}

// withWritableDir runs fn with dir temporarily writable by its owner, if it's a read-only directory in
// quiver's own areas (the skill store). Directories elsewhere are never chmodded.
func (e *Engine) withWritableDir(dir string, fn func() error) error {
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o200 != 0 || !e.ownedArea(dir) {
		return fn()
	}
	orig := fi.Mode().Perm()
	if err := fsx.Chmod(dir, orig|0o700); err != nil {
		return err
	}
	defer func() { _ = fsx.Chmod(dir, orig) }()
	return fn()
}
