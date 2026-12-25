// Package actor says who is making a request: the owner through the console, a machine, a token, or the system.
// Authentication middleware (QVR-4, QVR-5) puts the actor on the request context; API handlers and domain code
// read it with From and must reject requests without one.
package actor

import (
	"context"
	"uuid"
)

// Kind is the kind of actor. The values match the events.actor_type column.
type Kind string

// Kinds of actor.
const (
	User    Kind = "user"    // a signed-in person (console session)
	Machine Kind = "machine" // an enrolled machine (qv_dev_ token)
	Token   Kind = "token"   // a personal access token (qv_pat_)
	System  Kind = "system"  // the server itself (jobs, admin commands)
)

// Actor is who is acting, and on whose behalf.
type Actor struct {
	Kind Kind
	// ID is the user, machine or token ID. Zero for System.
	ID uuid.UUID
	// OwnerID is the user whose data the actor may touch. For a User it equals ID.
	OwnerID uuid.UUID
	// Scopes limit Token actors (e.g. "library:write"). Empty for other kinds.
	Scopes []string
	// GrantProfile is, for a machine grant's token (scope library:import), the one profile slug it may create,
	// fill and move its machine to. Empty for every other actor.
	GrantProfile string
	// GrantMachine is, for a machine grant's token, the machine that asked for it: the only machine it may move,
	// and the one whose grants' profiles (profiles.created_by_machine) it may fill. Zero for every other actor.
	GrantMachine uuid.UUID
}

// IsZero reports whether a is the zero Actor (nobody).
func (a Actor) IsZero() bool { return a.Kind == "" }

type ctxKey struct{}

// With returns a context that carries a.
func With(ctx context.Context, a Actor) context.Context { return context.WithValue(ctx, ctxKey{}, a) }

// From returns the actor on ctx, and false if there is none.
func From(ctx context.Context) (Actor, bool) {
	a, ok := ctx.Value(ctxKey{}).(Actor)
	return a, ok && !a.IsZero()
}
