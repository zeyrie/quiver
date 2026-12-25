package jobs_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/riverqueue/river"

	"github.com/zeyrie/quiver/internal/jobs"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/storetest"
)

type pingArgs struct{}

func (pingArgs) Kind() string { return "test_ping" }

type pingWorker struct {
	river.WorkerDefaults[pingArgs]
	done chan struct{}
}

func (w *pingWorker) Work(context.Context, *river.Job[pingArgs]) error {
	close(w.done)
	return nil
}

// A job enqueued in a committed transaction is worked, and Run returns once its context is cancelled.
func TestClientWorksJobsAndStops(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	worker := &pingWorker{done: make(chan struct{})}
	workers := jobs.NewWorkers()
	if err := jobs.Add(workers, worker); err != nil {
		t.Fatal(err)
	}
	client, err := jobs.NewClient(jobs.Options{
		Pool: s.Pool, Logger: slog.New(slog.DiscardHandler), Workers: workers, StopTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, stop := context.WithCancel(ctx)
	stopped := make(chan error, 1)
	go func() { stopped <- client.Run(runCtx) }()

	if err := s.InTx(ctx, func(tx store.Tx) error { return tx.EnqueueJob(ctx, pingArgs{}) }); err != nil {
		t.Fatal(err)
	}
	select {
	case <-worker.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the job was not worked")
	}

	stop()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run didn't return after its context was cancelled")
	}
}

// Without workers (the state until the first job kind exists) Run just waits to be stopped.
func TestClientWithoutWorkers(t *testing.T) {
	s := storetest.New(t)
	client, err := jobs.NewClient(jobs.Options{Pool: s.Pool, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- client.Run(ctx) }()
	stop()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}
