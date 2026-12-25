package api

import (
	"net/http"
	"sync"
	"uuid"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"

	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/auth"
)

// Uploads (skill pushes and blob uploads) hold their request body in memory, so how many may be in flight is
// limited per owner and for the whole server.
const (
	maxUploadsPerOwner = 2
	maxUploadsTotal    = 6
)

// uploadLimiter counts uploads in flight per owner and in total.
type uploadLimiter struct {
	perOwner int
	total    int
	mu       sync.Mutex
	inFlight map[uuid.UUID]int
	all      int
}

func newUploadLimiter(perOwner, total int) *uploadLimiter {
	return &uploadLimiter{perOwner: perOwner, total: total, inFlight: map[uuid.UUID]int{}}
}

// acquire takes a slot for owner. It fails when the owner or the server has no slot left.
func (l *uploadLimiter) acquire(owner uuid.UUID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.all >= l.total || l.inFlight[owner] >= l.perOwner {
		return false
	}
	l.inFlight[owner]++
	l.all++
	return true
}

func (l *uploadLimiter) release(owner uuid.UUID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all--
	if l.inFlight[owner] <= 1 {
		delete(l.inFlight, owner)
		return
	}
	l.inFlight[owner]--
}

// middleware is an operation middleware, so it runs after the guard (an API middleware) has authenticated the
// request and before Huma reads the body: neither an anonymous nor a refused upload is ever buffered. Without an
// actor (which the guard already refuses) it answers 401 sign_in_required, without a free slot 429
// too_many_requests (the code the CLI retries on).
func (l *uploadLimiter) middleware(ctx huma.Context, next func(huma.Context)) {
	_, w := humachi.Unwrap(ctx)
	a, ok := actorFrom(ctx.Context())
	if !ok {
		writeProblem(w, newProblem(ctx.Context(), http.StatusUnauthorized, auth.CodeSignInRequired, "sign in first"))
		return
	}
	if !l.acquire(a.OwnerID) {
		w.Header().Set("Retry-After", "1")
		writeProblem(w, newProblem(ctx.Context(), http.StatusTooManyRequests, apperr.CodeTooMany,
			"too many uploads in progress; wait for one to finish and try again"))
		return
	}
	defer l.release(a.OwnerID)
	next(ctx)
}
