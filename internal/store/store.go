// Package store owns database access: the connection pool, transactions, migrations and the sqlc-generated
// queries in store/db. Only domain packages change data, and every change runs in InTx together with its
// event (internal/events).
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/zeyrie/quiver/internal/store/db"
)

// Store bundles the pool with a non-transactional query handle.
type Store struct {
	Pool *pgxpool.Pool
	Q    *db.Queries

	jobs *river.Client[pgx.Tx] // insert-only; internal/jobs works the jobs
}

// Tx is a transaction-scoped handle for queries and background jobs. Only InTx creates one, so code that takes
// a Tx (such as events.Recorder.Append) can only run inside a transaction.
type Tx struct {
	q    *db.Queries
	raw  pgx.Tx
	jobs *river.Client[pgx.Tx]
}

// Queries returns the queries bound to the transaction.
func (tx Tx) Queries() *db.Queries { return tx.q }

// EnqueueJob adds a background job that exists only if the transaction commits, and can't start before then.
func (tx Tx) EnqueueJob(ctx context.Context, job river.JobArgs) error {
	if _, err := tx.jobs.InsertTx(ctx, tx.raw, job, nil); err != nil {
		return fmt.Errorf("store: enqueue %s job: %w", job.Kind(), err)
	}
	return nil
}

// Open creates a connection pool and checks that the database answers.
func Open(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		// pgx's parse errors can repeat the URL, password included.
		return nil, errors.New("store: QUIVER_DATABASE_URL is not a valid Postgres connection string")
	}
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.AfterConnect = readTimesAsUTC

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: create pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: ping database: %w", err)
	}
	return pool, nil
}

// readTimesAsUTC keeps the database server's time zone out of everything read from it.
func readTimesAsUTC(_ context.Context, conn *pgx.Conn) error {
	conn.TypeMap().RegisterType(&pgtype.Type{
		Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC},
	})
	return nil
}

// New wraps an open pool.
func New(pool *pgxpool.Pool) (*Store, error) {
	jobs, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		return nil, fmt.Errorf("store: create job client: %w", err)
	}
	return &Store{Pool: pool, Q: db.New(pool), jobs: jobs}, nil
}

// Ping checks that the database answers.
func (s *Store) Ping(ctx context.Context) error {
	_, err := s.Q.Ping(ctx)
	return err
}

// writeTx is the isolation of InTx, stated explicitly so a changed server default can't change it. Sign-in
// (internal/auth) relies on READ COMMITTED: it takes row locks (the user first, then the link or session) and every
// statement after a lock sees what the previous holder committed, which keeps single-use links and codes, TOTP
// replay protection and lockout counters exact under concurrency.
var writeTx = pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite}

// InTx runs fn inside a READ COMMITTED read-write transaction, committing on success and rolling back on error or
// panic.
func (s *Store) InTx(ctx context.Context, fn func(tx Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.Pool, writeTx, func(raw pgx.Tx) error {
		return fn(Tx{q: s.Q.WithTx(raw), raw: raw, jobs: s.jobs})
	})
}

// InReadTx runs fn inside a REPEATABLE READ, READ ONLY transaction: every query in fn sees the same snapshot.
func (s *Store) InReadTx(ctx context.Context, fn func(q *db.Queries) error) error {
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	return pgx.BeginTxFunc(ctx, s.Pool, opts, func(raw pgx.Tx) error {
		return fn(s.Q.WithTx(raw))
	})
}

// InTxValue is InTx for a transaction that returns a value. On error it returns the zero value.
func InTxValue[T any](ctx context.Context, s *Store, fn func(tx Tx) (T, error)) (T, error) {
	var value T
	err := s.InTx(ctx, func(tx Tx) error {
		var err error
		value, err = fn(tx)
		return err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return value, nil
}
