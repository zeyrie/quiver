// Package apperr defines transport-agnostic application errors. Domain and store code return these; the API
// layer turns them into RFC 9457 problem+json in one place (internal/api). Anything that isn't an *Error, and
// every KindInternal error, is answered with a generic message: its details only go to the log.
package apperr

import (
	"errors"
	"fmt"
	"time"
)

// Kind classifies an error; transports map each kind to a status.
type Kind int

// Error kinds.
const (
	KindInternal        Kind = iota // a bug or an unavailable dependency; details are never shown
	KindInvalid                     // bad input
	KindUnauthorized                // missing or invalid credentials
	KindForbidden                   // the caller may not do this
	KindNotFound                    // the resource doesn't exist (or the caller may not know it exists)
	KindConflict                    // the request conflicts with the current state
	KindRateLimited                 // the caller asked too often; RetryAfter says when to come back
	KindTooLarge                    // the request is too large (HTTP 413)
	KindTooManyRequests             // the caller has too many requests in flight (HTTP 429)
)

// Machine-readable codes. Clients branch on these, never on messages.
const (
	CodeInternal     = "internal"
	CodeInvalid      = "invalid"
	CodeUnauthorized = "unauthorized"
	CodeForbidden    = "forbidden"
	CodeNotFound     = "not_found"
	CodeConflict     = "conflict"
	CodeRateLimited  = "rate_limited"
	CodeTooLarge     = "too_large"
	CodeTooMany      = "too_many_requests"
)

// Error is an application error. Everything except Err is safe to show to clients.
type Error struct {
	Kind    Kind
	Code    string
	Message string
	Field   string // optional: the input field the error is about
	Err     error  // optional: the underlying cause, for logs only
	// RetryAfter is how long a rate-limited caller should wait (KindRateLimited only).
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.Err)
	}
	return e.Message
}

func (e *Error) Unwrap() error { return e.Err }

// Invalid reports bad input, optionally tied to a field.
func Invalid(field, msg string) *Error {
	return &Error{Kind: KindInvalid, Code: CodeInvalid, Field: field, Message: msg}
}

// Unauthorized reports missing or invalid credentials.
func Unauthorized(msg string) *Error {
	return &Error{Kind: KindUnauthorized, Code: CodeUnauthorized, Message: msg}
}

// Forbidden refuses a caller who may not do this. code says why, e.g. "step_up_required"; empty means
// "forbidden".
func Forbidden(code, msg string) *Error {
	if code == "" {
		code = CodeForbidden
	}
	return &Error{Kind: KindForbidden, Code: code, Message: msg}
}

// NotFound reports a missing resource.
func NotFound(msg string) *Error {
	return &Error{Kind: KindNotFound, Code: CodeNotFound, Message: msg}
}

// Conflict reports a state conflict. code says which, e.g. "slug_taken"; empty means "conflict".
func Conflict(code, msg string) *Error {
	if code == "" {
		code = CodeConflict
	}
	return &Error{Kind: KindConflict, Code: code, Message: msg}
}

// RateLimited refuses a caller who asked too often, until retryAfter has passed.
func RateLimited(msg string, retryAfter time.Duration) *Error {
	return &Error{Kind: KindRateLimited, Code: CodeRateLimited, Message: msg, RetryAfter: retryAfter}
}

// TooLarge reports a request that is too large. code says which limit, e.g. "quota_exceeded"; empty means
// "too_large".
func TooLarge(code, msg string) *Error {
	if code == "" {
		code = CodeTooLarge
	}
	return &Error{Kind: KindTooLarge, Code: code, Message: msg}
}

// TooManyRequests asks the caller to slow down and retry later.
func TooManyRequests(msg string) *Error {
	return &Error{Kind: KindTooManyRequests, Code: CodeTooMany, Message: msg}
}

// Internal wraps an unexpected error. Clients only ever see a generic message.
func Internal(err error) *Error {
	return &Error{Kind: KindInternal, Code: CodeInternal, Message: "internal error", Err: err}
}

// As extracts an *Error from err's chain.
func As(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}

// IsKind reports whether err is an application error of kind k.
func IsKind(err error, k Kind) bool {
	e, ok := As(err)
	return ok && e.Kind == k
}

// IsCode reports whether err is an application error with code.
func IsCode(err error, code string) bool {
	e, ok := As(err)
	return ok && e.Code == code
}
