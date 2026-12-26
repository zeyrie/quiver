package api_test

import (
	"net/http"
	"strings"
	"testing"
)

type orderList struct {
	Instructions []struct {
		Slug     string `json:"slug"`
		Position int    `json:"position"`
	} `json:"instructions"`
}

func (l orderList) slugs() string {
	var s []string
	for _, i := range l.Instructions {
		s = append(s, i.Slug)
	}
	return strings.Join(s, ",")
}

// PUT /instructions/order: the new order in one request, its problems, and a fragment whose slug is "order" still
// reachable at /instructions/order with the other methods.
func TestReorderInstructionsAPI(t *testing.T) {
	a := newTestAPI(t)
	for i, slug := range []string{"order", "b", "c"} {
		rec := a.json(http.MethodPost, "/api/v1/instructions", "alice", map[string]any{
			"slug": slug, "title": slug, "position": i * 10, "body": slug + " body",
		})
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", slug, rec.Code, rec.Body)
		}
	}

	rec := a.json(http.MethodPut, "/api/v1/instructions/order", "alice", map[string]any{"slugs": []string{"c", "order", "b"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("reorder = %d %s", rec.Code, rec.Body)
	}
	got := decode[orderList](t, rec)
	if got.slugs() != "c,order,b" || got.Instructions[0].Position != 0 || got.Instructions[1].Position != 10 || got.Instructions[2].Position != 20 {
		t.Errorf("reorder answer = %+v", got)
	}
	if list := decode[orderList](t, a.json(http.MethodGet, "/api/v1/instructions", "alice", nil)); list.slugs() != "c,order,b" {
		t.Errorf("list after reorder = %s", list.slugs())
	}

	// The fragment called "order" is still a fragment for GET, PATCH and DELETE.
	if rec := a.json(http.MethodGet, "/api/v1/instructions/order", "alice", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "order body") {
		t.Errorf("get fragment \"order\" = %d %s", rec.Code, rec.Body)
	}
	if rec := a.json(http.MethodPatch, "/api/v1/instructions/order", "alice", map[string]any{"title": "Renamed"}); rec.Code != http.StatusOK {
		t.Errorf("patch fragment \"order\" = %d %s", rec.Code, rec.Body)
	}

	// Stale lists are 409 stale_order; malformed ones 422.
	p := wantProblem(t, a.json(http.MethodPut, "/api/v1/instructions/order", "alice", map[string]any{"slugs": []string{"c", "order"}}),
		http.StatusConflict, "stale_order")
	if !strings.Contains(p.Detail, `missing "b"`) {
		t.Errorf("stale detail = %q", p.Detail)
	}
	wantProblem(t, a.json(http.MethodPut, "/api/v1/instructions/order", "alice", map[string]any{"slugs": []string{"c", "order", "b", "nope"}}),
		http.StatusConflict, "stale_order")
	wantProblem(t, a.json(http.MethodPut, "/api/v1/instructions/order", "alice", map[string]any{"slugs": []string{"c", "order", "b", "b"}}),
		http.StatusUnprocessableEntity, "invalid")
	wantProblem(t, a.json(http.MethodPut, "/api/v1/instructions/order", "alice", map[string]any{"slugs": []string{"c", "order", "B"}}),
		http.StatusUnprocessableEntity, "invalid")
	wantProblem(t, a.json(http.MethodPut, "/api/v1/instructions/order", "alice", map[string]any{}),
		http.StatusUnprocessableEntity, "invalid")
	wantProblem(t, a.json(http.MethodPut, "/api/v1/instructions/order", "alice", map[string]any{"slugs": "c"}),
		http.StatusUnprocessableEntity, "invalid")
	wantProblem(t, a.json(http.MethodPut, "/api/v1/instructions/order", "alice", map[string]any{"slugs": make([]string, 10_001)}),
		http.StatusUnprocessableEntity, "invalid")

	// Bob doesn't see alice's fragments: her list is stale for him, and his empty list is fine.
	wantProblem(t, a.json(http.MethodPut, "/api/v1/instructions/order", "bob", map[string]any{"slugs": []string{"c", "order", "b"}}),
		http.StatusConflict, "stale_order")
	if rec := a.json(http.MethodPut, "/api/v1/instructions/order", "bob", map[string]any{"slugs": []string{}}); rec.Code != http.StatusOK {
		t.Errorf("bob's empty reorder = %d %s", rec.Code, rec.Body)
	}

	// Archiving the fragment called "order" still works, and it then can't be in the list.
	if rec := a.json(http.MethodDelete, "/api/v1/instructions/order", "alice", nil); rec.Code != http.StatusOK {
		t.Errorf("archive fragment \"order\" = %d %s", rec.Code, rec.Body)
	}
	wantProblem(t, a.json(http.MethodPut, "/api/v1/instructions/order", "alice", map[string]any{"slugs": []string{"c", "order", "b"}}),
		http.StatusConflict, "stale_order")
	if rec := a.json(http.MethodPut, "/api/v1/instructions/order", "alice", map[string]any{"slugs": []string{"b", "c"}}); rec.Code != http.StatusOK {
		t.Errorf("reorder without the archived one = %d %s", rec.Code, rec.Body)
	}
}
