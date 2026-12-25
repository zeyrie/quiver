package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A path with a query string keeps the query as a query (it used to be escaped into the path).
func TestQueryStringStaysAQuery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/base/api/v1/skills" || r.URL.Query().Get("include_archived") != "true" {
			problem(w, 404, "not_found", r.URL.String())
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"skills": []map[string]any{{"slug": "a"}}})
	}))
	defer srv.Close()
	c, err := New(srv.URL+"/base/", "qv_pat_TESTONLYNOTAREALTOKEN", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	skills, err := c.ListSkills(context.Background())
	if err != nil || len(skills) != 1 || skills[0].Slug != "a" {
		t.Fatalf("ListSkills = %+v, %v", skills, err)
	}
}

// Grant pickup outcomes map to the enrollment poll's: pending keeps waiting; the others are errors.
func TestPickUpGrantOutcomes(t *testing.T) {
	status, code := 0, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if status == 200 {
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "qv_pat_x", "expires_in": 3600, "scopes": []string{"library:import"}})
			return
		}
		problem(w, status, code, "")
	}))
	defer srv.Close()
	c, err := New(srv.URL, fakeToken, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status  int
		code    string
		pending bool
		fails   bool
	}{
		{428, "authorization_pending", true, false},
		{410, "expired_token", false, true},
		{403, "access_denied", false, true},
		{400, "invalid_grant", false, true},
		{200, "", false, false},
	} {
		status, code = tc.status, tc.code
		got, err := c.PickUpGrant(context.Background(), "g1")
		if (err != nil) != tc.fails || (err == nil && got.Pending != tc.pending) {
			t.Errorf("%d %s: %+v, %v", tc.status, tc.code, got, err)
		}
		if tc.status == 200 && (err != nil || got.Token != "qv_pat_x") {
			t.Errorf("token not returned: %+v %v", got, err)
		}
	}
}
