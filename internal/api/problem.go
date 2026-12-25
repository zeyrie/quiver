package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/zeyrie/quiver/internal/apperr"
)

// Problem is the API's one error shape: RFC 9457 problem details plus a machine-readable code. Every error
// response uses it: domain errors, Huma's own validation errors and unexpected failures.
type Problem struct {
	Status    int            `json:"status" example:"404" doc:"HTTP status code"`
	Title     string         `json:"title" example:"Not Found" doc:"Short summary of the status"`
	Detail    string         `json:"detail,omitempty" doc:"What went wrong, safe to show to people"`
	Code      string         `json:"code" example:"not_found" doc:"Machine-readable error code; branch on this, not on messages"`
	Errors    []InvalidInput `json:"errors,omitempty" nullable:"false" doc:"The parts of the input that are wrong, one each"`
	RequestID string         `json:"request_id,omitempty" doc:"Quote this when reporting a problem"`
}

// InvalidInput says what is wrong with one part of the input. It leaves out the value, which may be a secret.
type InvalidInput struct {
	Location string `json:"location,omitempty" example:"body.slug" doc:"Where it is: body., query., path. or header. and its name"`
	Message  string `json:"message" doc:"What is wrong with it"`
}

// Error implements error.
func (p *Problem) Error() string {
	if p.Detail != "" {
		return p.Detail
	}
	return p.Title
}

// GetStatus implements huma.StatusError.
func (p *Problem) GetStatus() int { return p.Status }

// ContentType makes Huma send problems as application/problem+json.
func (p *Problem) ContentType(string) string { return "application/problem+json" }

// fail turns err into the problem a handler returns. Application errors keep their status, code and message;
// anything else is logged with the request ID and answered with a generic message.
func fail(ctx context.Context, logger *slog.Logger, err error) error {
	e, ok := apperr.As(err)
	if !ok || e.Kind == apperr.KindInternal {
		logFailure(ctx, logger, err)
		return internalProblem(ctx, http.StatusInternalServerError)
	}
	p := newProblem(ctx, statusFor(e.Kind), e.Code, e.Message)
	if e.Field != "" {
		p.Errors = []InvalidInput{{Location: e.Field, Message: e.Message}}
	}
	if e.Kind == apperr.KindRateLimited && e.RetryAfter > 0 {
		return huma.ErrorWithHeaders(p, http.Header{"Retry-After": {retryAfterSeconds(e.RetryAfter)}})
	}
	return p
}

// retryAfterSeconds rounds up to whole seconds, as Retry-After needs.
func retryAfterSeconds(d time.Duration) string {
	return strconv.FormatInt(int64((d+time.Second-1)/time.Second), 10)
}

func statusFor(kind apperr.Kind) int {
	switch kind {
	case apperr.KindInvalid:
		return http.StatusUnprocessableEntity // the status Huma uses for schema validation
	case apperr.KindUnauthorized:
		return http.StatusUnauthorized
	case apperr.KindForbidden:
		return http.StatusForbidden
	case apperr.KindNotFound:
		return http.StatusNotFound
	case apperr.KindConflict:
		return http.StatusConflict
	case apperr.KindRateLimited:
		return http.StatusTooManyRequests
	case apperr.KindTooLarge:
		return http.StatusRequestEntityTooLarge
	case apperr.KindTooManyRequests:
		return http.StatusTooManyRequests
	default:
		return http.StatusInternalServerError
	}
}

func newProblem(ctx context.Context, status int, code, detail string) *Problem {
	return &Problem{
		Status:    status,
		Title:     http.StatusText(status),
		Code:      code,
		Detail:    detail,
		RequestID: middleware.GetReqID(ctx),
	}
}

// internalProblem answers unexpected errors, whose details are never shown. The request ID leads from the
// response to the log.
func internalProblem(ctx context.Context, status int) *Problem {
	detail := "something went wrong on the server"
	if id := middleware.GetReqID(ctx); id != "" {
		detail += "; quote request ID " + id + " when reporting it"
	}
	return newProblem(ctx, status, apperr.CodeInternal, detail)
}

func logFailure(ctx context.Context, logger *slog.Logger, err error) {
	logger.ErrorContext(ctx, "request failed", "error", err, "request_id", middleware.GetReqID(ctx))
}

func codeForStatus(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return apperr.CodeInvalid
	case http.StatusUnauthorized:
		return apperr.CodeUnauthorized
	case http.StatusForbidden:
		return apperr.CodeForbidden
	case http.StatusNotFound:
		return apperr.CodeNotFound
	case http.StatusConflict:
		return apperr.CodeConflict
	case http.StatusTooManyRequests:
		return apperr.CodeRateLimited
	default: // e.g. 405 → "method_not_allowed", 413 → "request_entity_too_large"
		return strings.ReplaceAll(strings.ToLower(http.StatusText(status)), " ", "_")
	}
}

// humaError replaces Huma's error constructors so its own errors (validation, unhandled failures) use the same
// Problem shape and never leak internal error text. Errors from fail are Problems already and don't get here.
func humaError(ctx context.Context, status int, msg string, errs ...error) huma.StatusError {
	if status >= http.StatusInternalServerError {
		logFailure(ctx, loggerFrom(ctx), errors.Join(errs...))
		return internalProblem(ctx, status)
	}
	p := newProblem(ctx, status, codeForStatus(status), msg)
	for _, err := range errs {
		var d huma.ErrorDetailer
		switch {
		case errors.As(err, &d):
			detail := d.ErrorDetail()
			p.Errors = append(p.Errors, InvalidInput{Location: detail.Location, Message: detail.Message})
		case err != nil:
			p.Errors = append(p.Errors, InvalidInput{Message: err.Error()})
		}
	}
	return p
}

// useProblems installs humaError. Huma only offers its error constructors as package variables, so this is the
// one place that sets globals; it runs before any operation is registered.
var useProblems = sync.OnceFunc(func() {
	huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
		return humaError(context.Background(), status, msg, errs...)
	}
	huma.NewErrorWithContext = func(ctx huma.Context, status int, msg string, errs ...error) huma.StatusError {
		return humaError(ctx.Context(), status, msg, errs...)
	}
})

type loggerKey struct{}

// withLogger puts logger in the request's context for humaError, which Huma calls without one.
func withLogger(logger *slog.Logger) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		next(huma.WithValue(ctx, loggerKey{}, logger))
	}
}

// fallbackLogger is used when Huma calls humaError without a request context, where the middleware's logger isn't
// available (huma.NewError). The server sets it to its logger; until then, slog.Default().
var fallbackLogger atomic.Pointer[slog.Logger]

// SetFallbackLogger sets the logger for errors reported without a request context. Nil restores slog.Default().
func SetFallbackLogger(logger *slog.Logger) {
	if logger == nil {
		fallbackLogger.Store(nil)
		return
	}
	fallbackLogger.Store(logger)
}

func loggerFrom(ctx context.Context) *slog.Logger {
	if logger, ok := ctx.Value(loggerKey{}).(*slog.Logger); ok {
		return logger
	}
	if logger := fallbackLogger.Load(); logger != nil {
		return logger
	}
	return slog.Default()
}

// WriteNotFound answers a request for an unknown API path.
func WriteNotFound(w http.ResponseWriter, r *http.Request) {
	writeProblem(w, newProblem(r.Context(), http.StatusNotFound, apperr.CodeNotFound, "no such API endpoint"))
}

// WriteMethodNotAllowed answers a request whose API path exists, but not for its method.
func WriteMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	const status = http.StatusMethodNotAllowed
	writeProblem(w, newProblem(r.Context(), status, codeForStatus(status), "this endpoint doesn't support "+r.Method))
}

// WriteInternalError answers an API request that failed unexpectedly, e.g. with a panic. The caller logs the
// cause.
func WriteInternalError(w http.ResponseWriter, r *http.Request) {
	writeProblem(w, internalProblem(r.Context(), http.StatusInternalServerError))
}

func writeProblem(w http.ResponseWriter, p *Problem) {
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Type", p.ContentType(""))
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(p)
}
