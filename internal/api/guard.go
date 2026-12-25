package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/zeyrie/gokit/clientip"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/domain/machines"
)

// CodeCrossOrigin is the error code of a request that another website made a browser send.
const CodeCrossOrigin = "cross_origin"

// Access says who may call an operation. Every operation declares it in its metadata; one without a declaration
// needs a signed-in user, so forgetting it fails closed.
type Access string

// Kinds of access.
const (
	accessKey = "access"

	// AccessPublic needs nothing: meta, asking for a magic link, confirming one.
	AccessPublic Access = "public"
	// AccessSignInStep needs the session cookie of a sign-in in progress; the auth service checks the stage.
	AccessSignInStep Access = "sign_in_step"
	// AccessUser needs an active session (fully signed in). A machine token is refused with 403.
	AccessUser Access = "user"
	// AccessMachine needs a machine token (Authorization: Bearer qv_dev_…). A session is refused.
	AccessMachine Access = "machine"
	// AccessUserOrMachine takes either; the domain decides what each may see (blob fetches). A personal access
	// token is accepted too; the domain checks its scopes.
	AccessUserOrMachine Access = "user_or_machine"
	// AccessUserOrToken takes a session or a personal access token (Authorization: Bearer qv_pat_…): the library,
	// profiles and blobs, and moving a machine. The domain checks the token's scopes. A machine token is refused.
	AccessUserOrToken Access = "user_or_token"
)

// Security schemes in the OpenAPI document: the session cookie, the machine token and personal access tokens.
const (
	securityScheme        = "session"
	machineSecurityScheme = "machine"
	tokenSecurityScheme   = "token"
)

func withAccess(op huma.Operation, a Access) huma.Operation {
	if op.Metadata == nil {
		op.Metadata = map[string]any{}
	}
	op.Metadata[accessKey] = a
	switch a {
	case AccessUser:
		op.Security = []map[string][]string{{securityScheme: {}}}
	case AccessMachine:
		op.Security = []map[string][]string{{machineSecurityScheme: {}}}
	case AccessUserOrMachine:
		op.Security = []map[string][]string{{securityScheme: {}}, {machineSecurityScheme: {}}, {tokenSecurityScheme: {}}}
	case AccessUserOrToken:
		op.Security = []map[string][]string{{securityScheme: {}}, {tokenSecurityScheme: {}}}
	}
	return op
}

func accessOf(op *huma.Operation) Access {
	if a, ok := op.Metadata[accessKey].(Access); ok {
		return a
	}
	return AccessUser
}

// request is what the guard found out about a request, for the handlers.
type request struct {
	client auth.Client
	token  string // the session cookie's value, unchecked; empty without one
}

type requestKey struct{}

func requestFrom(ctx context.Context) request {
	r, _ := ctx.Value(requestKey{}).(request)
	return r
}

// guard authenticates every API request and refuses cross-origin changes, before the input is read.
type guard struct {
	auth     *auth.Service
	machines *machines.Service
	cookie   sessionCookie
	origins  *http.CrossOriginProtection
	ips      clientip.Resolver
	logger   *slog.Logger
}

func (g guard) middleware(ctx huma.Context, next func(huma.Context)) {
	r, w := humachi.Unwrap(ctx)
	// Answers are for this caller only.
	w.Header().Set("Cache-Control", "no-store")

	// CSRF: browsers mark cross-site requests (Sec-Fetch-Site, or Origin against Host). Safe methods pass. Signing in
	// is checked too, or another website could sign its visitors in to someone else's account.
	if err := g.origins.Check(r); err != nil {
		g.refuse(ctx, apperr.Forbidden(CodeCrossOrigin, "this request came from another website"))
		return
	}
	token, _ := g.cookie.read(r)
	req := request{client: auth.Client{UserAgent: r.UserAgent(), IP: g.ips.ClientIP(r)}, token: token}
	hctx := huma.WithValue(ctx, requestKey{}, req)

	access := accessOf(ctx.Operation())
	if access == AccessPublic || access == AccessSignInStep {
		next(hctx)
		return
	}
	// A bearer token is used instead of any cookie. Browsers can't attach one to a cross-site request without CORS,
	// which the API doesn't allow, so it needs no CSRF check beyond the one above.
	if bearer, ok := bearerToken(r); ok {
		who, err := g.authenticateBearer(r.Context(), bearer)
		if err != nil {
			g.refuse(ctx, err)
			return
		}
		if !bearerAllowed(access, who.Kind) {
			g.refuse(ctx, apperr.Forbidden("", bearerRefusal(who.Kind)))
			return
		}
		if isImportToken(who) && !ImportTokenOperations[ctx.Operation().OperationID] {
			g.refuse(ctx, apperr.Forbidden("", "an import token can only read the library, add to it, and create and fill its own profile"))
			return
		}
		next(huma.WithValue(hctx, actorKey{}, who))
		return
	}
	if access == AccessMachine {
		g.refuse(ctx, apperr.Unauthorized("this endpoint needs a machine token (Authorization: Bearer qv_dev_…)"))
		return
	}
	if g.auth == nil {
		g.refuse(ctx, auth.ErrSignInRequired())
		return
	}
	cur, err := g.auth.Authenticate(r.Context(), token)
	if err != nil {
		if apperr.IsCode(err, auth.CodeSignInRequired) && token != "" {
			http.SetCookie(w, g.cookie.cleared())
		}
		g.refuse(ctx, err)
		return
	}
	if cur.Session.Stage != auth.StageActive {
		g.refuse(ctx, &apperr.Error{Kind: apperr.KindUnauthorized, Code: auth.CodeSignInIncomplete,
			Message: "finish signing in first"})
		return
	}
	if cur.Refreshed {
		http.SetCookie(w, g.cookie.holding(token, cur.Session.ExpiresAt))
	}
	hctx = huma.WithValue(hctx, currentKey{}, cur)
	next(huma.WithValue(hctx, actorKey{}, auth.ActorFor(cur.Session)))
}

// bearerToken returns the token of an "Authorization: Bearer …" header (scheme case-insensitive), and whether
// there is one. Any other scheme (Basic from a reverse proxy, say) isn't a Quiver credential: the request then
// goes on to the cookie, as if the header weren't there. "Bearer" without a token yields an empty token, which no
// credential matches.
func bearerToken(r *http.Request) (string, bool) {
	scheme, token, _ := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	return strings.TrimSpace(token), true
}

// bearerAllowed says which bearer actors an access level takes: machine tokens only the machine endpoints and blob
// fetches, personal access tokens only the library (and the machine move) and blob fetches.
func bearerAllowed(access Access, kind actor.Kind) bool {
	switch kind {
	case actor.Machine:
		return access == AccessMachine || access == AccessUserOrMachine
	case actor.Token:
		return access == AccessUserOrToken || access == AccessUserOrMachine
	}
	return false
}

// ImportTokenOperations are the only operations a machine grant's token (scope library:import) may call: the reads
// `quiver import` needs, adding blobs, skills, skill versions and instruction fragments, creating and filling the
// grant's profile, and moving its machine (the domain narrows the last three to the grant's profile and machine).
// Everything else answers 403, whatever its access level.
var ImportTokenOperations = map[string]bool{
	"list-skills": true, "get-skill": true, "get-blob": true, "list-instructions": true, "get-instruction": true,
	"get-profile": true, "get-profile-items": true,
	"put-blob": true, "create-skill": true, "create-skill-version": true, "create-instruction": true,
	"create-profile": true, "replace-profile-items": true, "update-machine": true,
}

func isImportToken(a actor.Actor) bool {
	return a.Kind == actor.Token && slices.Contains(a.Scopes, machines.GrantScope)
}

func bearerRefusal(kind actor.Kind) string {
	if kind == actor.Token {
		return "access tokens can only use the library, profile and blob endpoints"
	}
	return "machine tokens can only use the machine endpoints"
}

// authenticateBearer turns a bearer token into its actor: a machine token (qv_dev_) or a personal access token
// (qv_pat_). The only personal access tokens so far are machine grants (internal/domain/machines/grants.go).
func (g guard) authenticateBearer(ctx context.Context, token string) (actor.Actor, error) {
	switch {
	case g.machines != nil && strings.HasPrefix(token, machines.TokenPrefix):
		return g.machines.AuthenticateMachine(ctx, token)
	case g.machines != nil && strings.HasPrefix(token, machines.GrantTokenPrefix):
		return g.machines.AuthenticateGrantToken(ctx, token)
	}
	return actor.Actor{}, apperr.Unauthorized("this kind of token isn't accepted here")
}

// refuse answers before the handler runs.
func (g guard) refuse(ctx huma.Context, err error) {
	_, w := humachi.Unwrap(ctx)
	writeError(ctx.Context(), w, g.logger, err)
}

// Context keys under which huma.WithValue stores the actor and the session. Handlers read them with actorFrom and
// currentFrom, which also make them available to domain code (actor.From, auth.CurrentFrom).
type (
	actorKey   struct{}
	currentKey struct{}
)

// signedIn returns ctx with the request's actor and session in the places domain code looks for them.
func signedIn(ctx context.Context) (context.Context, actor.Actor, auth.Current) {
	who, _ := ctx.Value(actorKey{}).(actor.Actor)
	cur, _ := ctx.Value(currentKey{}).(auth.Current)
	return auth.WithCurrent(actor.With(ctx, who), cur), who, cur
}

// newOrigins trusts the public URL's origin, for browsers without Sec-Fetch-Site behind a proxy that changes the Host
// header.
func newOrigins(publicOrigin string) *http.CrossOriginProtection {
	origins := http.NewCrossOriginProtection()
	if publicOrigin != "" {
		if err := origins.AddTrustedOrigin(publicOrigin); err != nil {
			panic("api: bad public origin " + publicOrigin + ": " + err.Error()) // config validated it already
		}
	}
	return origins
}

// sessionCookie makes and reads the cookie that holds the session token. Nothing else ever carries the token.
type sessionCookie struct {
	secure bool
}

// SessionCookieName is the cookie's name over plain http (development). Over https it gets the __Host- prefix, so
// browsers refuse it from any other host, such as a sibling subdomain.
const SessionCookieName = "quiver_session"

func (c sessionCookie) name() string {
	if c.secure {
		return "__Host-" + SessionCookieName
	}
	return SessionCookieName
}

func (c sessionCookie) read(r *http.Request) (string, bool) {
	cookie, err := r.Cookie(c.name())
	if err != nil || cookie.Value == "" {
		return "", false
	}
	return cookie.Value, true
}

func (c sessionCookie) holding(token string, expiresAt time.Time) *http.Cookie {
	return &http.Cookie{ //nolint:gosec // G124: Secure is only off in development over plain http
		Name:     c.name(),
		Value:    token,
		Path:     "/",
		Expires:  expiresAt,
		Secure:   c.secure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

func (c sessionCookie) cleared() *http.Cookie {
	cookie := c.holding("", time.Time{}) //nolint:gosec // G124: as in holding
	cookie.MaxAge = -1
	return cookie
}

// writeError answers with the problem for err, outside a handler.
func writeError(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, err error) {
	err = fail(ctx, logger, err)
	if he, ok := errors.AsType[huma.HeadersError](err); ok {
		for name, values := range he.GetHeaders() {
			for _, v := range values {
				w.Header().Add(name, v)
			}
		}
	}
	problem, ok := errors.AsType[*Problem](err)
	if !ok {
		problem = internalProblem(ctx, http.StatusInternalServerError)
	}
	writeProblem(w, problem)
}
