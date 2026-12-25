// Package jobs works Quiver's background jobs with River.
//
// Jobs are added inside a store transaction (store.Tx.EnqueueJob), so they exist only if the change that needs
// them commits, or scheduled periodically. Client works them. The first kind is the daily machine maintenance
// (machines.go); source sync, update checks, blob GC and backups follow (docs/02-architecture.md).
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

const (
	// finishedJobRetention is how long completed, cancelled and discarded jobs stay in the table.
	finishedJobRetention = 24 * time.Hour
	// jobTimeout limits one attempt.
	jobTimeout = 5 * time.Minute
	// rescueAfter is when a job left running by a crashed server is tried again.
	rescueAfter = 10 * time.Minute
	// defaultMaxWorkers is how many jobs of the default queue run at once.
	defaultMaxWorkers = 5
)

// Workers is the set of job kinds the client works. Add registers one.
type Workers struct {
	river    *river.Workers
	count    int
	periodic []*river.PeriodicJob
}

// NewWorkers returns an empty set.
func NewWorkers() *Workers { return &Workers{river: river.NewWorkers()} }

// Add registers w for the job kind of T.
func Add[T river.JobArgs](ws *Workers, w river.Worker[T]) error {
	if err := river.AddWorkerSafely(ws.river, w); err != nil {
		return fmt.Errorf("jobs: register worker: %w", err)
	}
	ws.count++
	return nil
}

// Options are the dependencies of a Client.
type Options struct {
	Pool   *pgxpool.Pool
	Logger *slog.Logger
	// Workers lists the job kinds to work. Nil or empty means none: Run then only waits to be stopped.
	Workers *Workers
	// StopTimeout is how long running jobs may take to finish when the client stops. After that their contexts
	// are cancelled, and they are tried again at the next start.
	StopTimeout time.Duration
}

// Client works background jobs.
type Client struct {
	river  *river.Client[pgx.Tx] // nil without workers
	logger *slog.Logger
}

// NewClient returns a client for the given workers. Call Run to start working.
func NewClient(opts Options) (*Client, error) {
	if opts.Pool == nil || opts.Logger == nil {
		return nil, errors.New("jobs: Pool and Logger are required")
	}
	c := &Client{logger: opts.Logger}
	if opts.Workers == nil || opts.Workers.count == 0 {
		return c, nil // River refuses to start without a worker
	}
	client, err := river.NewClient(riverpgxv5.New(opts.Pool), &river.Config{
		Logger:                      opts.Logger,
		Queues:                      map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: defaultMaxWorkers}},
		Workers:                     opts.Workers.river,
		PeriodicJobs:                opts.Workers.periodic,
		JobTimeout:                  jobTimeout,
		RescueStuckJobsAfter:        rescueAfter,
		SoftStopTimeout:             opts.StopTimeout,
		CompletedJobRetentionPeriod: finishedJobRetention,
		CancelledJobRetentionPeriod: finishedJobRetention,
		DiscardedJobRetentionPeriod: finishedJobRetention,
	})
	if err != nil {
		return nil, fmt.Errorf("jobs: create client: %w", err)
	}
	c.river = client
	return c, nil
}

// Run works jobs until ctx is cancelled. Then it takes no new ones and returns once the running ones have
// finished or, after StopTimeout, been interrupted.
func (c *Client) Run(ctx context.Context) error {
	if c.river == nil {
		c.logger.DebugContext(ctx, "no background job kinds registered; not starting the job queue")
		<-ctx.Done()
		return nil
	}
	if err := c.river.Start(ctx); err != nil {
		if ctx.Err() != nil {
			return nil // stopped while starting
		}
		return fmt.Errorf("jobs: start: %w", err)
	}
	<-c.river.Stopped()
	return nil
}
