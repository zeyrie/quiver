package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zeyrie/gokit/clock"
	"github.com/zeyrie/gokit/ids"

	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/storetest"
)

var now = time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)

func TestAppendInCommittedTransaction(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	listener := listen(t, s)
	idSource := &ids.Sequence{}
	owner, machine, skill := idSource.New(), idSource.New(), idSource.New()
	// Events point at their owner (migration 00002), so the owner has to exist.
	if _, err := s.Pool.Exec(ctx, `INSERT INTO users (id, username, email, created_at, updated_at)
		VALUES ($1, 'owner', 'owner@example.com', $2, $2)`, owner, now); err != nil {
		t.Fatalf("create owner: %v", err)
	}

	rec := events.NewRecorder(clock.NewFake(now))
	id, err := store.InTxValue(ctx, s, func(tx store.Tx) (int64, error) {
		return rec.Append(ctx, tx, events.Event{
			OwnerID:     owner,
			Actor:       events.Actor{Type: events.ActorMachine, ID: machine},
			Kind:        "skill.version_created",
			SubjectType: "skill",
			SubjectID:   skill,
			Data:        map[string]any{"version": 7},
		})
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.Q.GetEvent(ctx, id)
	if err != nil {
		t.Fatalf("committed event not found: %v", err)
	}
	var data map[string]int
	if err := json.Unmarshal(got.Data, &data); err != nil {
		t.Fatal(err)
	}
	switch {
	case *got.OwnerID != owner, got.ActorType != "machine", *got.ActorID != machine:
		t.Errorf("owner/actor = %v %s %v", got.OwnerID, got.ActorType, got.ActorID)
	case got.Kind != "skill.version_created", got.SubjectType != "skill", *got.SubjectID != skill:
		t.Errorf("kind/subject = %s %s %v", got.Kind, got.SubjectType, got.SubjectID)
	case data["version"] != 7, !got.CreatedAt.Equal(now):
		t.Errorf("data/time = %s %v", got.Data, got.CreatedAt)
	}

	n := waitForNotification(t, listener)
	if n == nil || n.Channel != events.Channel || n.Payload != strconv.FormatInt(id, 10) {
		t.Errorf("notification = %+v, want event %d on %s", n, id, events.Channel)
	}
}

func TestAppendInRolledBackTransaction(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	listener := listen(t, s)
	rec := events.NewRecorder(clock.NewFake(now))
	errRollback := errors.New("roll back")

	var id int64
	err := s.InTx(ctx, func(tx store.Tx) error {
		var err error
		if id, err = rec.Append(ctx, tx, events.Event{Actor: events.System, Kind: "test.happened", SubjectType: "test"}); err != nil {
			return err
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("InTx = %v", err)
	}
	if _, err := s.Q.GetEvent(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("rolled-back event: %v, want no row", err)
	}
	var count int
	if err := s.Pool.QueryRow(ctx, "SELECT count(*) FROM events").Scan(&count); err != nil || count != 0 {
		t.Errorf("events = %d, %v", count, err)
	}
	if n := waitForNotification(t, listener); n != nil {
		t.Errorf("notification sent for a rolled-back event: %+v", n)
	}
}

func TestAppendRejectsMistakes(t *testing.T) {
	s := storetest.New(t)
	ctx := context.Background()
	rec := events.NewRecorder(clock.NewFake(now))
	someone := uuid.NewV7()
	tests := map[string]events.Event{
		"no kind":            {Actor: events.System, SubjectType: "skill"},
		"no subject type":    {Actor: events.System, Kind: "skill.created"},
		"system with an ID":  {Actor: events.Actor{Type: events.ActorSystem, ID: someone}, Kind: "k", SubjectType: "s"},
		"user without an ID": {Actor: events.Actor{Type: events.ActorUser}, Kind: "k", SubjectType: "s"},
		"unknown actor":      {Actor: events.Actor{Type: "robot", ID: someone}, Kind: "k", SubjectType: "s"},
		"data not an object": {Actor: events.System, Kind: "k", SubjectType: "s", Data: []int{1}},
		"kind without a dot": {Actor: events.System, Kind: "skill", SubjectType: "skill"},
		"kind uppercase":     {Actor: events.System, Kind: "Skill.created", SubjectType: "skill"},
		"kind trailing dot":  {Actor: events.System, Kind: "skill.", SubjectType: "skill"},
		"kind double dot":    {Actor: events.System, Kind: "skill..created", SubjectType: "skill"},
		"kind leading digit": {Actor: events.System, Kind: "1skill.created", SubjectType: "skill"},
	}
	for name, e := range tests {
		t.Run(name, func(t *testing.T) {
			err := s.InTx(ctx, func(tx store.Tx) error {
				_, err := rec.Append(ctx, tx, e)
				return err
			})
			if err == nil {
				t.Error("want an error")
			}
		})
	}
}

func listen(t *testing.T, s *store.Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(context.Background(), s.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(context.Background(), "LISTEN "+events.Channel); err != nil {
		t.Fatal(err)
	}
	return conn
}

// waitForNotification returns the next notification, or nil if none comes within a short while.
func waitForNotification(t *testing.T, conn *pgx.Conn) *pgconn.Notification {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	n, err := conn.WaitForNotification(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		t.Fatal(err)
	}
	return n
}
