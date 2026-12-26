package machine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/zeyrie/quiver/internal/client/api"
	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/config"
	"github.com/zeyrie/quiver/internal/client/doctor"
	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// ImportPlan scans this machine for `quiver import`. It needs no enrollment and contacts no server. MCP
// servers are checked with doctor's secret rule, the same value rule `quiver doctor` uses.
func (d *Deps) ImportPlan() (*importer.Plan, error) {
	return importer.NewPlan(targetkit.For(d.Paths), d.Paths, doctor.HasPlainTextSecret)
}

// Journal reads import.json from the state directory, for this enrollment (server, account, machine). One
// written for another enrollment is cleared (and the file removed), so it never counts here.
func (d *Deps) Journal() (*importer.Journal, error) {
	cfg, err := config.Load(d.Paths.ConfigFile())
	if err != nil && !errors.Is(err, config.ErrNotFound) {
		return nil, err
	}
	j, cleared, err := importer.LoadJournal(d.Paths.StateDir, importer.Binding{Server: cfg.ServerURL, Account: cfg.Account, MachineID: cfg.MachineID})
	if err != nil {
		return nil, err
	}
	if cleared {
		if err := importer.RemoveJournal(d.Paths.StateDir); err != nil {
			return nil, err
		}
	}
	return j, nil
}

// Originals reads the restore record (originals import took over).
func (d *Deps) Originals() (*importer.Originals, error) {
	return importer.LoadOriginals(d.Paths.StateDir)
}

// RestoreOriginals puts the originals import took over back where they were, when the path is free or holds only
// what quiver wrote (state.json).
func (d *Deps) RestoreOriginals() ([]importer.Restored, error) {
	o, err := d.Originals()
	if err != nil {
		return nil, err
	}
	if len(o.Items) == 0 {
		return nil, nil
	}
	st, err := apply.LoadState(d.Paths.StateFile())
	if err != nil {
		return nil, err
	}
	return o.Restore(st.WroteExactly)
}

// SaveJournal writes import.json.
func (d *Deps) SaveJournal(j *importer.Journal) error {
	if err := d.Paths.Ensure(); err != nil {
		return err
	}
	return j.Save(d.Paths.StateDir)
}

// Grant is an approved machine grant: a library client holding its short-lived access token (in memory only).
type Grant struct {
	ID        string
	MachineID string
	Library   *api.Client
	machine   *api.Client
}

// Revoke ends the grant; its token stops working at once.
func (g *Grant) Revoke(ctx context.Context) error { return g.machine.RevokeGrant(ctx, g.ID) }

// GrantOptions control RequestGrant.
type GrantOptions struct {
	Profile string // the profile the token may move this machine to
	OnCode  func(api.GrantStarted)
	Wait    func(ctx context.Context, d time.Duration) error // nil = real sleep
}

// RequestGrant asks the server for a machine grant and waits until the owner approves it in the console (or it
// is denied or expires), then picks up its token.
func (d *Deps) RequestGrant(ctx context.Context, o GrantOptions) (*Grant, error) {
	cfg, token, err := d.loadEnrollment()
	if err != nil {
		return nil, err
	}
	mc, err := d.client(cfg, token)
	if err != nil {
		return nil, err
	}
	gs, err := mc.RequestGrant(ctx, o.Profile)
	if err != nil {
		return nil, d.revoked(ctx, err)
	}
	if o.OnCode != nil {
		o.OnCode(*gs)
	}
	wait := o.Wait
	if wait == nil {
		wait = sleep
	}
	interval := time.Duration(gs.Interval) * time.Second
	if interval <= 0 {
		interval = defaultInterval
	}
	expiry := time.Duration(gs.ExpiresIn) * time.Second
	if expiry <= 0 {
		expiry = defaultExpiry
	}
	var waited time.Duration
	for {
		if waited >= expiry {
			return nil, api.ErrGrantExpired
		}
		if err := wait(ctx, interval); err != nil {
			_ = mc.RevokeGrant(context.WithoutCancel(ctx), gs.Grant.ID)
			return nil, err
		}
		waited += interval
		t, err := mc.PickUpGrant(ctx, gs.Grant.ID)
		if err != nil {
			return nil, d.revoked(ctx, err)
		}
		if t.Pending {
			continue
		}
		lib, err := api.New(cfg.ServerURL, t.Token, d.HTTP)
		if err != nil {
			return nil, err
		}
		return &Grant{ID: gs.Grant.ID, MachineID: cfg.MachineID, Library: lib, machine: mc}, nil
	}
}

// SwitchResult is what a switch-over did.
type SwitchResult struct {
	Sync *SyncResult // both applies together
	// Retired are the retirements' outcomes, including those not attempted because their replacement failed.
	Retired []apply.Outcome
	// Kept are retirements left in place (changed since the import, or quiver's rendering differs); they've left
	// the pending takeover, so they're reported once.
	Kept []apply.Outcome
	// Duplicates are kept instructions files: their tool now reads quiver's instructions and the file.
	Duplicates []string
	// Pending: some items failed and stay in the journal for the next sync.
	Pending bool
}

// WithoutDeferred is p without the OpenCode AGENTS.md placeholder when t retires ~/.claude/CLAUDE.md: the
// placeholder only keeps OpenCode from also reading CLAUDE.md, so it's planned again after the retirement (and
// written only if CLAUDE.md is kept).
func WithoutDeferred(p *apply.Plan, t *importer.Takeover) *apply.Plan {
	if t == nil || !t.RetiresClaudeMD() {
		return p
	}
	q := *p
	q.Changes = nil
	for _, c := range p.Changes {
		if c.Target == manifest.TargetOpenCode && c.Item.Label == targetkit.OpenCodePlaceholderLabel && c.Action.Writes() {
			continue
		}
		q.Changes = append(q.Changes, c)
	}
	return &q
}

// SwitchOver is the sync that follows an import. In this order: it applies p (the plan shown to the user, made
// with e, minus a deferred placeholder) with opts, so quiver's managed files are written first; then it retires
// what import took over, but only entries whose replacing target applied without an error, each checked against
// quiver's rendering (importer.Takeover.Retirements) and kept in the restore record; then it plans again and
// applies, for what depends on the retirements (the OpenCode placeholder). A failed apply retires nothing it
// would have replaced. The adopted originals are kept in the restore record too.
//
// Afterwards the journal's pending takeover holds only what failed; retirements left in place are reported once
// (Kept, Duplicates) and dropped.
func (d *Deps) SwitchOver(ctx context.Context, f *Fetched, e *apply.Engine, p *apply.Plan, t *importer.Takeover, opts apply.Options) (*SwitchResult, error) {
	originals, err := d.Originals()
	if err != nil {
		return nil, err
	}
	if err := d.Paths.Ensure(); err != nil {
		return nil, err
	}
	// The adopted paths are replaced inside the apply: keep a copy of each first, recorded once it's replaced.
	staging, err := os.MkdirTemp(d.Paths.StateDir, ".adopt-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	staged := map[string]string{}
	for i, path := range t.Adopt {
		if _, err := os.Lstat(path); err != nil {
			continue
		}
		dst := filepath.Join(staging, strconv.Itoa(i))
		if err := fsx.CopyTree(path, dst); err != nil {
			return nil, fmt.Errorf("keeping the original of %s: %w", path, err)
		}
		staged[filepath.Clean(path)] = dst
	}

	e.ShareBackups = true
	res1, err := e.Apply(ctx, WithoutDeferred(p, t), opts)
	if err != nil {
		return nil, err
	}
	failed := map[string]bool{}
	adoptFailed := map[string]bool{}
	for _, o := range res1.Outcomes {
		if o.Err != nil {
			failed[o.Change.Target] = true
		}
		src, ok := staged[filepath.Clean(o.Change.Item.Path)]
		if !ok || o.Change.Action != apply.ActionAdopt {
			continue
		}
		switch {
		case o.Err != nil:
			adoptFailed[filepath.Clean(o.Change.Item.Path)] = true
		case o.Done:
			if err := originals.Keep(importer.Original{Path: o.Change.Item.Path, Kind: originalKind(src), Action: "adopt",
				Target: o.Change.Target}, src); err != nil {
				return nil, err
			}
		}
	}

	out := &SwitchResult{}
	var todo []importer.RetireEntry
	for _, re := range t.Retire {
		if failed[re.ReplacedBy] {
			out.Retired = append(out.Retired, apply.Outcome{
				Change: apply.Change{Action: apply.ActionRetire, Target: re.Target, Item: apply.Item{Path: re.Path, Label: re.Label}},
				Err:    fmt.Errorf("%s: not retired, because quiver's %s files didn't apply; it stays as it is", apply.Tilde(d.Paths.Home, re.Path), re.ReplacedBy),
			})
			continue
		}
		todo = append(todo, re)
	}
	env := apply.Env{Paths: d.Paths, Manifest: f.Manifest, Blobs: d.blobs()}
	render, preserve := d.retirementFuncs(env, originals)
	sub := &importer.Takeover{Profile: t.Profile, Retire: todo}
	retired, err := e.Retire(ctx, sub.Retirements(render, preserve))
	out.Retired = append(out.Retired, retired...)
	if err != nil {
		return out, err
	}

	pp, err := d.planWith(ctx, e, f, PlanOptions{})
	if err != nil {
		return out, err
	}
	res2, err := e.Apply(ctx, pp, opts)
	if err != nil {
		return out, err
	}
	res := &apply.Result{Outcomes: append(res1.Outcomes, res2.Outcomes...), BackupDir: res1.BackupDir,
		PrunedBackups: append(res1.PrunedBackups, res2.PrunedBackups...), AppliedRevision: res2.AppliedRevision}
	if res.BackupDir == "" {
		res.BackupDir = res2.BackupDir
	}
	out.Sync = &SyncResult{Result: res}
	if err := d.report(ctx, f, out.Sync); err != nil {
		return out, err
	}

	// What's left for the next sync: only what failed.
	kept := []importer.RetireEntry{}
	left := &importer.Takeover{Profile: t.Profile, Adopt: []string{}, Retire: []importer.RetireEntry{}}
	for _, path := range t.Adopt {
		if adoptFailed[filepath.Clean(path)] {
			left.Adopt = append(left.Adopt, path)
		}
	}
	for i, o := range out.Retired {
		switch {
		case o.Err != nil:
			left.Retire = append(left.Retire, retireEntryFor(t, o.Change.Item.Path))
		case !o.Done:
			out.Kept = append(out.Kept, out.Retired[i])
			re := retireEntryFor(t, o.Change.Item.Path)
			kept = append(kept, re)
			if re.Kind == "file" {
				out.Duplicates = append(out.Duplicates, re.Path)
			}
		}
	}
	j, err := d.Journal()
	if err != nil {
		return out, err
	}
	j.Pending = nil
	if len(left.Adopt)+len(left.Retire) > 0 {
		j.Pending, out.Pending = left, true
	}
	// Retirements left in place are recorded too: doctor warns about them until their path is gone.
	for _, re := range kept {
		j.PutKept(re)
	}
	if err := d.SaveJournal(j); err != nil {
		return out, fmt.Errorf("the switch-over went through, but import.json couldn't be updated: %w", err)
	}
	return out, nil
}

// retirementFuncs are the render and preserve closures a switch-over's (and doctor's) retirements use:
// render renders a tool's instructions from env; preserve keeps each original in the restore record before
// it goes (src is the path renamed aside; original is Codex's AGENTS.md without quiver's block, nil otherwise).
func (d *Deps) retirementFuncs(env apply.Env, originals *importer.Originals) (render func(target string) ([]byte, error), preserve func(re importer.RetireEntry, src string, original []byte) error) {
	render = func(target string) ([]byte, error) { return targetkit.RenderInstructions(env, target) }
	preserve = func(re importer.RetireEntry, src string, original []byte) error {
		o := importer.Original{Path: re.Path, Kind: re.Kind, Action: "retire", Target: re.Target, Hash: re.Hash}
		if original != nil {
			mode := os.FileMode(0o644)
			if fi, err := os.Stat(src); err == nil {
				mode = fi.Mode()
			}
			return originals.KeepBytes(o, original, mode)
		}
		return originals.Keep(o, src)
	}
	return render, preserve
}

// originalKind names what's at path as the restore record does: file, skill (a directory) or link.
func originalKind(path string) string {
	fi, err := os.Lstat(path)
	switch {
	case err != nil:
		return "file"
	case fi.Mode()&os.ModeSymlink != 0:
		return "link"
	case fi.IsDir():
		return "skill"
	}
	return "file"
}

func retireEntryFor(t *importer.Takeover, path string) importer.RetireEntry {
	for _, re := range t.Retire {
		if filepath.Clean(re.Path) == filepath.Clean(path) {
			return re
		}
	}
	return importer.RetireEntry{Path: path}
}

// ErrNoPending means there's no import waiting for its switch-over.
var ErrNoPending = errors.New("no import is waiting to be switched over")
