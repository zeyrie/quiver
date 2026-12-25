// Package events records what changed, by whom, in the same transaction as the change itself
// (docs/02-architecture.md#events). The audit log, manifest revisions and the SSE stream build on these records.
package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"uuid"

	"github.com/zeyrie/gokit/clock"

	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// Channel is the Postgres NOTIFY channel that announces new events. The payload is the event's ID; listeners
// read the row. Notifications are delivered when the transaction commits, and never if it rolls back.
const Channel = "quiver_events"

// ActorType says who made a change.
type ActorType string

// Actor types.
const (
	ActorUser    ActorType = "user"    // the owner, signed in to the console
	ActorMachine ActorType = "machine" // an enrolled machine (qv_dev_ token)
	ActorToken   ActorType = "token"   // a personal access token (qv_pat_)
	ActorSystem  ActorType = "system"  // the server itself, e.g. a background job
)

// Actor is who made a change. The system has no ID.
type Actor struct {
	Type ActorType
	ID   uuid.UUID
}

// System is the server acting on its own behalf.
var System = Actor{Type: ActorSystem}

// Event describes one change.
type Event struct {
	OwnerID     uuid.UUID // zero for server-level events
	Actor       Actor
	Kind        string    // e.g. "skill.version_created"
	SubjectType string    // e.g. "skill"
	SubjectID   uuid.UUID // zero when the subject has no ID
	Data        any       // marshalled to a JSON object; nil means {}
}

// kindPattern is the shape of an event kind: lower-case dotted segments, e.g. "skill.version_created".
var kindPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)

// Recorder writes events. It takes the time from an injected clock so tests are deterministic.
type Recorder struct {
	clock clock.Clock
}

// NewRecorder returns a Recorder using c for event times.
func NewRecorder(c clock.Clock) *Recorder { return &Recorder{clock: c} }

// Append writes e inside tx, announces it on Channel, and returns its ID. Both roll back with the change if the
// transaction fails.
func (r *Recorder) Append(ctx context.Context, tx store.Tx, e Event) (int64, error) {
	if err := validate(e); err != nil {
		return 0, fmt.Errorf("events: %w", err)
	}
	data := []byte("{}")
	if e.Data != nil {
		var err error
		if data, err = json.Marshal(e.Data); err != nil {
			return 0, fmt.Errorf("events: data: %w", err)
		}
		if len(data) == 0 || data[0] != '{' {
			return 0, errors.New("events: data must be a JSON object")
		}
	}
	q := tx.Queries()
	id, err := q.InsertEvent(ctx, db.InsertEventParams{
		OwnerID:     optional(e.OwnerID),
		ActorType:   string(e.Actor.Type),
		ActorID:     optional(e.Actor.ID),
		Kind:        e.Kind,
		SubjectType: e.SubjectType,
		SubjectID:   optional(e.SubjectID),
		Data:        data,
		CreatedAt:   r.clock.Now(),
	})
	if err != nil {
		return 0, fmt.Errorf("events: insert: %w", err)
	}
	if err := q.NotifyEvent(ctx, db.NotifyEventParams{Channel: Channel, Payload: strconv.FormatInt(id, 10)}); err != nil {
		return 0, fmt.Errorf("events: notify: %w", err)
	}
	return id, nil
}

// validate catches programming mistakes early, with clearer messages than the database's constraints.
func validate(e Event) error {
	var errs []error
	if e.Kind == "" || e.SubjectType == "" {
		errs = append(errs, errors.New("kind and subject type are required"))
	} else if !kindPattern.MatchString(e.Kind) {
		errs = append(errs, fmt.Errorf("kind %q must be lower-case dotted segments such as skill.version_created", e.Kind))
	}
	switch e.Actor.Type {
	case ActorSystem:
		if e.Actor.ID != (uuid.UUID{}) {
			errs = append(errs, errors.New("the system actor has no ID"))
		}
	case ActorUser, ActorMachine, ActorToken:
		if e.Actor.ID == (uuid.UUID{}) {
			errs = append(errs, fmt.Errorf("a %s actor needs an ID", e.Actor.Type))
		}
	default:
		errs = append(errs, fmt.Errorf("unknown actor type %q", e.Actor.Type))
	}
	return errors.Join(errs...)
}

func optional(id uuid.UUID) *uuid.UUID {
	if id == (uuid.UUID{}) {
		return nil
	}
	return &id
}
