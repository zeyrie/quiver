// Package server assembles the quiver-server process: database, migrations, background jobs, HTTP routes and
// graceful shutdown. It is the composition root: the only package that knows every other one.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zeyrie/gokit/clientip"
	"github.com/zeyrie/gokit/clock"
	"github.com/zeyrie/gokit/ids"
	"golang.org/x/sync/errgroup"

	"github.com/zeyrie/quiver/internal/api"
	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/config"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/jobs"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/version"
	"github.com/zeyrie/quiver/web"
)

const (
	// shutdownTimeout is how long requests in progress may take to finish. With jobStopTimeout it stays under
	// Docker's 10 s default stop grace period (docs/10-self-hosting.md).
	shutdownTimeout = 6 * time.Second
	// jobStopTimeout is how long running jobs may take before they are interrupted.
	jobStopTimeout = 3 * time.Second
	// mailWaitTimeout is how long shutdown waits for emails still being sent.
	mailWaitTimeout = time.Second
	// writeTimeout is the per-request write deadline set by the writeDeadline middleware.
	writeTimeout = 60 * time.Second
	// readyTimeout limits the database ping of /readyz.
	readyTimeout = 2 * time.Second
)

// Run listens on cfg.Listen, migrates the database and serves until ctx is cancelled, then shuts down gracefully.
func Run(ctx context.Context, cfg *config.Config, logger *slog.Logger) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("server: listen on %s: %w", cfg.Listen, err)
	}
	return Serve(ctx, cfg, logger, ln)
}

// Serve is Run on a listener that is already open. It closes ln.
func Serve(ctx context.Context, cfg *config.Config, logger *slog.Logger, ln net.Listener) error {
	defer func() { _ = ln.Close() }()
	api.SetFallbackLogger(logger) // for errors Huma reports without a request context
	if cfg.Dev {
		logger.Warn("development mode is on (QUIVER_DEV): never use it in production")
	}
	if cfg.MasterKeyFileWorldReadable {
		logger.Warn("master key file is readable by other users; restrict it to the server's user (chmod 600)",
			"file", cfg.MasterKeyFile)
	}
	if !cfg.MasterKey.IsSet() {
		return errors.New("server: a master key is required (" + config.EnvMasterKey + " or " + config.EnvMasterKeyFile + ")")
	}
	mailer, err := NewMailer(cfg, logger)
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := store.Migrate(ctx, pool, logger); err != nil {
		return err
	}
	st, err := store.New(pool)
	if err != nil {
		return err
	}
	authService, err := NewAuth(ctx, cfg, logger, st, mailer)
	if err != nil {
		return err
	}
	defer waitForMail(authService, logger, mailWaitTimeout) // emails still being sent
	libraryService := library.New(st, events.NewRecorder(clock.System{}), ids.V7{}, clock.System{})
	machineService, err := NewMachines(st)
	if err != nil {
		return err
	}
	workers := jobs.NewWorkers()
	if err := jobs.AddMachineMaintenance(workers, machineService, logger); err != nil {
		return err
	}
	jobsClient, err := jobs.NewClient(jobs.Options{Pool: pool, Logger: logger, Workers: workers, StopTimeout: jobStopTimeout})
	if err != nil {
		return err
	}

	deps := apiDeps(cfg, logger, authService, libraryService)
	deps.Machines = machineService
	srv := &http.Server{
		Handler:           routes(logger, st, ids.V7{}, cfg.TrustedProxies, deps, writeTimeout),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		// No server-wide WriteTimeout: the writeDeadline middleware sets a per-request deadline instead, so a
		// streaming route (SSE) can opt out by extending its own deadline.
		IdleTimeout: 2 * time.Minute,
		ErrorLog:    slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	// Jobs stop after HTTP: requests in progress may still enqueue work.
	jobsCtx, stopJobs := context.WithCancel(context.WithoutCancel(ctx))
	defer stopJobs()

	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		logger.Info("listening", "addr", ln.Addr().String(), "public_url", cfg.PublicURL.String(), "version", version.String(), "dev", cfg.Dev)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("server: serve: %w", err)
		}
		return nil
	})
	g.Go(func() error {
		<-gctx.Done()
		logger.Info("shutting down")
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(gctx), shutdownTimeout)
		defer cancel()
		err := srv.Shutdown(stopCtx)
		stopJobs()
		return err
	})
	g.Go(func() error {
		if err := jobsClient.Run(jobsCtx); err != nil {
			return err
		}
		if gctx.Err() == nil {
			return errors.New("server: the job client stopped unexpectedly")
		}
		return nil
	})
	err = g.Wait()
	logger.Info("stopped")
	return err
}

// signInFloor evens out the timing of magic-link requests (api.Deps.SignInFloor).
const signInFloor = 250 * time.Millisecond

func apiDeps(cfg *config.Config, logger *slog.Logger, authService *auth.Service, libraryService *library.Service) api.Deps {
	return api.Deps{
		Logger:      logger,
		Build:       api.BuildInfo{Version: version.Version, Commit: version.Commit},
		Auth:        authService,
		PublicURL:   cfg.PublicURL,
		Dev:         cfg.Dev,
		ClientIPs:   clientip.NewResolver(cfg.TrustedProxies),
		SignInFloor: signInFloor,
		Library:     libraryService,
	}
}

// pinger checks that the database answers.
type pinger interface {
	Ping(ctx context.Context) error
}

func routes(logger *slog.Logger, db pinger, requestIDs ids.Source, trusted []netip.Prefix, deps api.Deps, writeDeadlineFor time.Duration) http.Handler {
	headers := securityHeaders{hsts: sendsHSTS(deps.PublicURL, deps.Dev)}
	r := chi.NewRouter()
	r.Use(
		requestID(requestIDs),
		logRequests(logger),
		writeDeadline(writeDeadlineFor),
		recoverPanics(logger, headers, apiOr(api.WriteInternalError, plainError(http.StatusInternalServerError))),
		headers.middleware,
		warnUntrustedForwarding(logger, trusted),
	)

	// Liveness: the process answers. It never touches the database, so a database outage doesn't restart it.
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { writeText(w, http.StatusOK, "ok") })
	// Readiness: the database answers too. Log only the transitions, not every probe.
	var ready atomic.Bool
	ready.Store(true)
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			if ready.Swap(false) {
				logger.WarnContext(ctx, "not ready", "error", err)
			}
			writeText(w, http.StatusServiceUnavailable, "database unavailable")
			return
		}
		if !ready.Swap(true) {
			logger.InfoContext(ctx, "ready")
		}
		writeText(w, http.StatusOK, "ok")
	})

	r.Route(api.Prefix, func(r chi.Router) { api.New(r, deps) })

	spa := spaHandler(web.Dist())
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case isAPI(r.URL.Path):
			api.WriteNotFound(w, r)
		case isReserved(r.URL.Path):
			http.NotFound(w, r)
		default:
			spa.ServeHTTP(w, r)
		}
	})
	r.MethodNotAllowed(apiOr(api.WriteMethodNotAllowed, plainError(http.StatusMethodNotAllowed)))
	return r
}

func isAPI(urlPath string) bool { return urlPath == "/api" || strings.HasPrefix(urlPath, "/api/") }

// apiOr sends API requests to apiHandler and all others to other.
func apiOr(apiHandler, other http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if isAPI(r.URL.Path) {
			apiHandler(w, r)
			return
		}
		other(w, r)
	}
}

func plainError(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, http.StatusText(status), status) }
}

func writeText(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body + "\n"))
}

// waitForMail waits at most d for emails still being sent when shutting down. On timeout it logs how many were
// still in flight, never their addresses or contents.
func waitForMail(authService *auth.Service, logger *slog.Logger, d time.Duration) {
	if n := authService.WaitTimeout(d); n > 0 {
		logger.Warn("gave up waiting for emails still being sent", "in_flight", n)
	}
}
