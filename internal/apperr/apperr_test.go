package apperr

import (
	"errors"
	"fmt"
	"testing"
)

func TestConstructors(t *testing.T) {
	cause := errors.New("connection refused")
	tests := []struct {
		err  *Error
		kind Kind
		code string
	}{
		{Invalid("slug", "too long"), KindInvalid, CodeInvalid},
		{Unauthorized("sign in"), KindUnauthorized, CodeUnauthorized},
		{Forbidden("", "no"), KindForbidden, CodeForbidden},
		{Forbidden("step_up_required", "confirm with TOTP"), KindForbidden, "step_up_required"},
		{NotFound("no such skill"), KindNotFound, CodeNotFound},
		{Conflict("", "changed"), KindConflict, CodeConflict},
		{Conflict("slug_taken", "taken"), KindConflict, "slug_taken"},
		{Internal(cause), KindInternal, CodeInternal},
	}
	for _, tt := range tests {
		if tt.err.Kind != tt.kind || tt.err.Code != tt.code {
			t.Errorf("%v: kind %v code %q, want %v %q", tt.err, tt.err.Kind, tt.err.Code, tt.kind, tt.code)
		}
	}
}

func TestAsFindsWrappedErrors(t *testing.T) {
	cause := errors.New("boom")
	err := fmt.Errorf("create skill: %w", Internal(cause))
	e, ok := As(err)
	if !ok || e.Kind != KindInternal || !errors.Is(err, cause) {
		t.Fatalf("As = %v, %v", e, ok)
	}
	if !IsKind(err, KindInternal) || IsKind(err, KindNotFound) || !IsCode(err, CodeInternal) {
		t.Error("IsKind/IsCode disagree with the error")
	}
	if _, ok := As(cause); ok {
		t.Error("a plain error is not an *Error")
	}
}
