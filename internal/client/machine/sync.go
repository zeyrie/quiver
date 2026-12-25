package machine

import (
	"context"
	"errors"
	"fmt"
	"os/exec"

	"github.com/zeyrie/quiver/internal/client/api"
	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/blobcache"
	"github.com/zeyrie/quiver/internal/client/config"
	"github.com/zeyrie/quiver/internal/client/doctor"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/version"
)

// Fetch gets the manifest (If-None-Match with the cached ETag; the cached copy when the server can't be
// reached) and every blob it needs. A revoked machine is wiped and RevokedError returned.
func (d *Deps) Fetch(ctx context.Context) (*Fetched, error) {
	return d.fetch(ctx, true)
}

// fetch is Fetch with ensure choosing whether Paths.Ensure runs first: doctor leaves the layout alone (it
// must not chmod quiver's directories before checking their permissions).
func (d *Deps) fetch(ctx context.Context, ensure bool) (*Fetched, error) {
	cfg, token, err := d.loadEnrollment()
	if err != nil {
		return nil, err
	}
	if ensure {
		if err := d.Paths.Ensure(); err != nil {
			return nil, err
		}
	}
	c, err := d.client(cfg, token)
	if err != nil {
		return nil, err
	}
	cached, cachedM, cacheErr := manifest.LoadCache(d.Paths.Manifest())
	etag := ""
	if cacheErr == nil {
		etag = cached.ETag
	}

	f := &Fetched{client: c}
	res, err := c.Manifest(ctx, etag)
	switch {
	case err == nil && res.NotModified && cacheErr == nil:
		f.Manifest, f.Source, f.FetchedAt = cachedM, SourceNotModified, cached.FetchedAt
	case err == nil && res.NotModified:
		// 304 without a usable cache: ask again without the ETag.
		if res, err = c.Manifest(ctx, ""); err != nil {
			return nil, d.revoked(ctx, err)
		}
		fallthrough
	case err == nil:
		m, perr := manifest.Parse(res.Body)
		if perr != nil {
			return nil, perr
		}
		now := d.clock().Now()
		if err := manifest.SaveCache(d.Paths.Manifest(), manifest.Cached{ETag: res.ETag, FetchedAt: now, Manifest: res.Body}); err != nil {
			return nil, err
		}
		f.Manifest, f.Source, f.FetchedAt = m, SourceServer, now
	case api.IsOffline(err):
		if cacheErr != nil {
			return nil, fmt.Errorf("%w, and there's no cached manifest to fall back to", err)
		}
		f.Manifest, f.Source, f.FetchedAt, f.OfflineErr = cachedM, SourceCache, cached.FetchedAt, err
		f.client = nil
	default:
		return nil, d.revoked(ctx, err)
	}

	var fetcher blobcache.Fetcher
	if f.client != nil {
		fetcher = f.client
	}
	n, err := d.blobs().Fetch(ctx, f.Manifest, fetcher)
	if err != nil {
		return nil, d.revoked(ctx, err)
	}
	f.Downloaded = n
	return f, nil
}

// CachedManifest returns the cached manifest without contacting the server (for status).
func (d *Deps) CachedManifest() (*Fetched, error) {
	cached, m, err := manifest.LoadCache(d.Paths.Manifest())
	if err != nil {
		return nil, err
	}
	return &Fetched{Manifest: m, Source: SourceCache, FetchedAt: cached.FetchedAt}, nil
}

// PlanOptions narrow a plan.
type PlanOptions struct {
	Only []string // sync --target
}

// Plan computes what applying f's manifest would change. It never writes.
func (d *Deps) Plan(ctx context.Context, f *Fetched, opts PlanOptions) (*apply.Engine, *apply.Plan, error) {
	e := d.engine()
	p, err := d.planWith(ctx, e, f, opts)
	if err != nil {
		return nil, nil, err
	}
	return e, p, nil
}

// planWith plans with engine e.
func (d *Deps) planWith(ctx context.Context, e *apply.Engine, f *Fetched, opts PlanOptions) (*apply.Plan, error) {
	e.Only = opts.Only
	env := apply.Env{Paths: d.Paths, Manifest: f.Manifest, Blobs: d.blobs()}
	decisions, err := d.Decisions(f.Manifest)
	if err != nil {
		return nil, err
	}
	return e.Plan(ctx, env, d.targets(), targets.Names(decisions))
}

// Decisions resolves which targets run on this machine for m: the profile's targets, the tools detected here
// and the [targets] override in config.toml (docs/05, "Which targets run").
func (d *Deps) Decisions(m *manifest.Manifest) ([]targets.Decision, error) {
	cfg, err := config.Load(d.Paths.ConfigFile())
	if err != nil && !errors.Is(err, config.ErrNotFound) {
		return nil, err
	}
	lookPath := d.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return targets.Resolve(m, targetkit.For(d.Paths), cfg.Targets, lookPath), nil
}

// SyncResult is a finished sync.
type SyncResult struct {
	Result    *apply.Result
	Reported  bool
	ReportErr error
}

// Apply applies a plan and reports the outcome to the server when it's reachable. The caller holds Lock.
func (d *Deps) Apply(ctx context.Context, f *Fetched, e *apply.Engine, p *apply.Plan, opts apply.Options) (*SyncResult, error) {
	res, err := e.Apply(ctx, p, opts)
	if err != nil {
		return nil, err
	}
	out := &SyncResult{Result: res}
	return out, d.report(ctx, f, out)
}

// report sends the result to the server when it's reachable; only a revoked machine is an error.
func (d *Deps) report(ctx context.Context, f *Fetched, out *SyncResult) error {
	if f.client != nil {
		local := d.localSkillIDs()
		rep := buildReport(d.Paths.Home, out.Result)
		rep.LocalSkills = local
		shortenHome(&rep, d.Paths.Home)
		boundReport(&rep)
		err := f.client.SendReport(ctx, rep)
		if errors.Is(err, api.ErrMachineRevoked) {
			return d.revoked(ctx, err)
		}
		out.Reported, out.ReportErr = err == nil, err
	}
	return nil
}

// localSkillIDs scans the tools' skill directories for the unmanaged skill IDs a report carries. A scan error
// sends an empty list.
func (d *Deps) localSkillIDs() []string {
	scan, err := importer.ScanSkills(targetkit.For(d.Paths), d.Paths)
	if err != nil {
		return []string{}
	}
	return doctor.LocalSkillIDs(scan)
}

func buildReport(home string, res *apply.Result) api.Report {
	item := func(o apply.Outcome) api.ReportItem {
		r := api.ReportItem{Target: o.Change.Target, Kind: string(o.Change.Item.Kind), Path: apply.Tilde(home, o.Change.Item.Path), KeyPath: o.Change.Item.KeyPath, Message: o.Note}
		if o.Err != nil {
			r.Message = o.Err.Error()
		}
		return r
	}
	rep := api.Report{
		AppliedRevision: res.AppliedRevision,
		CLIVersion:      version.Version,
		LocalSkills:     []string{}, // filled by the caller (localSkillIDs: unmanaged skills on disk)
		Doctor: api.ReportDoctor{
			Drift: []api.ReportItem{}, Conflicts: []api.ReportItem{}, Skipped: []api.ReportItem{}, Errors: []api.ReportItem{},
		},
	}
	for _, o := range res.Drift() {
		rep.Doctor.Drift = append(rep.Doctor.Drift, item(o))
	}
	for _, o := range res.Conflicts() {
		rep.Doctor.Conflicts = append(rep.Doctor.Conflicts, item(o))
	}
	for _, o := range res.Skipped() {
		rep.Doctor.Skipped = append(rep.Doctor.Skipped, item(o))
	}
	for _, o := range res.Errors() {
		rep.Doctor.Errors = append(rep.Doctor.Errors, item(o))
	}
	return rep
}
