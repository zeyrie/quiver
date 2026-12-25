package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/zeyrie/quiver/internal/apperr"
)

func serve(t *testing.T, h http.Handler, method, target string, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req = req.WithContext(context.WithValue(req.Context(), middleware.RequestIDKey, "req-1"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return v
}

func TestGetMeta(t *testing.T) {
	router := chi.NewRouter()
	New(router, Deps{Build: BuildInfo{Version: "1.2.3", Commit: "abc1234"}})
	rec := serve(t, router, http.MethodGet, "/meta", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if meta := decode[Meta](t, rec); meta != (Meta{Version: "1.2.3", Commit: "abc1234"}) {
		t.Errorf("meta = %+v", meta)
	}
}

// failingAPI has an operation that fails with err, and one with a validated body.
func failingAPI(t *testing.T, err error) (http.Handler, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	router := chi.NewRouter()
	api := New(router, Deps{Logger: logger})
	public := func(method, path string) huma.Operation {
		return withAccess(huma.Operation{OperationID: method + path, Method: method, Path: path}, AccessPublic)
	}
	huma.Register(api, public(http.MethodGet, "/fail"), func(ctx context.Context, _ *struct{}) (*struct{}, error) {
		return nil, fail(ctx, logger, err)
	})
	huma.Register(api, public(http.MethodPost, "/things"), func(context.Context, *struct {
		Body struct {
			Title string `json:"title" maxLength:"5"`
		}
	}) (*struct{}, error) {
		return nil, nil
	})
	huma.Register(api, public(http.MethodGet, "/unwrapped"), func(context.Context, *struct{}) (*struct{}, error) {
		return nil, err // a handler that forgot fail
	})
	return router, &logs
}

func TestFailMapsApplicationErrors(t *testing.T) {
	tests := []struct {
		err    error
		status int
		code   string
	}{
		{apperr.Invalid("slug", "too long"), http.StatusUnprocessableEntity, "invalid"},
		{apperr.Unauthorized("sign in first"), http.StatusUnauthorized, "unauthorized"},
		{apperr.Forbidden("step_up_required", "confirm with TOTP"), http.StatusForbidden, "step_up_required"},
		{apperr.NotFound("no such skill"), http.StatusNotFound, "not_found"},
		{fmt.Errorf("wrapped: %w", apperr.Conflict("slug_taken", "taken")), http.StatusConflict, "slug_taken"},
		{apperr.RateLimited("slow down", 1500*time.Millisecond), http.StatusTooManyRequests, "rate_limited"},
		{apperr.TooLarge("quota_exceeded", "over quota"), http.StatusRequestEntityTooLarge, "quota_exceeded"},
	}
	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			h, _ := failingAPI(t, tt.err)
			rec := serve(t, h, http.MethodGet, "/fail", "")
			p := decode[Problem](t, rec)
			e, _ := apperr.As(tt.err)
			switch {
			case rec.Code != tt.status, p.Status != tt.status:
				t.Errorf("status = %d / %d, want %d", rec.Code, p.Status, tt.status)
			case rec.Header().Get("Content-Type") != "application/problem+json":
				t.Errorf("content type = %q", rec.Header().Get("Content-Type"))
			case p.Code != tt.code, p.Detail != e.Message, p.RequestID != "req-1":
				t.Errorf("problem = %+v", p)
			case e.Kind == apperr.KindRateLimited && rec.Header().Get("Retry-After") != "2":
				t.Errorf("Retry-After = %q, want 2 (rounded up)", rec.Header().Get("Retry-After"))
			}
		})
	}
}

// Internal errors and plain errors never show their text to the client, and are logged instead.
func TestInternalErrorsDontLeak(t *testing.T) {
	const secret = "password=hunter2 at db.internal:5432"
	for _, err := range []error{errors.New(secret), apperr.Internal(errors.New(secret))} {
		for _, path := range []string{"/fail", "/unwrapped"} {
			h, logs := failingAPI(t, err)
			rec := serve(t, h, http.MethodGet, path, "")
			p := decode[Problem](t, rec)
			if rec.Code != http.StatusInternalServerError || p.Code != "internal" {
				t.Errorf("%s: %d %+v", path, rec.Code, p)
			}
			if strings.Contains(rec.Body.String(), "hunter2") {
				t.Errorf("%s: response leaks the cause: %s", path, rec.Body)
			}
			if !strings.Contains(p.Detail, "req-1") {
				t.Errorf("%s: detail doesn't quote the request ID: %q", path, p.Detail)
			}
			if !strings.Contains(logs.String(), "hunter2") || !strings.Contains(logs.String(), "req-1") {
				t.Errorf("%s: cause or request ID not logged: %s", path, logs)
			}
		}
	}
}

func TestValidationErrorsAreProblems(t *testing.T) {
	h, _ := failingAPI(t, nil)
	rec := serve(t, h, http.MethodPost, "/things", `{"title":"far too long"}`)
	p := decode[Problem](t, rec)
	if rec.Code != http.StatusUnprocessableEntity || p.Code != "invalid" || len(p.Errors) != 1 || p.Errors[0].Location != "body.title" {
		t.Errorf("%d %+v", rec.Code, p)
	}
	if strings.Contains(rec.Body.String(), "far too long") {
		t.Errorf("problem repeats the input value: %s", rec.Body)
	}
}

// Huma's context-less error constructor logs the cause to the fallback logger the server sets, and still hides
// it from the client.
func TestHumaNewErrorUsesFallbackLogger(t *testing.T) {
	useProblems()
	var logs bytes.Buffer
	SetFallbackLogger(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { SetFallbackLogger(nil) })
	const secret = "connection to db with password=hunter2 failed"
	err := huma.NewError(http.StatusInternalServerError, "boom", errors.New(secret))
	p, ok := err.(*Problem)
	if !ok {
		t.Fatalf("huma.NewError returned %T, want *Problem", err)
	}
	if p.Status != http.StatusInternalServerError || p.Code != apperr.CodeInternal {
		t.Errorf("problem = %+v", p)
	}
	if strings.Contains(p.Detail, "hunter2") || strings.Contains(p.Detail, secret) {
		t.Errorf("client detail leaks the cause: %q", p.Detail)
	}
	if !strings.Contains(logs.String(), "hunter2") {
		t.Errorf("fallback logger didn't receive the error: %s", logs.String())
	}
}

// api/openapi.yaml is generated (`task gen`); it must match the code.
func TestOpenAPIDocumentIsUpToDate(t *testing.T) {
	want, err := Spec()
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("api/openapi.yaml is out of date; run `task gen`")
	}
}
