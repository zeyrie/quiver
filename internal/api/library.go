package api

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/domain/library"
)

// apiHandlers carries the dependencies of the library endpoints.
type apiHandlers struct {
	svc     *library.Service
	logger  *slog.Logger
	uploads *uploadLimiter
}

// actorFrom is the one place library handlers and middleware read the caller's actor. The guard authenticates the
// request and stores the actor under actorKey with huma.WithValue (guard.go); machine and token actors will arrive
// the same way (QVR-5), so nothing here changes when they do.
func actorFrom(ctx context.Context) (actor.Actor, bool) {
	a, ok := ctx.Value(actorKey{}).(actor.Actor)
	return a, ok && !a.IsZero()
}

// requireActor returns the caller's actor or a 401 problem. The guard has already refused requests without one;
// this is the fail-closed backstop.
func requireActor(ctx context.Context) (actor.Actor, error) {
	a, ok := actorFrom(ctx)
	if !ok {
		return actor.Actor{}, newProblem(ctx, http.StatusUnauthorized, auth.CodeSignInRequired, "sign in first")
	}
	return a, nil
}

func (h apiHandlers) fail(ctx context.Context, err error) error {
	return fail(ctx, h.logger, err)
}

// libraryOp declares a library operation's access level for the guard. Every library operation needs a signed-in
// user or a personal access token; the domain then decides what that kind of actor may do
// (docs/04-api.md#authentication).
func libraryOp(op huma.Operation) huma.Operation {
	return withAccess(op, AccessUserOrToken)
}
