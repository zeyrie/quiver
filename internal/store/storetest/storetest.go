// Package storetest gives integration tests their own fresh, fully migrated database, cloned from a template
// with gokit's pgtest.
//
// Tests connect to the Postgres in QUIVER_TEST_DATABASE_URL (`task test` sets it; `task db:up` starts the
// container). Without it they are skipped, so `go test ./...` works without a database.
package storetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"runtime/debug"
	"strconv"
	"testing"

	"github.com/zeyrie/gokit/pgtest"

	"github.com/zeyrie/quiver/internal/store"
)

// EnvVar names the connection string of a role that may create databases.
const EnvVar = "QUIVER_TEST_DATABASE_URL"

// maxConnsPerTest keeps parallel tests within Postgres' connection limit.
const maxConnsPerTest = 4

// URL returns the connection URL of a fresh, migrated database that is dropped when the test ends.
func URL(t testing.TB) string {
	t.Helper()
	admin := os.Getenv(EnvVar)
	if admin == "" {
		t.Skipf("%s not set; skipping integration test (run it with `task test`)", EnvVar)
	}
	return pgtest.New(t, pgtest.Options{
		AdminURL: admin,
		Prefix:   "quiver",
		Version:  schemaVersion(t),
		Migrate:  migrate,
	})
}

// New returns a store on a fresh, migrated database that is dropped when the test ends.
func New(t testing.TB) *store.Store {
	t.Helper()
	return NewWithConns(t, maxConnsPerTest)
}

// NewWithConns is New with a pool of up to conns connections, for tests that run transactions concurrently.
func NewWithConns(t testing.TB, conns int) *store.Store {
	t.Helper()
	pool, err := store.Open(context.Background(), withMaxConns(t, URL(t), conns))
	if err != nil {
		t.Fatalf("storetest: open: %v", err)
	}
	t.Cleanup(pool.Close) // runs before pgtest drops the database
	s, err := store.New(pool)
	if err != nil {
		t.Fatalf("storetest: %v", err)
	}
	return s
}

func migrate(ctx context.Context, dbURL string) error {
	pool, err := store.Open(ctx, dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	return store.Migrate(ctx, pool, slog.New(slog.DiscardHandler))
}

// schemaVersion changes whenever a migration file or the River version changes, so the template is rebuilt.
func schemaVersion(t testing.TB) string {
	t.Helper()
	h := sha256.New()
	files := store.MigrationFiles()
	err := fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(files, path)
		if err != nil {
			return err
		}
		_, _ = h.Write([]byte(path))
		_, _ = h.Write(b)
		return nil
	})
	if err != nil {
		t.Fatalf("storetest: hash migrations: %v", err)
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/riverqueue/river" {
				_, _ = h.Write([]byte(dep.Version))
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func withMaxConns(t testing.TB, rawURL string, maxConns int) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("storetest: %v", err)
	}
	q := u.Query()
	q.Set("pool_max_conns", strconv.Itoa(maxConns))
	u.RawQuery = q.Encode()
	return u.String()
}
