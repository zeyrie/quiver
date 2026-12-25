package machine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zeyrie/quiver/internal/client/api"
	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// ImportPlan scans this machine for `quiver import`. It needs no enrollment and contacts no server.
func (d *Deps) ImportPlan() (*importer.Plan, error) {
	return importer.NewPlan(targetkit.For(d.Paths), d.Paths)
}

// Journal reads import.json from the state directory.
func (d *Deps) Journal() (*importer.Journal, error) { return importer.LoadJournal(d.Paths.StateDir) }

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

// SwitchOver is the sync that follows an import: it retires what import took over (backing it up), plans again
// against the disk as it is then, and applies that plan with opts (import confirms adopts only for the imported
// paths). preview is the engine of the plan shown to the user, made before anything was retired: it holds the
// target roots, and its backup directory takes every backup of the switch-over. The journal's pending takeover is
// cleared once everything went through.
func (d *Deps) SwitchOver(ctx context.Context, f *Fetched, preview *apply.Engine, t *importer.Takeover, opts apply.Options) ([]apply.Outcome, *SyncResult, error) {
	retired, err := preview.Retire(ctx, t.Retirements())
	if err != nil {
		return retired, nil, err
	}
	// Planned again with the preview's engine, so the apply backs up into the same directory as the retirements.
	pp, err := d.planWith(ctx, preview, f, PlanOptions{})
	if err != nil {
		return retired, nil, err
	}
	sr, err := d.Apply(ctx, f, preview, pp, opts)
	if err != nil {
		return retired, sr, err
	}
	failed := false
	for _, o := range retired {
		failed = failed || o.Err != nil || !o.Done
	}
	if !failed && len(sr.Result.Errors()) == 0 {
		j, err := d.Journal()
		if err == nil && j.Pending != nil {
			j.Pending = nil
			err = d.SaveJournal(j)
		}
		if err != nil {
			return retired, sr, fmt.Errorf("the switch-over went through, but import.json couldn't be updated: %w", err)
		}
	}
	return retired, sr, nil
}

// ErrNoPending means there's no import waiting for its switch-over.
var ErrNoPending = errors.New("no import is waiting to be switched over")
