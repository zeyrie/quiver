package store_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/storetest"
)

// Running the migrations again on a migrated database changes nothing and doesn't fail.
func TestMigrateIsIdempotent(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	for range 2 {
		if err := store.Migrate(ctx, s.Pool, slog.New(slog.DiscardHandler)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Ping(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateCreatesTables(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	for _, table := range []string{"events", "goose_db_version", "river_job", "river_leader", "river_queue", "river_migration"} {
		var exists bool
		if err := s.Pool.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", table).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Errorf("table %s is missing", table)
		}
	}
}

// Servers starting together each migrate; the advisory lock makes them take turns instead of failing.
func TestConcurrentMigrations(t *testing.T) {
	url := storetest.URL(t)
	ctx := context.Background()
	pool, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	errs := make(chan error, 3)
	for range cap(errs) {
		go func() { errs <- store.Migrate(ctx, pool, slog.New(slog.DiscardHandler)) }()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

// A job enqueued in a transaction exists only if the transaction commits.
func TestEnqueueJobFollowsTheTransaction(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	count := func() int {
		var n int
		if err := s.Pool.QueryRow(ctx, "SELECT count(*) FROM river_job WHERE kind = 'test_job'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	errRollback := errors.New("roll back")
	err := s.InTx(ctx, func(tx store.Tx) error {
		if err := tx.EnqueueJob(ctx, testJob{}); err != nil {
			return err
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("InTx = %v", err)
	}
	if n := count(); n != 0 {
		t.Fatalf("rolled-back job exists (%d)", n)
	}

	if err := s.InTx(ctx, func(tx store.Tx) error { return tx.EnqueueJob(ctx, testJob{}) }); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Fatalf("committed jobs = %d, want 1", n)
	}
}

type testJob struct{}

func (testJob) Kind() string { return "test_job" }
