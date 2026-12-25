package jobs_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"log/slog"
	"testing"
	"time"

	"github.com/zeyrie/gokit/clock"
	"github.com/zeyrie/gokit/ids"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/auth/authtest"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/domain/machines"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/jobs"
)

// The daily machine maintenance worker really runs through River: a machine unused for 91 days is revoked when
// the job starts with the server.
func TestMachineMaintenanceWorkerRevokesInactiveMachine(t *testing.T) {
	f := authtest.New(t)
	ctx := context.Background()

	lib := library.New(f.Store, events.NewRecorder(f.Clock), ids.V7{}, f.Clock)
	svc, err := machines.New(machines.Options{
		Store: f.Store, Events: events.NewRecorder(f.Clock), IDs: ids.V7{}, Clock: f.Clock, Random: rand.Reader,
	})
	if err != nil {
		t.Fatalf("machines.New: %v", err)
	}
	u := f.CreateAndSetUp("alice", "alice@example.com", true)
	a := actor.Actor{Kind: actor.User, ID: u.User.ID, OwnerID: u.User.ID}
	if _, err := lib.CreateProfile(ctx, a, library.CreateProfileInput{Slug: "personal", Name: "Personal"}); err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}

	// Enroll a machine on the fixture's clock.
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	started, err := svc.RequestEnrollment(ctx, machines.EnrollInput{
		PublicKey: base64.StdEncoding.EncodeToString(key), Platform: "darwin/arm64", Hostname: "test-mac",
	}, machines.Client{})
	if err != nil {
		t.Fatalf("RequestEnrollment: %v", err)
	}
	req, err := svc.Claim(ctx, a, started.UserCode)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if _, err := svc.Approve(ctx, a, req.ID, machines.ApproveInput{Profile: "personal"}); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	f.Clock.Advance(6 * time.Second)
	enrolled, err := svc.Poll(ctx, started.DeviceCode)
	if err != nil {
		t.Fatalf("Poll: %v", err)
	}

	// A second service on the same store sees the machine 91 days later.
	later := clock.NewFake(authtest.Start.Add(91 * 24 * time.Hour))
	svcLater, err := machines.New(machines.Options{
		Store: f.Store, Events: events.NewRecorder(later), IDs: ids.V7{}, Clock: later, Random: rand.Reader,
	})
	if err != nil {
		t.Fatalf("machines.New (later clock): %v", err)
	}
	logger := slog.New(slog.DiscardHandler)
	workers := jobs.NewWorkers()
	if err := jobs.AddMachineMaintenance(workers, svcLater, logger); err != nil {
		t.Fatalf("AddMachineMaintenance: %v", err)
	}
	client, err := jobs.NewClient(jobs.Options{
		Pool: f.Store.Pool, Logger: logger, Workers: workers, StopTimeout: time.Second,
	})
	if err != nil {
		t.Fatalf("jobs.NewClient: %v", err)
	}

	runCtx, stop := context.WithCancel(ctx)
	stopped := make(chan error, 1)
	go func() { stopped <- client.Run(runCtx) }()

	deadline := time.Now().Add(15 * time.Second)
	for {
		var status string
		if err := f.Store.Pool.QueryRow(ctx, "SELECT status FROM machines WHERE id = $1", enrolled.MachineID).Scan(&status); err != nil {
			t.Fatalf("read machine status: %v", err)
		}
		if status == "revoked" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("machine status = %q after 15s, want revoked", status)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// The revoke is attributed to the system and reason inactive.
	m, err := svcLater.Get(ctx, a, enrolled.MachineID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if m.Status != "revoked" || m.RevokeReason != machines.ReasonInactive {
		t.Errorf("machine = status %q, reason %q; want revoked/inactive", m.Status, m.RevokeReason)
	}
	var n int
	if err := f.Store.Pool.QueryRow(ctx,
		"SELECT count(*) FROM events WHERE kind = $1 AND actor_type = 'system' AND data->>'reason' = 'inactive'",
		machines.EventMachineRevoked).Scan(&n); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if n != 1 {
		t.Errorf("inactive machine.revoked events = %d, want 1", n)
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
