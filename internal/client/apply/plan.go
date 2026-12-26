package apply

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/zeyrie/gokit/clock"

	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/paths"
)

// Action is what the engine will do with one item (docs/05, the plan table).
type Action string

// Actions.
const (
	ActionNone     Action = "none"     // disk matches what quiver last wrote, and that's still desired
	ActionRecord   Action = "record"   // disk already matches the desired content; only state.json changes
	ActionCreate   Action = "create"   // missing on disk (Recreated: it was deleted outside quiver)
	ActionUpdate   Action = "update"   // disk is what quiver wrote; the desired content changed
	ActionDrift    Action = "drift"    // local edit, desired unchanged: keep the edit and report it
	ActionConflict Action = "conflict" // local edit and desired changed: back up, apply, report
	ActionAdopt    Action = "adopt"    // exists but not managed yet: back up, replace, record (needs permission)
	ActionRemove   Action = "remove"   // managed but no longer desired: back up, remove
	ActionForget   Action = "forget"   // managed, no longer desired, gone or not quiver's to remove: drop the record
	ActionLeave    Action = "leave"    // recorded by a target this CLI doesn't know: left alone, record kept
	ActionError    Action = "error"    // the item can't be planned (see Err)
)

// Writes reports whether the action changes the disk.
func (a Action) Writes() bool {
	switch a {
	case ActionCreate, ActionUpdate, ActionConflict, ActionAdopt, ActionRemove:
		return true
	}
	return false
}

// Change is the plan for one item.
type Change struct {
	Action       Action
	Target       string
	Item         Item       // the desired item; for remove and forget, rebuilt from state.json
	Prev         *StateItem // what quiver wrote last time, if anything
	Recreated    bool       // ActionCreate of an item that was deleted outside quiver
	NeedsConfirm bool       // ActionAdopt that isn't allowed without confirmation
	Note         string     // why (forget, leave)
	Err          error

	desiredHash string
	obs         observation
	roots       []string
}

// Plan is the set of changes for one sync.
type Plan struct {
	Revision int64
	Changes  []Change
	state    *State
}

// Count returns how many changes have each action.
func (p *Plan) Count() map[Action]int {
	out := map[Action]int{}
	for _, c := range p.Changes {
		out[c.Action]++
	}
	return out
}

// Pending reports whether applying the plan would change anything on disk or in state.json.
func (p *Plan) Pending() bool {
	for _, c := range p.Changes {
		if c.Action != ActionNone && c.Action != ActionDrift && c.Action != ActionLeave {
			return true
		}
	}
	return false
}

// NeedsConfirmation lists adopt changes that need the user's permission.
func (p *Plan) NeedsConfirmation() []Change {
	var out []Change
	for _, c := range p.Changes {
		if c.Action == ActionAdopt && c.NeedsConfirm {
			out = append(out, c)
		}
	}
	return out
}

// State is the state.json the plan was made against.
func (p *Plan) State() *State { return p.state }

// Engine plans and applies.
type Engine struct {
	Paths     paths.Paths
	StatePath string
	BackupDir string
	Clock     clock.Clock

	// Only limits a plan to these targets (sync --target): other targets' items are neither planned nor
	// removed. Empty means every target.
	Only []string
	// ShareBackups makes every Apply and Retire on this engine back up into one directory (import's
	// switch-over: apply, retire, apply). Otherwise each Apply gets its own.
	ShareBackups bool
	// AfterRetireRename, for tests, runs right after Retire renamed a path aside: a panic there is a crash at
	// the worst moment.
	AfterRetireRename func(aside string)
	// AfterRetireLeave, for tests, runs right after Retire wrote what Leave leaves at the path, before the renamed
	// copy is removed.
	AfterRetireLeave func(aside string)

	editors map[string]ConfigEditor
	roots   map[string][]string
	blobs   BlobSource
	// madeDirs are directories created implicitly (as parents) during this apply.
	madeDirs map[string]bool
	// retired is the backup directory the last Retire or Apply used; the next one keeps backing up into it.
	retired *backupSet
	// lastBackupSet is the backup set of the last applyChanges (shared with the next apply when ShareBackups).
	lastBackupSet *backupSet
	// enabled are the targets the last Plan planned for (Retire only retires what a planned target replaces).
	enabled map[string]bool

	// afterItem runs after each applied item (tests use it to simulate an interrupted sync).
	afterItem func(Change) error
	// beforeWrite runs just before an item is written (tests use it to change the disk under the engine).
	beforeWrite func(Change)
}

// New returns an engine for the layout in p.
func New(p paths.Paths) *Engine {
	return &Engine{
		Paths:     p,
		StatePath: p.StateFile(),
		BackupDir: p.Backups(),
		Clock:     clock.System{},
		editors:   map[string]ConfigEditor{},
		roots:     map[string][]string{},
	}
}

func (e *Engine) editor(name string) (ConfigEditor, error) {
	ed, ok := e.editors[name]
	if !ok {
		return nil, fmt.Errorf("no config editor named %q is available", name)
	}
	return ed, nil
}

// ownedArea reports whether path is in quiver's own rebuildable areas (the skill store and the blob cache):
// no backups, no adopt confirmation, and read-only directories there may be made writable temporarily.
func (e *Engine) ownedArea(path string) bool {
	return fsx.Within(e.Paths.Skills(), path) || fsx.Within(e.Paths.BlobStore(), path)
}

// Plan compares what the enabled targets want with state.json and the disk. all is every registered target
// (so editors and roots of disabled targets are known for removals); enabled names the targets to plan for.
func (e *Engine) Plan(ctx context.Context, env Env, all []Target, enabled []string) (*Plan, error) {
	st, err := LoadState(e.StatePath)
	if err != nil {
		return nil, err
	}
	e.blobs = env.Blobs
	env.state = st
	e.roots, e.editors = map[string][]string{}, map[string]ConfigEditor{}
	editorOwner := map[string]string{}
	for _, t := range all {
		e.roots[t.Name()] = cleanRoots(t.Roots(env))
		if ep, ok := t.(EditorProvider); ok {
			for _, ed := range ep.Editors(env) {
				// Editors are found by name: two targets with an editor of the same name would silently
				// replace each other's (and each other's idea of which values are quiver's).
				if other, dup := editorOwner[ed.Name()]; dup {
					return nil, fmt.Errorf("targets %s and %s both provide a config editor named %q; each target needs its own editor name", other, t.Name(), ed.Name())
				}
				editorOwner[ed.Name()] = t.Name()
				e.editors[ed.Name()] = ed
			}
		}
	}
	isEnabled := map[string]bool{}
	for _, n := range enabled {
		isEnabled[n] = true
	}
	inScope := func(target string) bool { return len(e.Only) == 0 || slices.Contains(e.Only, target) }
	e.enabled = map[string]bool{}
	for n := range isEnabled {
		if inScope(n) {
			e.enabled[n] = true
		}
	}

	plan := &Plan{state: st}
	if env.Manifest != nil {
		plan.Revision = env.Manifest.Revision
	}
	seen := map[string]string{} // item key → target
	for _, t := range all {
		if !isEnabled[t.Name()] || !inScope(t.Name()) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		items, err := t.Desired(ctx, env)
		if err != nil {
			return nil, fmt.Errorf("target %s: %w", t.Name(), err)
		}
		for _, it := range items {
			it.Path = filepath.Clean(it.Path)
			k := it.key()
			if other, dup := seen[k]; dup {
				return nil, fmt.Errorf("targets %s and %s both want %s", other, t.Name(), it.Describe(e.Paths.Home))
			}
			seen[k] = t.Name()
			_, prev := st.find(k)
			plan.Changes = append(plan.Changes, e.planItem(t.Name(), it, prev, st.AdoptAllowed))
		}
	}

	var removals []Change
	for i := range st.Items {
		s := st.Items[i]
		if _, ok := seen[s.key()]; ok || !inScope(s.Target) {
			continue
		}
		removals = append(removals, e.planRemoval(s))
	}
	// Deepest paths first, so a directory is emptied before it's removed.
	sort.SliceStable(removals, func(i, j int) bool {
		di, dj := strings.Count(removals[i].Item.Path, "/"), strings.Count(removals[j].Item.Path, "/")
		if di != dj {
			return di > dj
		}
		return removals[i].Item.Path > removals[j].Item.Path
	})
	plan.Changes = append(plan.Changes, removals...)
	return plan, nil
}

func cleanRoots(in []string) []string {
	out := make([]string, 0, len(in))
	for _, r := range in {
		out = append(out, filepath.Clean(r))
	}
	return out
}

// planItem decides the action for one desired item (the docs/05 table).
func (e *Engine) planItem(target string, it Item, prev *StateItem, adoptAllowed bool) Change {
	c := Change{Target: target, Item: it, roots: e.roots[target]}
	if prev != nil {
		p := *prev
		c.Prev = &p
	}
	fail := func(err error) Change {
		c.Action, c.Err = ActionError, err
		return c
	}
	if it.Err != nil {
		return fail(it.Err)
	}
	if err := checkSafe(it.Path, c.roots); err != nil {
		return fail(err)
	}
	want, err := e.desiredHash(it)
	if err != nil {
		return fail(err)
	}
	c.desiredHash = want
	obs, err := e.observe(it.Kind, it.Path, it.subKey(), it.Editor, it.End)
	if err != nil {
		return fail(err)
	}
	c.obs = obs

	// "Disk vs last applied" compares in the terms quiver last wrote: if the item changed kind (a file that
	// becomes a directory), look at the disk as the old kind.
	diskVsPrev := obs.hash
	if prev != nil && prev.Kind != it.Kind {
		if o, err := e.observe(prev.Kind, prev.Path, prev.KeyPath, prev.Editor, prev.End); err == nil {
			diskVsPrev = o.hash
		}
	}

	switch {
	case obs.exists && obs.hash == want:
		// Entries differ when state.json predates them or the target's entries moved: record them now, so they
		// stay known as quiver's.
		if prev == nil || prev.Hash != want || prev.Kind != it.Kind || !slices.Equal(prev.Entries, it.Entries) {
			c.Action = ActionRecord
		} else {
			c.Action = ActionNone
		}
	case prev == nil && !obs.exists:
		c.Action = ActionCreate
	case prev == nil:
		c.Action = ActionAdopt
		c.NeedsConfirm = !adoptAllowed && !e.ownedArea(it.Path)
	case !obs.exists:
		c.Action, c.Recreated = ActionCreate, true
	case diskVsPrev == prev.Hash:
		c.Action = ActionUpdate
	case want == prev.Hash:
		c.Action = ActionDrift
	default:
		c.Action = ActionConflict
	}
	return c
}

// planRemoval plans an item quiver wrote that's no longer desired.
func (e *Engine) planRemoval(s StateItem) Change {
	p := s
	it := Item{Kind: s.Kind, Path: s.Path, Mode: s.Mode, Editor: s.Editor}
	switch s.Kind {
	case KindManagedBlock:
		it.Begin, it.End = s.KeyPath, s.End
	case KindConfigEdit:
		it.KeyPath = s.KeyPath
	}
	roots, known := e.roots[s.Target]
	c := Change{Target: s.Target, Item: it, Prev: &p, roots: roots}
	if !known {
		c.Action = ActionLeave
		c.Note = fmt.Sprintf("written by target %q, which this version of quiver doesn't know; left alone", s.Target)
		return c
	}
	if err := checkSafe(s.Path, c.roots); err != nil {
		c.Action, c.Err = ActionError, err
		return c
	}
	obs, err := e.observe(s.Kind, s.Path, s.KeyPath, s.Editor, s.End)
	if err != nil {
		c.Action, c.Err = ActionError, err
		return c
	}
	c.obs = obs
	switch {
	case !obs.exists:
		c.Action = ActionForget
	case strings.HasPrefix(obs.hash, "other:"):
		// Something else replaced what quiver wrote (a real directory where its symlink was, say). It isn't
		// quiver's any more, so quiver lets go of it instead of deleting it.
		c.Action, c.Note = ActionForget, "replaced by something else; left in place"
	case s.Kind == KindSymlink && obs.hash != s.Hash:
		// The user swapped quiver's link for a link to somewhere else: like a replaced directory, it isn't
		// quiver's any more.
		c.Action, c.Note = ActionForget, "replaced by a different link; left in place"
	case s.Kind == KindDir && !s.Created:
		c.Action, c.Note = ActionForget, "the directory existed before quiver used it; left in place"
	default:
		c.Action = ActionRemove
	}
	return c
}

// replan plans a change again against the disk as it is now.
func (e *Engine) replan(st *State, c Change) Change {
	if c.Prev != nil && (c.Action == ActionRemove || c.Action == ActionForget) {
		return e.planRemoval(*c.Prev)
	}
	_, prev := st.find(c.Item.key())
	return e.planItem(c.Target, c.Item, prev, st.AdoptAllowed)
}

// changedSincePlan reports whether the disk under a change differs from what was planned against.
func (e *Engine) changedSincePlan(c Change) (bool, error) {
	it := c.Item
	if it.Kind == KindManagedBlock || it.Kind == KindConfigEdit {
		h, _, _, err := currentFileHash(it.Path)
		return h != c.obs.fileHash, err
	}
	o, err := e.observe(it.Kind, it.Path, it.subKey(), it.Editor, it.End)
	if err != nil {
		return false, err
	}
	return o.exists != c.obs.exists || o.hash != c.obs.hash || o.isDir != c.obs.isDir, nil
}
