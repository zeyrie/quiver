// Package api defines the REST API under /api/v1 with Huma (docs/04-api.md). Handlers parse input, call a
// domain service and turn its errors into problems with fail. The OpenAPI document (api/openapi.yaml) and the
// console's TypeScript client are generated from these definitions: run `task gen` after changing them.
package api

import (
	"log/slog"
	"maps"
	"net/url"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/zeyrie/gokit/clientip"
	"github.com/zeyrie/gokit/clock"

	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/domain/machines"
)

// Version is the API version reported in the OpenAPI document.
const Version = "0.1.0"

// Prefix is where the API is mounted.
const Prefix = "/api/v1"

// Deps are what the handlers use.
type Deps struct {
	Logger *slog.Logger
	// Build describes the running binary, for GET /meta.
	Build BuildInfo
	// Auth signs users in. Nil only when generating the OpenAPI document.
	Auth *auth.Service
	// PublicURL is the server's public URL: its origin is trusted for state-changing requests, and https makes the
	// session cookie Secure.
	PublicURL *url.URL
	// Dev allows a session cookie without Secure over plain http.
	Dev bool
	// ClientIPs finds the client's address behind trusted proxies, for rate limits and session records.
	ClientIPs clientip.Resolver
	// Limits are the sign-in rate limits. Nil means DefaultLimits on the system clock.
	Limits *Limits
	// SignInFloor is the least time asking for a magic link takes, so the answer's timing doesn't tell whether the
	// address has an account. The work is small either way (mail goes out in the background); this evens out the rest.
	SignInFloor time.Duration
	// Library is the library domain service (skills, blobs, instructions, profiles).
	Library *library.Service
	// Machines is enrollment and machine management. Nil only when generating the OpenAPI document; machine
	// tokens are then refused.
	Machines *machines.Service
}

// BuildInfo describes the running binary.
type BuildInfo struct {
	Version string
	Commit  string
}

// New registers every operation on r, which is mounted at Prefix.
func New(r chi.Router, deps Deps) huma.API {
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.DiscardHandler)
	}
	cfg := huma.DefaultConfig("Quiver API", Version)
	cfg.Info.Description = "The API of a Quiver server. The web console, the quiver CLI and agents all use it."
	cfg.Servers = []*huma.Server{{URL: Prefix}}
	cfg.CreateHooks = nil // answers carry no $schema link
	cfg.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		securityScheme: {
			Type: "apiKey", In: "cookie", Name: SessionCookieName,
			Description: "The console's session cookie (named __Host-" + SessionCookieName + " over https), set by the sign-in steps.",
		},
		machineSecurityScheme: {
			Type: "http", Scheme: "bearer",
			Description: "A machine token (qv_dev_…), issued once when the machine's enrollment is approved.",
		},
		tokenSecurityScheme: {
			Type: "http", Scheme: "bearer",
			Description: "A personal access token (qv_pat_…) with scopes. So far only machine grants issue them: short-lived, scope library:import (import-only), approved in the console.",
		},
	}
	// Skill pushes can be multipart/form-data (a tar.gz upload) as well as JSON. Huma treats any registered
	// format as a request body format; unmarshalMultipart fills the operation's body from the form.
	cfg.Formats = maps.Clone(huma.DefaultFormats)
	cfg.Formats["multipart/form-data"] = huma.Format{
		Marshal:   huma.DefaultJSONFormat.Marshal,
		Unmarshal: unmarshalMultipart,
	}
	useProblems()
	if deps.Limits == nil {
		limits, err := NewLimits(DefaultLimits, clock.System{})
		if err != nil {
			panic(err) // DefaultLimits are valid
		}
		deps.Limits = limits
	}
	cookie := sessionCookie{secure: deps.PublicURL == nil || deps.PublicURL.Scheme == "https" || !deps.Dev}
	publicOrigin := ""
	if deps.PublicURL != nil {
		publicOrigin = deps.PublicURL.Scheme + "://" + deps.PublicURL.Host
	}

	api := humachi.New(r, cfg)
	api.UseMiddleware(withLogger(deps.Logger))
	api.UseMiddleware(guard{
		auth: deps.Auth, machines: deps.Machines, cookie: cookie, origins: newOrigins(publicOrigin), ips: deps.ClientIPs, logger: deps.Logger,
	}.middleware)
	metaHandlers{build: deps.Build}.register(api)
	authHandlers{auth: deps.Auth, limits: deps.Limits, cookie: cookie, minTime: deps.SignInFloor, logger: deps.Logger}.register(api)
	sessionHandlers{auth: deps.Auth, cookie: cookie, logger: deps.Logger}.register(api)

	h := apiHandlers{svc: deps.Library, logger: deps.Logger, uploads: newUploadLimiter(maxUploadsPerOwner, maxUploadsTotal)}
	h.registerSkills(api)
	h.registerInstructions(api)
	h.registerProfiles(api)
	publicURL := deps.PublicURL
	if publicURL == nil {
		publicURL = &url.URL{Scheme: "https", Host: "quiver.example"}
	}
	machineHandlers{
		svc: deps.Machines, library: deps.Library, auth: deps.Auth, limits: deps.Limits, publicURL: publicURL,
		logger: deps.Logger,
	}.register(api)
	return api
}

// Spec returns the OpenAPI document as YAML without a running server.
func Spec() ([]byte, error) {
	return New(chi.NewRouter(), Deps{}).OpenAPI().YAML()
}
