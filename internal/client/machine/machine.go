// Package machine is what the CLI commands do: enroll, sync (fetch → blobs → plan → apply → report),
// status, unenroll and the revoked-machine wipe. It ties the API client, keychain, blob cache and apply engine
// together; cmd/quiver only parses flags and prints.
package machine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"time"

	"github.com/zeyrie/gokit/clock"

	"github.com/zeyrie/quiver/internal/client/api"
	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/blobcache"
	"github.com/zeyrie/quiver/internal/client/config"
	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/keychain"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/paths"
	"github.com/zeyrie/quiver/internal/client/targets"
)

// Deps are the machine's dependencies; tests swap the keychain, HTTP client, targets and clock.
type Deps struct {
	Paths    paths.Paths
	Keychain keychain.Store
	HTTP     *http.Client // nil = default client
	Targets  []apply.Target
	Clock    clock.Clock
	// LookPath finds tool binaries on PATH for target detection; nil = exec.LookPath. Tests in a sandbox
	// pass one that finds nothing, so detection depends only on the fake home's directories.
	LookPath func(string) (string, error)
	// OnRevoked hooks run after the revoked-machine wipe (later issues clean up, e.g., managed MCP entries).
	OnRevoked []func(context.Context) error
	// AfterRetireRename and AfterRetireLeave are the engine's crash hooks, for tests (apply.Engine).
	AfterRetireRename, AfterRetireLeave func(aside string)
}

func (d *Deps) clock() clock.Clock {
	if d.Clock == nil {
		return clock.System{}
	}
	return d.Clock
}

// ErrNotEnrolled means there's no enrollment on this machine.
var ErrNotEnrolled = errors.New("this machine isn't enrolled; run quiver enroll <server-url>")

// RevokedError is returned after the server said the machine is revoked and quiver wiped its credentials.
type RevokedError struct{ WipeErr error }

func (e *RevokedError) Error() string {
	msg := "this machine was revoked in the console. Quiver removed its keychain items and secret files"
	if e.WipeErr != nil {
		msg += fmt.Sprintf(" (some of the cleanup failed: %v)", e.WipeErr)
	}
	return msg + ". Files quiver wrote for your agent tools are still there; run quiver enroll to set this machine up again"
}

func (e *RevokedError) Unwrap() error { return api.ErrMachineRevoked }

// loadEnrollment reads config.toml and the machine token.
func (d *Deps) loadEnrollment() (config.Config, string, error) {
	cfg, err := config.Load(d.Paths.ConfigFile())
	if errors.Is(err, config.ErrNotFound) || (err == nil && !cfg.Enrolled()) {
		return cfg, "", ErrNotEnrolled
	}
	if err != nil {
		return cfg, "", err
	}
	tok, err := d.Keychain.Get(keychain.AccountMachineToken)
	if errors.Is(err, keychain.ErrNotFound) {
		return cfg, "", fmt.Errorf("the machine token is missing from the keychain (%s); run quiver unenroll, then enroll again", d.Keychain.Kind())
	}
	if err != nil {
		return cfg, "", err
	}
	return cfg, string(tok), nil
}

func (d *Deps) client(cfg config.Config, token string) (*api.Client, error) {
	return api.New(cfg.ServerURL, token, d.HTTP)
}

func (d *Deps) engine() *apply.Engine {
	e := apply.New(d.Paths)
	e.Clock = d.clock()
	e.AfterRetireRename, e.AfterRetireLeave = d.AfterRetireRename, d.AfterRetireLeave
	return e
}

func (d *Deps) targets() []apply.Target {
	if d.Targets != nil {
		return d.Targets
	}
	return targets.All()
}

// WipeRevoked removes quiver's credentials and secret material after the server reported the machine revoked:
// every keychain item, the secrets directory (~/.local/share/quiver/secrets/), the machine ID in config.toml, and
// the cached manifest. Files written for agent tools stay (they hold no secrets); the OnRevoked hooks handle
// anything else.
func (d *Deps) WipeRevoked(ctx context.Context) error {
	var errs []error
	if err := keychain.Wipe(d.Keychain); err != nil {
		errs = append(errs, fmt.Errorf("keychain: %w", err))
	}
	if err := fsx.RemoveAll(d.Paths.Secrets()); err != nil {
		errs = append(errs, fmt.Errorf("secrets: %w", err))
	}
	if err := removeIfExists(d.Paths.Manifest()); err != nil {
		errs = append(errs, err)
	}
	if err := importer.RemoveJournal(d.Paths.StateDir); err != nil {
		errs = append(errs, err)
	}
	if cfg, err := config.Load(d.Paths.ConfigFile()); err == nil {
		cfg.MachineID = ""
		if err := config.Save(d.Paths.ConfigFile(), cfg); err != nil {
			errs = append(errs, err)
		}
	}
	for _, h := range d.OnRevoked {
		if err := h(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func removeIfExists(path string) error {
	err := fsx.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// revoked converts api.ErrMachineRevoked into a wipe plus RevokedError.
func (d *Deps) revoked(ctx context.Context, err error) error {
	if !errors.Is(err, api.ErrMachineRevoked) {
		return err
	}
	return &RevokedError{WipeErr: d.WipeRevoked(ctx)}
}

// Lock serialises commands that change the machine (a manual sync and the background agent). Take it
// before fetching and hold it until the apply is done.
func (d *Deps) Lock() (func(), error) {
	if err := d.Paths.Ensure(); err != nil {
		return nil, err
	}
	unlock, err := fsx.Lock(d.Paths.Lock())
	if errors.Is(err, fsx.ErrLocked) {
		return nil, errors.New("another quiver sync is running on this machine; try again when it's done")
	}
	return unlock, err
}

// lockOnly takes the sync lock without Paths.Ensure: doctor --fix may write, but it runs before the permission
// check and must not tighten quiver's directories behind its back. It creates sync.lock (0600) if missing.
func (d *Deps) lockOnly() (func(), error) {
	unlock, err := fsx.Lock(d.Paths.Lock())
	if errors.Is(err, fsx.ErrLocked) {
		return nil, fmt.Errorf("another quiver sync is running on this machine; try again when it's done: %w", err)
	}
	return unlock, err
}

// lockHeld reports whether another process holds the sync lock now, without creating sync.lock (doctor
// without --fix writes nothing).
func (d *Deps) lockHeld() (bool, error) {
	return fsx.LockHeld(d.Paths.Lock())
}

// fileExists reports whether path exists.
func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// blobs returns the blob cache.
func (d *Deps) blobs() *blobcache.Cache { return blobcache.New(d.Paths.BlobStore()) }

// ManifestSource says where a sync's manifest came from.
type ManifestSource string

// Sources.
const (
	SourceServer      ManifestSource = "server"       // fetched now
	SourceNotModified ManifestSource = "not-modified" // the server said the cached copy is current (304)
	SourceCache       ManifestSource = "cache"        // the server couldn't be reached; the cached copy
)

// Fetched is a manifest ready to plan against.
type Fetched struct {
	Manifest   *manifest.Manifest
	Source     ManifestSource
	FetchedAt  time.Time // when the manifest was fetched from the server
	Downloaded int       // blobs downloaded
	OfflineErr error     // why the server couldn't be reached (SourceCache)
	client     *api.Client
}
