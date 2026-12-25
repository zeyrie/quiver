package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"runtime/debug"
	"sync"
	"time"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/zeyrie/gokit/ids"
)

// requestID gives every request a new ID, in the X-Request-ID response header and in the context where
// middleware.GetReqID finds it. An ID sent by the client is ignored: it would let anyone forge log lines.
func requestID(source ids.Source) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := source.New().String()
			w.Header().Set("X-Request-ID", id)
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), middleware.RequestIDKey, id)))
		})
	}
}

// logRequests writes one line per request. Query strings are left out: they may carry tokens.
func logRequests(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r)
			status := ww.Status()
			if status == 0 {
				status = http.StatusOK
			}
			level := slog.LevelInfo
			if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
				level = slog.LevelDebug
			}
			logger.Log(r.Context(), level, "request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", status,
				"bytes", ww.BytesWritten(),
				"duration", time.Since(start),
				"request_id", middleware.GetReqID(r.Context()),
			)
		})
	}
}

// recoverPanics logs a panic with its stack and answers with respond, unless the handler wrote a response
// already. In that case it aborts the connection (http.ErrAbortHandler) instead of corrupting the response.
func recoverPanics(logger *slog.Logger, respond http.HandlerFunc) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			requestID := w.Header().Get("X-Request-ID")
			defer func() {
				rec := recover()
				if rec == nil {
					return
				}
				if rec == http.ErrAbortHandler { //nolint:errorlint // compared as net/http does
					panic(rec)
				}
				logger.ErrorContext(r.Context(), "panic", "error", fmt.Sprint(rec), "stack", string(debug.Stack()),
					"request_id", middleware.GetReqID(r.Context()))
				if ww.Status() != 0 {
					panic(http.ErrAbortHandler)
				}
				h := ww.Header()
				clear(h)
				setSecurityHeaders(h)
				if requestID != "" {
					h.Set("X-Request-ID", requestID)
				}
				respond(ww, r)
			}()
			next.ServeHTTP(ww, r)
		})
	}
}

// contentSecurityPolicy lets the console load only its own scripts, styles and connections. The built console
// (web/dist) has no inline scripts or styles; the TOTP QR code is a data: image.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
	"font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// warnUntrustedForwarding logs one warning when a request arrives from a private address with X-Forwarded-For while
// no trusted proxies are configured: the server is most likely behind a reverse proxy that it doesn't believe, so every
// client looks like the proxy (shared rate limits, the proxy's address in the session list). The header itself is
// ignored either way (clientip).
func warnUntrustedForwarding(logger *slog.Logger, trusted []netip.Prefix) func(http.Handler) http.Handler {
	var once sync.Once
	return func(next http.Handler) http.Handler {
		if len(trusted) > 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Forwarded-For") != "" {
				if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
					if a := ap.Addr().Unmap(); a.IsPrivate() || a.IsLoopback() {
						once.Do(func() {
							logger.WarnContext(r.Context(), "request forwarded by a proxy that isn't trusted; set "+
								"QUIVER_TRUSTED_PROXIES to the reverse proxy's network (docs/10-self-hosting.md)",
								"proxy", a.String())
						})
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// securityHeaders sets headers that are right for every response.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w.Header())
		next.ServeHTTP(w, r)
	})
}

func setSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-Frame-Options", "DENY")
}

// writeDeadline bounds how long a handler may take to write its response. It's best effort: a ResponseWriter that
// can't set deadlines (http.ErrNotSupported, e.g. in tests) runs without one. A future streaming route (SSE) must
// opt out by extending its own deadline with http.NewResponseController(w).SetWriteDeadline(time.Time{}).
func writeDeadline(d time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d))
			next.ServeHTTP(w, r)
		})
	}
}
