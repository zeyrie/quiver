package machine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zeyrie/quiver/internal/client/api"
	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/config"
	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/identity"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/keychain"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets"
)

// EnrollOptions configure an enrollment.
type EnrollOptions struct {
	ServerURL string
	Label     string
	Profile   string
	Hostname  string
	Platform  string
	// OnCode is called once the server has issued the user code, to show it (and open the browser).
	OnCode func(api.EnrollResponse)
	// Wait sleeps between polls; tests make it instant. nil = real sleep honouring ctx.
	Wait func(ctx context.Context, d time.Duration) error
}

// Enrollment defaults (docs/05: requests expire after 10 minutes; RFC 8628: 5 s interval, +5 s on slow_down).
const (
	defaultInterval = 5 * time.Second
	defaultExpiry   = 10 * time.Minute
	slowDownStep    = 5 * time.Second
)

// ErrKeyExists means a machine key is already in the keychain (from an earlier or interrupted enrollment);
// quiver never overwrites it.
var ErrKeyExists = errors.New("a machine key from an earlier enrollment is still in the keychain; run quiver unenroll to remove it, then enroll again")

// ErrAlreadyEnrolled means the machine is enrolled already.
var ErrAlreadyEnrolled = errors.New("this machine is already enrolled; run quiver unenroll first to enroll it again")

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Enroll runs the device flow (docs/05, "Enrollment"): generate the key pair, request enrollment, show the
// code, poll until approved, store the machine token in the keychain and the server URL and machine ID in
// config.toml.
func (d *Deps) Enroll(ctx context.Context, o EnrollOptions) (config.Config, error) {
	c, err := api.New(o.ServerURL, "", d.HTTP)
	if err != nil {
		return config.Config{}, err
	}
	// Refuse whenever there's an enrollment, even a broken one (token missing): enrolling again would replace
	// the machine key the server knows. unenroll first.
	if cfg, err := config.Load(d.Paths.ConfigFile()); err == nil && cfg.Enrolled() {
		return cfg, ErrAlreadyEnrolled
	} else if err != nil && !errors.Is(err, config.ErrNotFound) {
		return config.Config{}, err
	}
	unlock, err := d.Lock()
	if err != nil {
		return config.Config{}, err
	}
	defer unlock()
	switch _, err := d.Keychain.Get(keychain.AccountMachineKey); {
	case err == nil:
		return config.Config{}, ErrKeyExists
	case !errors.Is(err, keychain.ErrNotFound):
		return config.Config{}, fmt.Errorf("checking the keychain for an existing machine key: %w", err)
	}
	wait := o.Wait
	if wait == nil {
		wait = sleep
	}

	pub, err := identity.Generate(d.Keychain)
	if err != nil {
		return config.Config{}, fmt.Errorf("creating the machine key: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = d.Keychain.Delete(keychain.AccountMachineKey)
		}
	}()

	er, err := c.Enroll(ctx, api.EnrollRequest{
		PublicKey: identity.EncodePublic(pub), Platform: o.Platform, Hostname: o.Hostname, Label: o.Label, Profile: o.Profile,
	})
	if err != nil {
		return config.Config{}, err
	}
	if o.OnCode != nil {
		o.OnCode(*er)
	}
	interval := time.Duration(er.Interval) * time.Second
	if interval <= 0 {
		interval = defaultInterval
	}
	expiry := time.Duration(er.ExpiresIn) * time.Second
	if expiry <= 0 {
		expiry = defaultExpiry
	}
	// The deadline counts poll waits rather than wall time, so tests with an instant Wait behave the same.
	var waited time.Duration
	for {
		if waited >= expiry {
			return config.Config{}, api.ErrEnrollExpired
		}
		if err := wait(ctx, interval); err != nil {
			return config.Config{}, err
		}
		waited += interval
		r, err := c.Poll(ctx, er.DeviceCode)
		if err != nil {
			return config.Config{}, err
		}
		if r.SlowDown {
			interval += slowDownStep
		}
		if r.Pending {
			continue
		}
		if err := d.Keychain.Set(keychain.AccountMachineToken, []byte(r.Token)); err != nil {
			return config.Config{}, fmt.Errorf("storing the machine token: %w", err)
		}
		cfg := config.Config{
			ServerURL: c.BaseURL(), MachineID: r.MachineID, Label: o.Label, Profile: o.Profile,
			Account: r.Account.Username, AccountName: r.Account.DisplayName,
		}
		if err := config.Save(d.Paths.ConfigFile(), cfg); err != nil {
			_ = d.Keychain.Delete(keychain.AccountMachineToken)
			return config.Config{}, err
		}
		ok = true
		return cfg, nil
	}
}

// UnenrollResult says what unenroll did.
type UnenrollResult struct {
	Removed *apply.Result // files quiver wrote that were removed (nil with keep-files)
	// Revoked: the server revoked this machine's token now, or had revoked it already (AlreadyRevoked).
	Revoked, AlreadyRevoked bool
	// NotEnrolled: there was no enrollment on this machine (no config.toml, or one that isn't enrolled), so
	// there was nothing to revoke on the server. RevokeErr is nil then.
	NotEnrolled bool
	// RevokeErr says why the server couldn't be told (offline, an error, a missing token); nil when Revoked or
	// NotEnrolled.
	RevokeErr error
}

// Unenroll removes the machine's credentials (keychain items, secret files, config.toml, the cached
// manifest) and, unless keepFiles, everything quiver wrote (backed up like any removal). The server is told
// first, so the token stops working; offline, the console has to revoke it. The files are removed first: a
// removal error leaves the credentials and the server state as they were, so a retry works.
func (d *Deps) Unenroll(ctx context.Context, keepFiles bool) (*UnenrollResult, error) {
	out := &UnenrollResult{}
	if !keepFiles {
		e := d.engine()
		env := apply.Env{Paths: d.Paths, Manifest: &manifest.Manifest{}, Blobs: d.blobs()}
		p, err := e.Plan(ctx, env, d.targets(), nil)
		if err != nil {
			return nil, err
		}
		res, err := e.Apply(ctx, p, apply.Options{})
		if err != nil {
			return nil, err
		}
		out.Removed = res
		if errs := res.Errors(); len(errs) > 0 {
			return out, fmt.Errorf("%d items couldn't be removed; credentials were left in place so you can retry: %w", len(errs), errs[0].Err)
		}
	}
	d.revokeOnServer(ctx, out)
	var errs []error
	if err := keychain.Wipe(d.Keychain); err != nil {
		errs = append(errs, err)
	}
	if err := fsx.RemoveAll(d.Paths.Secrets()); err != nil {
		errs = append(errs, err)
	}
	for _, p := range []string{d.Paths.ConfigFile(), d.Paths.Manifest()} {
		if err := removeIfExists(p); err != nil {
			errs = append(errs, err)
		}
	}
	// The import journal belongs to this enrollment; the restore record (originals) stays for RestoreOriginals.
	if err := importer.RemoveJournal(d.Paths.StateDir); err != nil {
		errs = append(errs, err)
	}
	return out, errors.Join(errs...)
}

// Enrolled reports whether this machine has an enrollment: a config.toml that is enrolled. A missing token in
// the keychain still counts (the machine may be active on the server).
func (d *Deps) Enrolled() bool {
	cfg, err := config.Load(d.Paths.ConfigFile())
	return err == nil && cfg.Enrolled()
}

// revokeOnServer tells the server this machine revoked itself (DELETE /machines/me), before its token is wiped:
// Revoked when the server revoked it now, AlreadyRevoked when it had revoked it already (both true); NotEnrolled
// when there was no enrollment to revoke (nothing to tell the server); else RevokeErr says why not (offline, an
// error, a missing token). The error never holds the token: api errors don't carry it. An already-revoked answer
// is not the revoked-machine wipe: the local unenroll goes on.
func (d *Deps) revokeOnServer(ctx context.Context, out *UnenrollResult) {
	cfg, tok, err := d.loadEnrollment()
	if errors.Is(err, ErrNotEnrolled) {
		out.NotEnrolled = true
		return
	}
	if err != nil {
		out.RevokeErr = err
		return
	}
	c, err := d.client(cfg, tok)
	if err != nil {
		out.RevokeErr = err
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	switch err := c.RevokeSelf(ctx); {
	case err == nil:
		out.Revoked = true
	case errors.Is(err, api.ErrMachineRevoked):
		out.Revoked, out.AlreadyRevoked = true, true
	default:
		out.RevokeErr = err
	}
}

// Status is what `quiver status` shows.
type Status struct {
	Enrolled        bool
	ServerURL       string
	Account         api.Account // empty when enrolled by an older version
	MachineID       string
	Profile         string
	Keychain        string
	TokenPresent    bool
	AppliedRevision int64
	LastSync        time.Time
	Syncs           int
	ManagedItems    int
	CachedRevision  int64
	CachedAt        time.Time
	Plan            *apply.Plan // pending changes against the cached manifest (nil without one)
	PlanErr         error
	Targets         []targets.Decision // which targets run on this machine, and why
	TargetsErr      error
	Restorable      int // originals quiver import took over that unenroll can put back
}

// Status reads config, state and the cached manifest and plans against it. It doesn't contact the server.
func (d *Deps) Status(ctx context.Context) (*Status, error) {
	s := &Status{Keychain: d.Keychain.Kind()}
	cfg, err := config.Load(d.Paths.ConfigFile())
	if err != nil && !errors.Is(err, config.ErrNotFound) {
		return nil, err
	}
	s.ServerURL, s.MachineID, s.Enrolled = cfg.ServerURL, cfg.MachineID, cfg.Enrolled()
	s.Account = api.Account{Username: cfg.Account, DisplayName: cfg.AccountName}
	if _, err := d.Keychain.Get(keychain.AccountMachineToken); err == nil {
		s.TokenPresent = true
	}
	st, err := apply.LoadState(d.Paths.StateFile())
	if err != nil {
		return nil, err
	}
	s.AppliedRevision, s.LastSync, s.Syncs, s.ManagedItems = st.AppliedRevision, st.LastSync, st.Syncs, len(st.Items)
	if o, err := d.Originals(); err == nil {
		s.Restorable = len(o.Items)
	}
	f, err := d.CachedManifest()
	if err != nil {
		if !errors.Is(err, manifest.ErrNoManifest) {
			s.PlanErr = err
		}
		return s, nil
	}
	s.CachedRevision, s.CachedAt, s.Profile = f.Manifest.Revision, f.FetchedAt, f.Manifest.Profile
	if dec, err := d.Decisions(f.Manifest); err != nil {
		s.TargetsErr = err
	} else {
		s.Targets = dec
	}
	if fileExists(d.Paths.BlobStore()) {
		if _, p, err := d.Plan(ctx, f, PlanOptions{}); err != nil {
			s.PlanErr = err
		} else {
			s.Plan = p
		}
	}
	return s, nil
}
