package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/go-chi/chi/v5"
	"github.com/zeyrie/gokit/ids"

	"github.com/zeyrie/quiver/internal/api"
	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/auth/authtest"
	"github.com/zeyrie/quiver/internal/content"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/store"
)

// sessionCookie is the session cookie's name: the test server's public URL is https.
const sessionCookie = "__Host-" + api.SessionCookieName

type testAPI struct {
	t        *testing.T
	f        *authtest.Fixture
	st       *store.Store
	svc      *library.Service
	h        http.Handler
	alice    uuid.UUID
	bob      uuid.UUID
	sessions map[string]string // who → session token
	users    int
}

// newTestAPI serves the API with the real sign-in service and guard. Requests choose who they come from by name;
// each name is a user who signed in through QVR-4's setup flow and sends that session's cookie.
func newTestAPI(t *testing.T, opts ...library.Option) *testAPI {
	t.Helper()
	f := authtest.NewWithConns(t, 8)
	svc := library.New(f.Store, events.NewRecorder(f.Clock), &ids.Sequence{}, f.Clock, opts...)
	router := chi.NewRouter()
	router.Route(api.Prefix, func(r chi.Router) {
		api.New(r, api.Deps{Logger: f.Logger, Auth: f.Auth, PublicURL: authtest.PublicURL, Library: svc})
	})
	a := &testAPI{t: t, f: f, st: f.Store, svc: svc, h: router, sessions: map[string]string{}}
	a.alice = a.signIn("alice", true)
	a.bob = a.signIn("bob", false)
	return a
}

// signIn creates a user who finishes setup (TOTP included) and remembers their session under name.
func (a *testAPI) signIn(name string, owner bool) uuid.UUID {
	a.t.Helper()
	setUp := a.f.CreateAndSetUp(name, name+"@example.com", owner)
	a.sessions[name] = setUp.Session.Token
	return setUp.User.ID
}

// newUser signs in another user and returns the name to act as them.
func (a *testAPI) newUser() string {
	a.t.Helper()
	a.users++
	name := fmt.Sprintf("user%d", a.users)
	a.signIn(name, false)
	return name
}

func (a *testAPI) do(method, target, who string, body io.Reader, contentType string, headers map[string]string) *httptest.ResponseRecorder {
	a.t.Helper()
	req := httptest.NewRequest(method, target, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if who != "" {
		token, ok := a.sessions[who]
		if !ok {
			a.t.Fatalf("no signed-in user %q", who)
		}
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	return rec
}

func (a *testAPI) json(method, target, who string, body any) *httptest.ResponseRecorder {
	a.t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	return a.do(method, target, who, r, "application/json", nil)
}

func (a *testAPI) raw(method, target, who string, body []byte) *httptest.ResponseRecorder {
	a.t.Helper()
	return a.do(method, target, who, bytes.NewReader(body), "application/octet-stream", nil)
}

func (a *testAPI) multipartSkill(target, who, message string, tarGz []byte) *httptest.ResponseRecorder {
	a.t.Helper()
	var fields map[string]string
	if message != "" {
		fields = map[string]string{"message": message}
	}
	return a.multipartSkillFields(target, who, fields, tarGz)
}

// multipartSkillFields sends a tar.gz in the "file" field plus the given text fields, in name order.
func (a *testAPI) multipartSkillFields(target, who string, fields map[string]string, tarGz []byte) *httptest.ResponseRecorder {
	a.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := mw.WriteField(name, fields[name]); err != nil {
			a.t.Fatal(err)
		}
	}
	fw, err := mw.CreateFormFile("file", "skill.tar.gz")
	if err != nil {
		a.t.Fatal(err)
	}
	if _, err := fw.Write(tarGz); err != nil {
		a.t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		a.t.Fatal(err)
	}
	return a.do(http.MethodPost, target, who, &buf, mw.FormDataContentType(), nil)
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return v
}

func wantProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) api.Problem {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body %s", rec.Code, status, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("content type = %q, want application/problem+json", ct)
	}
	p := decode[api.Problem](t, rec)
	if p.Code != code || p.Status != status {
		t.Errorf("problem = %+v, want code %q status %d", p, code, status)
	}
	return p
}

func mdFor(slug, description string) string {
	return fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n# %s\n", slug, description, slug)
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func filesBody(files ...map[string]string) []map[string]string { return files }

func skillFile(path, data, mode string) map[string]string {
	return map[string]string{"path": path, "content_base64": b64(data), "mode": mode}
}

func tarGzFor(t *testing.T, files []content.File) []byte {
	t.Helper()
	tree, err := content.BuildTree(files)
	if err != nil {
		t.Fatal(err)
	}
	blobs := map[content.Hash][]byte{}
	for _, f := range files {
		blobs[content.HashBytes(f.Data)] = f.Data
	}
	var buf bytes.Buffer
	if err := content.ExportTarGz(&buf, tree, func(h content.Hash) ([]byte, error) { return blobs[h], nil }); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestLibraryEndpointsRequireActor(t *testing.T) {
	a := newTestAPI(t)
	zero := strings.Repeat("0", 64)
	endpoints := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/v1/skills", nil},
		{http.MethodPost, "/api/v1/skills", map[string]any{"slug": "x"}},
		{http.MethodGet, "/api/v1/skills/x", nil},
		{http.MethodPatch, "/api/v1/skills/x", map[string]any{"description": "d"}},
		{http.MethodDelete, "/api/v1/skills/x", nil},
		{http.MethodGet, "/api/v1/skills/x/versions", nil},
		{http.MethodPost, "/api/v1/skills/x/versions", map[string]any{"files": []any{}}},
		{http.MethodPost, "/api/v1/skills/x/versions/1/restore", map[string]any{}},
		{http.MethodPost, "/api/v1/blobs/missing", map[string]any{"sha256": []string{}}},
		{http.MethodGet, "/api/v1/blobs/" + zero, nil},
		{http.MethodPut, "/api/v1/blobs/" + zero, nil},
		{http.MethodGet, "/api/v1/instructions", nil},
		{http.MethodPost, "/api/v1/instructions", map[string]any{"slug": "x", "title": "x", "body": "x"}},
		{http.MethodGet, "/api/v1/instructions/x", nil},
		{http.MethodPatch, "/api/v1/instructions/x", map[string]any{}},
		{http.MethodPost, "/api/v1/instructions/x/versions", map[string]any{"body": "x", "base_version": 1}},
		{http.MethodDelete, "/api/v1/instructions/x", nil},
		{http.MethodPost, "/api/v1/instructions/x/unarchive", nil},
		{http.MethodGet, "/api/v1/instructions/x/versions", nil},
		{http.MethodPut, "/api/v1/instructions/order", map[string]any{"slugs": []string{}}},
		{http.MethodGet, "/api/v1/profiles/p/instructions/opencode", nil},
		{http.MethodGet, "/api/v1/profiles", nil},
		{http.MethodPost, "/api/v1/profiles", map[string]any{"slug": "x", "name": "x"}},
		{http.MethodGet, "/api/v1/profiles/p", nil},
		{http.MethodPatch, "/api/v1/profiles/p", map[string]any{}},
		{http.MethodDelete, "/api/v1/profiles/p", nil},
		{http.MethodGet, "/api/v1/profiles/p/items", nil},
		{http.MethodPut, "/api/v1/profiles/p/items", map[string]any{"base_revision": 1, "items": []any{}}},
		{http.MethodGet, "/api/v1/profiles/p/manifest", nil},
	}
	for _, ep := range endpoints {
		t.Run(ep.method+" "+ep.path, func(t *testing.T) {
			var rec *httptest.ResponseRecorder
			if ep.path == "/api/v1/blobs/"+zero && ep.method == http.MethodPut {
				rec = a.raw(ep.method, ep.path, "", []byte("x"))
			} else {
				rec = a.json(ep.method, ep.path, "", ep.body)
			}
			wantProblem(t, rec, http.StatusUnauthorized, auth.CodeSignInRequired)
		})
	}
}

func TestSkillsAPI(t *testing.T) {
	a := newTestAPI(t)
	// Create.
	rec := a.json(http.MethodPost, "/api/v1/skills", "alice", map[string]any{
		"slug":    "demo",
		"message": "first",
		"files":   filesBody(skillFile("SKILL.md", mdFor("demo", "A demo"), "0644"), skillFile("run.sh", "#!/bin/sh\n", "0755")),
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	created := decode[struct {
		Skill struct {
			ID             uuid.UUID `json:"id"`
			Slug           string    `json:"slug"`
			Description    string    `json:"description"`
			CurrentVersion int       `json:"current_version"`
		} `json:"skill"`
		Version struct {
			Version     int            `json:"version"`
			TreeSHA256  string         `json:"tree_sha256"`
			Frontmatter map[string]any `json:"frontmatter"`
		} `json:"version"`
		Warnings []struct{ Code string } `json:"warnings"`
	}](t, rec)
	if created.Skill.Slug != "demo" || created.Skill.Description != "A demo" || created.Skill.CurrentVersion != 1 {
		t.Errorf("created skill = %+v", created.Skill)
	}
	if created.Version.Version != 1 || !strings.HasPrefix(created.Version.TreeSHA256, "sha256:") || created.Version.Frontmatter["name"] != "demo" {
		t.Errorf("created version = %+v", created.Version)
	}
	if len(created.Warnings) != 0 {
		t.Errorf("warnings = %+v", created.Warnings)
	}

	// List and get.
	rec = a.json(http.MethodGet, "/api/v1/skills", "alice", nil)
	list := decode[struct {
		Skills []struct {
			Slug string `json:"slug"`
		} `json:"skills"`
	}](t, rec)
	if rec.Code != http.StatusOK || len(list.Skills) != 1 || list.Skills[0].Slug != "demo" {
		t.Errorf("list = %d %+v", rec.Code, list)
	}
	rec = a.json(http.MethodGet, "/api/v1/skills/demo", "alice", nil)
	detail := decode[struct {
		Skill struct {
			Slug string `json:"slug"`
		} `json:"skill"`
		Current struct {
			Version int `json:"version"`
		} `json:"current"`
	}](t, rec)
	if rec.Code != http.StatusOK || detail.Skill.Slug != "demo" || detail.Current.Version != 1 {
		t.Errorf("get = %d %+v", rec.Code, detail)
	}

	// Patch description.
	rec = a.json(http.MethodPatch, "/api/v1/skills/demo", "alice", map[string]any{"description": "Edited"})
	if got := decode[struct {
		Skill struct {
			Description string `json:"description"`
		} `json:"skill"`
	}](t, rec); rec.Code != http.StatusOK || got.Skill.Description != "Edited" {
		t.Errorf("patch = %d %+v", rec.Code, got)
	}

	// Push a version as JSON with base_version: current works, stale is 409, zero skips the check.
	rec = a.json(http.MethodPost, "/api/v1/skills/demo/versions", "alice", map[string]any{
		"message":      "v2",
		"files":        filesBody(skillFile("SKILL.md", mdFor("demo", "Second"), "0644")),
		"base_version": 1,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("version json = %d %s", rec.Code, rec.Body)
	}
	v2 := decode[struct {
		Version struct {
			Version     int    `json:"version"`
			CreatedFrom string `json:"created_from"`
		} `json:"version"`
	}](t, rec)
	if v2.Version.Version != 2 || v2.Version.CreatedFrom != "console" {
		t.Errorf("v2 = %+v", v2)
	}
	rec = a.json(http.MethodPost, "/api/v1/skills/demo/versions", "alice", map[string]any{
		"message":      "stale",
		"files":        filesBody(skillFile("SKILL.md", mdFor("demo", "Stale"), "0644")),
		"base_version": 1,
	})
	wantProblem(t, rec, http.StatusConflict, "stale_version")
	rec = a.json(http.MethodPost, "/api/v1/skills/demo/versions", "alice", map[string]any{
		"message":      "negative",
		"files":        filesBody(skillFile("SKILL.md", mdFor("demo", "Negative"), "0644")),
		"base_version": -1,
	})
	wantProblem(t, rec, http.StatusUnprocessableEntity, "invalid")
	rec = a.json(http.MethodPost, "/api/v1/skills/demo/versions", "alice", map[string]any{
		"message": "v3",
		"files":   filesBody(skillFile("SKILL.md", mdFor("demo", "Third"), "0644")),
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("version json without base = %d %s", rec.Code, rec.Body)
	}

	// Push a version as multipart tar.gz (what the CLI does), with a text base_version field.
	archive := tarGzFor(t, []content.File{
		{Path: "SKILL.md", Data: []byte(mdFor("demo", "From a tarball"))},
		{Path: "scripts/run.sh", Data: []byte("#!/bin/sh\n"), Mode: content.ModeExecutable},
	})
	rec = a.multipartSkill("/api/v1/skills/demo/versions", "alice", "from tar", archive)
	if rec.Code != http.StatusCreated {
		t.Fatalf("version multipart = %d %s", rec.Code, rec.Body)
	}
	v4 := decode[struct {
		Version struct {
			Version     int    `json:"version"`
			CreatedFrom string `json:"created_from"`
			Message     string `json:"message"`
		} `json:"version"`
	}](t, rec)
	if v4.Version.Version != 4 || v4.Version.CreatedFrom != "cli-push" || v4.Version.Message != "from tar" {
		t.Errorf("v4 = %+v", v4)
	}
	// A stale base_version in the form is 409; a non-numeric one is 422 invalid.
	rec = a.multipartSkillFields("/api/v1/skills/demo/versions", "alice", map[string]string{"base_version": "1"}, archive)
	wantProblem(t, rec, http.StatusConflict, "stale_version")
	rec = a.multipartSkillFields("/api/v1/skills/demo/versions", "alice", map[string]string{"base_version": "two"}, archive)
	wantProblem(t, rec, http.StatusUnprocessableEntity, "invalid")
	rec = a.multipartSkillFields("/api/v1/skills/demo/versions", "alice", map[string]string{"base_version": "4"}, archive)
	if rec.Code != http.StatusCreated {
		t.Fatalf("version multipart with base = %d %s", rec.Code, rec.Body)
	}

	// List versions (newest first) and restore version 1.
	rec = a.json(http.MethodGet, "/api/v1/skills/demo/versions", "alice", nil)
	versions := decode[struct {
		Versions []struct {
			Version    int    `json:"version"`
			TreeSHA256 string `json:"tree_sha256"`
		} `json:"versions"`
	}](t, rec)
	if len(versions.Versions) != 5 || versions.Versions[0].Version != 5 || versions.Versions[4].Version != 1 {
		t.Fatalf("versions = %+v", versions.Versions)
	}
	rec = a.json(http.MethodPost, "/api/v1/skills/demo/versions/1/restore", "alice", map[string]any{"message": "rollback"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("restore = %d %s", rec.Code, rec.Body)
	}
	restored := decode[struct {
		Version struct {
			Version    int    `json:"version"`
			TreeSHA256 string `json:"tree_sha256"`
			Message    string `json:"message"`
		} `json:"version"`
	}](t, rec)
	if restored.Version.Version != 6 || restored.Version.Message != "rollback" || restored.Version.TreeSHA256 != versions.Versions[4].TreeSHA256 {
		t.Errorf("restored = %+v", restored.Version)
	}
	rec = a.json(http.MethodPost, "/api/v1/skills/demo/versions/99/restore", "alice", map[string]any{})
	wantProblem(t, rec, http.StatusNotFound, "not_found")

	// Archive (DELETE) and conflict on pushing to an archived skill.
	rec = a.json(http.MethodDelete, "/api/v1/skills/demo", "alice", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("archive = %d %s", rec.Code, rec.Body)
	}
	archived := decode[struct {
		Skill struct {
			ArchivedAt *time.Time `json:"archived_at"`
		} `json:"skill"`
	}](t, rec)
	if archived.Skill.ArchivedAt == nil {
		t.Error("archived_at is empty")
	}
	rec = a.json(http.MethodGet, "/api/v1/skills", "alice", nil)
	if list := decode[struct {
		Skills []any `json:"skills"`
	}](t, rec); len(list.Skills) != 0 {
		t.Errorf("archived skill in default list: %+v", list)
	}
	rec = a.json(http.MethodGet, "/api/v1/skills?include_archived=true", "alice", nil)
	if list := decode[struct {
		Skills []any `json:"skills"`
	}](t, rec); len(list.Skills) != 1 {
		t.Errorf("include_archived list = %+v", list)
	}
	rec = a.json(http.MethodPost, "/api/v1/skills/demo/versions", "alice", map[string]any{
		"files": filesBody(skillFile("SKILL.md", mdFor("demo", "x"), "")),
	})
	wantProblem(t, rec, http.StatusConflict, "skill_archived")

	// Unarchive restores the listing and the skill; unarchiving twice is a 200 no-op.
	rec = a.json(http.MethodPost, "/api/v1/skills/demo/unarchive", "alice", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("unarchive = %d %s", rec.Code, rec.Body)
	}
	unarchived := decode[struct {
		Skill struct {
			Slug       string     `json:"slug"`
			ArchivedAt *time.Time `json:"archived_at"`
		} `json:"skill"`
	}](t, rec)
	if unarchived.Skill.Slug != "demo" || unarchived.Skill.ArchivedAt != nil {
		t.Errorf("unarchive = %+v", unarchived)
	}
	rec = a.json(http.MethodGet, "/api/v1/skills", "alice", nil)
	if list := decode[struct {
		Skills []any `json:"skills"`
	}](t, rec); len(list.Skills) != 1 {
		t.Errorf("list after unarchive = %+v", list)
	}
	if rec := a.json(http.MethodPost, "/api/v1/skills/demo/unarchive", "alice", nil); rec.Code != http.StatusOK {
		t.Errorf("second unarchive = %d %s", rec.Code, rec.Body)
	}
	wantProblem(t, a.json(http.MethodPost, "/api/v1/skills/demo/unarchive", "bob", nil), http.StatusNotFound, "not_found")

	// Duplicate slug conflict (bob can use the same slug independently).
	rec = a.json(http.MethodPost, "/api/v1/skills", "alice", map[string]any{"slug": "other", "files": filesBody(skillFile("SKILL.md", mdFor("other", "Other"), ""))})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create other = %d %s", rec.Code, rec.Body)
	}
	rec = a.json(http.MethodPost, "/api/v1/skills", "alice", map[string]any{"slug": "other", "files": filesBody(skillFile("SKILL.md", mdFor("other", "Other"), ""))})
	wantProblem(t, rec, http.StatusConflict, "slug_taken")
	rec = a.json(http.MethodPost, "/api/v1/skills", "bob", map[string]any{"slug": "other", "files": filesBody(skillFile("SKILL.md", mdFor("other", "Bob's"), ""))})
	if rec.Code != http.StatusCreated {
		t.Fatalf("bob create same slug = %d %s", rec.Code, rec.Body)
	}

	// Validation errors.
	wantProblem(t, a.json(http.MethodPost, "/api/v1/skills", "alice", map[string]any{"slug": "Bad_Slug", "files": filesBody(skillFile("SKILL.md", mdFor("x", "x"), ""))}),
		http.StatusUnprocessableEntity, "invalid")
	rec = a.json(http.MethodPost, "/api/v1/skills", "alice", map[string]any{"slug": "nofile", "files": filesBody(skillFile("README.md", "x", ""))})
	wantProblem(t, rec, http.StatusUnprocessableEntity, content.CodeMissingSkillMD)
	rec = a.json(http.MethodPost, "/api/v1/skills", "alice", map[string]any{"slug": "escape", "files": filesBody(skillFile("SKILL.md", mdFor("escape", "x"), ""), skillFile("../bad", "x", ""))})
	wantProblem(t, rec, http.StatusUnprocessableEntity, content.CodeUnsafePath)
	big := base64.StdEncoding.EncodeToString(make([]byte, content.MaxFileSize+1))
	rec = a.json(http.MethodPost, "/api/v1/skills", "alice", map[string]any{"slug": "big", "files": filesBody(skillFile("SKILL.md", mdFor("big", "x"), ""), map[string]string{"path": "big.bin", "content_base64": big})})
	wantProblem(t, rec, http.StatusUnprocessableEntity, content.CodeFileTooLarge)
	// Duplicate slug code is slug_taken.
	// Missing slug is a schema validation error.
	rec = a.json(http.MethodPost, "/api/v1/skills", "alice", map[string]any{"files": filesBody(skillFile("SKILL.md", mdFor("x", "x"), ""))})
	wantProblem(t, rec, http.StatusUnprocessableEntity, "invalid")

	// Warnings are returned, not rejected.
	rec = a.json(http.MethodPost, "/api/v1/skills", "alice", map[string]any{
		"slug":  "warned",
		"files": filesBody(skillFile("SKILL.md", "---\nname: warned\n---\n# no description\n", "")),
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("warned create = %d %s", rec.Code, rec.Body)
	}
	warned := decode[struct {
		Warnings []struct {
			Code string `json:"code"`
		} `json:"warnings"`
	}](t, rec)
	if len(warned.Warnings) != 1 || warned.Warnings[0].Code != content.WarnMissingDescription {
		t.Errorf("warnings = %+v", warned.Warnings)
	}

	// Owner isolation: bob can't see or touch alice's skill.
	wantProblem(t, a.json(http.MethodGet, "/api/v1/skills/warned", "bob", nil), http.StatusNotFound, "not_found")
	wantProblem(t, a.json(http.MethodGet, "/api/v1/skills/warned/versions", "bob", nil), http.StatusNotFound, "not_found")
	wantProblem(t, a.json(http.MethodPatch, "/api/v1/skills/warned", "bob", map[string]any{"description": "x"}), http.StatusNotFound, "not_found")
	wantProblem(t, a.json(http.MethodDelete, "/api/v1/skills/warned", "bob", nil), http.StatusNotFound, "not_found")
	wantProblem(t, a.json(http.MethodPost, "/api/v1/skills/warned/versions", "bob", map[string]any{"files": filesBody(skillFile("SKILL.md", "x", ""))}), http.StatusNotFound, "not_found")
}

func TestBlobsAPIAndOwnerIsolation(t *testing.T) {
	a := newTestAPI(t)
	data := []byte("blob bytes")
	h := content.HashBytes(data)
	unknown := content.HashBytes([]byte("unknown"))
	zero := strings.Repeat("0", 64)

	// Upload, check the hash, fetch with immutable headers.
	rec := a.raw(http.MethodPut, "/api/v1/blobs/"+h.String(), "alice", data)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("put blob = %d %s", rec.Code, rec.Body)
	}
	if rec := a.raw(http.MethodPut, "/api/v1/blobs/"+h.String(), "alice", data); rec.Code != http.StatusNoContent {
		t.Errorf("idempotent put = %d %s", rec.Code, rec.Body)
	}
	rec = a.raw(http.MethodGet, "/api/v1/blobs/"+h.String(), "alice", nil)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), data) {
		t.Fatalf("get blob = %d %q", rec.Code, rec.Body)
	}
	switch {
	case rec.Header().Get("Content-Type") != "application/octet-stream":
		t.Errorf("content type = %q", rec.Header().Get("Content-Type"))
	case rec.Header().Get("Cache-Control") != "private, max-age=31536000, immutable":
		t.Errorf("cache-control = %q", rec.Header().Get("Cache-Control"))
	case rec.Header().Get("ETag") != `"`+h.String()+`"`:
		t.Errorf("etag = %q", rec.Header().Get("ETag"))
	}
	// The upload must hash to the path.
	rec = a.raw(http.MethodPut, "/api/v1/blobs/"+h.String(), "alice", []byte("tampered"))
	wantProblem(t, rec, http.StatusUnprocessableEntity, "hash_mismatch")
	// Invalid hash in path.
	wantProblem(t, a.raw(http.MethodGet, "/api/v1/blobs/not-a-hash", "alice", nil), http.StatusUnprocessableEntity, content.CodeInvalidHash)

	// Bob sees alice's hash as missing and gets the same 404 as for an unknown hash.
	rec = a.json(http.MethodPost, "/api/v1/blobs/missing", "alice", map[string]any{"sha256": []string{h.String(), unknown.String()}})
	missing := decode[struct {
		Missing []string `json:"missing"`
	}](t, rec)
	if strings.Join(missing.Missing, ",") != unknown.String() {
		t.Errorf("alice missing = %v", missing.Missing)
	}
	rec = a.json(http.MethodPost, "/api/v1/blobs/missing", "bob", map[string]any{"sha256": []string{h.String(), unknown.String()}})
	missing = decode[struct {
		Missing []string `json:"missing"`
	}](t, rec)
	if strings.Join(missing.Missing, ",") != h.String()+","+unknown.String() {
		t.Errorf("bob missing = %v", missing.Missing)
	}
	recOther := a.raw(http.MethodGet, "/api/v1/blobs/"+h.String(), "bob", nil)
	pOther := wantProblem(t, recOther, http.StatusNotFound, "not_found")
	recUnknown := a.raw(http.MethodGet, "/api/v1/blobs/"+unknown.String(), "bob", nil)
	pUnknown := wantProblem(t, recUnknown, http.StatusNotFound, "not_found")
	if pOther.Detail != pUnknown.Detail || pOther.Title != pUnknown.Title {
		t.Errorf("another user's blob differs from an unknown one: %+v vs %+v", pOther, pUnknown)
	}
	// Bob storing the same bytes gets his own row; both can read theirs.
	if rec := a.raw(http.MethodPut, "/api/v1/blobs/"+h.String(), "bob", data); rec.Code != http.StatusNoContent {
		t.Fatalf("bob put = %d %s", rec.Code, rec.Body)
	}
	if rec := a.raw(http.MethodGet, "/api/v1/blobs/"+h.String(), "bob", nil); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), data) {
		t.Errorf("bob get = %d %q", rec.Code, rec.Body)
	}
	var rows int
	if err := a.st.Pool.QueryRow(context.Background(), `SELECT count(*) FROM blobs WHERE sha256 = $1`, h.Bytes()).Scan(&rows); err != nil || rows != 2 {
		t.Errorf("blob rows = %d, %v; want 2", rows, err)
	}
	// Bad hash in missing body.
	wantProblem(t, a.json(http.MethodPost, "/api/v1/blobs/missing", "alice", map[string]any{"sha256": []string{zero[:10]}}), http.StatusUnprocessableEntity, content.CodeInvalidHash)
}

func TestBlobQuotaAPI(t *testing.T) {
	a := newTestAPI(t, library.WithBlobQuota(10))
	first := []byte("123456")
	second := []byte("78901")
	h1, h2 := content.HashBytes(first), content.HashBytes(second)

	if rec := a.raw(http.MethodPut, "/api/v1/blobs/"+h1.String(), "alice", first); rec.Code != http.StatusNoContent {
		t.Fatalf("first put = %d %s", rec.Code, rec.Body)
	}
	rec := a.raw(http.MethodPut, "/api/v1/blobs/"+h2.String(), "alice", second)
	p := wantProblem(t, rec, http.StatusRequestEntityTooLarge, "quota_exceeded")
	if !strings.Contains(p.Detail, "quota") {
		t.Errorf("detail doesn't explain the quota: %q", p.Detail)
	}
	// Re-uploading the same bytes is free.
	if rec := a.raw(http.MethodPut, "/api/v1/blobs/"+h1.String(), "alice", first); rec.Code != http.StatusNoContent {
		t.Errorf("re-upload = %d %s", rec.Code, rec.Body)
	}
	// Skill push over the quota is 413 too.
	rec = a.json(http.MethodPost, "/api/v1/skills", "alice", map[string]any{
		"slug":  "toobig",
		"files": filesBody(skillFile("SKILL.md", mdFor("toobig", "Too big"), ""), skillFile("a.txt", "abcdef", "")),
	})
	wantProblem(t, rec, http.StatusRequestEntityTooLarge, "quota_exceeded")
	// Bob has his own quota.
	if rec := a.raw(http.MethodPut, "/api/v1/blobs/"+h2.String(), "bob", second); rec.Code != http.StatusNoContent {
		t.Errorf("bob put = %d %s", rec.Code, rec.Body)
	}
}

func TestInstructionsAndRenderAPI(t *testing.T) {
	a := newTestAPI(t)

	// Create.
	rec := a.json(http.MethodPost, "/api/v1/instructions", "alice", map[string]any{
		"slug":     "rules",
		"title":    "House rules",
		"targets":  []string{"codex", "opencode"},
		"position": 5,
		"body":     "Hello rules",
		"message":  "v1",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create instruction = %d %s", rec.Code, rec.Body)
	}
	created := decode[struct {
		Instruction struct {
			ID       uuid.UUID `json:"id"`
			Slug     string    `json:"slug"`
			Targets  []string  `json:"targets"`
			Position int       `json:"position"`
		} `json:"instruction"`
		Version struct {
			Version    int    `json:"version"`
			BodySHA256 string `json:"body_sha256"`
		} `json:"version"`
	}](t, rec)
	if created.Instruction.Slug != "rules" || strings.Join(created.Instruction.Targets, ",") != "opencode,codex" ||
		created.Instruction.Position != 5 || created.Version.Version != 1 ||
		created.Version.BodySHA256 != content.HashBytes([]byte("Hello rules")).Prefixed() {
		t.Errorf("created = %+v", created)
	}

	// List and get. Both carry the current version's body hash, and the list item's matches the detail's current.
	wantHash := content.HashBytes([]byte("Hello rules")).Prefixed()
	rec = a.json(http.MethodGet, "/api/v1/instructions", "alice", nil)
	list := decode[struct {
		Instructions []struct {
			Slug       string `json:"slug"`
			BodySHA256 string `json:"body_sha256"`
		} `json:"instructions"`
	}](t, rec)
	if len(list.Instructions) != 1 || list.Instructions[0].Slug != "rules" || list.Instructions[0].BodySHA256 != wantHash {
		t.Errorf("list = %+v", list)
	}
	rec = a.json(http.MethodGet, "/api/v1/instructions/rules", "alice", nil)
	got := decode[struct {
		Instruction struct {
			Title      string `json:"title"`
			BodySHA256 string `json:"body_sha256"`
		} `json:"instruction"`
		Current struct {
			Version    int    `json:"version"`
			BodySHA256 string `json:"body_sha256"`
		} `json:"current"`
		Body string `json:"body"`
	}](t, rec)
	if rec.Code != http.StatusOK || got.Body != "Hello rules" || got.Current.Version != 1 || got.Instruction.Title != "House rules" {
		t.Errorf("get = %d %+v", rec.Code, got)
	}
	if got.Instruction.BodySHA256 != got.Current.BodySHA256 || got.Instruction.BodySHA256 != wantHash {
		t.Errorf("detail body hash = %q, current = %q, want %q", got.Instruction.BodySHA256, got.Current.BodySHA256, wantHash)
	}
	if list.Instructions[0].BodySHA256 != got.Current.BodySHA256 {
		t.Errorf("list body hash %q != detail current %q", list.Instructions[0].BodySHA256, got.Current.BodySHA256)
	}

	// Patch title, targets and position.
	rec = a.json(http.MethodPatch, "/api/v1/instructions/rules", "alice", map[string]any{"title": "New title"})
	if got := decode[struct {
		Instruction struct {
			Title string `json:"title"`
		} `json:"instruction"`
	}](t, rec); rec.Code != http.StatusOK || got.Instruction.Title != "New title" {
		t.Errorf("patch title = %d %+v", rec.Code, got)
	}
	rec = a.json(http.MethodPatch, "/api/v1/instructions/rules", "alice", map[string]any{"targets": []string{"claude-code"}, "position": 1})
	if got := decode[struct {
		Instruction struct {
			Targets  []string `json:"targets"`
			Position int      `json:"position"`
		} `json:"instruction"`
	}](t, rec); rec.Code != http.StatusOK || strings.Join(got.Instruction.Targets, ",") != "claude-code" || got.Instruction.Position != 1 {
		t.Errorf("patch targets = %d %+v", rec.Code, got)
	}
	rec = a.json(http.MethodPatch, "/api/v1/instructions/rules", "alice", map[string]any{"targets": []string{}})
	if got := decode[struct {
		Instruction struct {
			Targets []string `json:"targets"`
		} `json:"instruction"`
	}](t, rec); rec.Code != http.StatusOK || got.Instruction.Targets != nil {
		t.Errorf("clear targets = %d %+v", rec.Code, got)
	}

	// Versions with optimistic concurrency.
	rec = a.json(http.MethodPost, "/api/v1/instructions/rules/versions", "alice", map[string]any{
		"body": "Hello v2", "message": "v2", "base_version": 1,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("version = %d %s", rec.Code, rec.Body)
	}
	if v := decode[struct {
		Version struct {
			Version int `json:"version"`
		} `json:"version"`
	}](t, rec); v.Version.Version != 2 {
		t.Errorf("version = %+v", v)
	}
	rec = a.json(http.MethodPost, "/api/v1/instructions/rules/versions", "alice", map[string]any{
		"body": "stale edit", "base_version": 1,
	})
	wantProblem(t, rec, http.StatusConflict, "stale_version")
	// Missing base_version is a validation error.
	rec = a.json(http.MethodPost, "/api/v1/instructions/rules/versions", "alice", map[string]any{"body": "no base"})
	wantProblem(t, rec, http.StatusUnprocessableEntity, "invalid")

	// Set up a profile that includes the fragment and render it.
	rec = a.json(http.MethodPost, "/api/v1/profiles", "alice", map[string]any{"slug": "personal", "name": "Personal", "targets": []string{"opencode", "claude-code"}})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create profile = %d %s", rec.Code, rec.Body)
	}
	rec = a.json(http.MethodPut, "/api/v1/profiles/personal/items", "alice", map[string]any{
		"base_revision": 1,
		"items": []map[string]any{
			{"kind": "instruction_fragment", "ref_id": created.Instruction.ID, "mode": "include"},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("put items = %d %s", rec.Code, rec.Body)
	}
	rec = a.json(http.MethodGet, "/api/v1/profiles/personal/instructions/opencode", "alice", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("render = %d %s", rec.Code, rec.Body)
	}
	rendered := decode[struct {
		Profile  string `json:"profile"`
		Target   string `json:"target"`
		Revision int64  `json:"revision"`
		Content  string `json:"content"`
		SHA256   string `json:"sha256"`
	}](t, rec)
	want := "<!-- Managed by quiver (profile: personal, revision 2). Edit it in the Quiver console. -->\n\nHello v2\n"
	if rendered.Content != want || rendered.Profile != "personal" || rendered.Target != "opencode" ||
		rendered.Revision != 2 || rendered.SHA256 != content.HashBytes([]byte(want)).Prefixed() {
		t.Errorf("rendered = %+v\nwant content %q", rendered, want)
	}
	// Target not enabled by the profile and unknown targets are invalid.
	wantProblem(t, a.json(http.MethodGet, "/api/v1/profiles/personal/instructions/codex", "alice", nil), http.StatusUnprocessableEntity, "invalid")
	wantProblem(t, a.json(http.MethodGet, "/api/v1/profiles/personal/instructions/vim", "alice", nil), http.StatusUnprocessableEntity, "invalid")
	wantProblem(t, a.json(http.MethodGet, "/api/v1/profiles/nope/instructions/opencode", "alice", nil), http.StatusNotFound, "not_found")

	// Validation and conflicts.
	wantProblem(t, a.json(http.MethodPost, "/api/v1/instructions", "alice", map[string]any{"slug": "Bad", "title": "x", "body": "x"}), http.StatusUnprocessableEntity, "invalid")
	wantProblem(t, a.json(http.MethodPost, "/api/v1/instructions", "alice", map[string]any{"slug": "rules", "title": "x", "body": "x"}), http.StatusConflict, "slug_taken")
	wantProblem(t, a.json(http.MethodPost, "/api/v1/instructions", "alice", map[string]any{"slug": "x", "title": "x", "targets": []string{"vim"}, "body": "x"}), http.StatusUnprocessableEntity, "invalid")
	wantProblem(t, a.json(http.MethodGet, "/api/v1/instructions/nope", "alice", nil), http.StatusNotFound, "not_found")

	// Versions newest first.
	rec = a.json(http.MethodGet, "/api/v1/instructions/rules/versions", "alice", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list versions = %d %s", rec.Code, rec.Body)
	}
	versions := decode[struct {
		Versions []struct {
			Version    int    `json:"version"`
			BodySHA256 string `json:"body_sha256"`
			Message    string `json:"message"`
		} `json:"versions"`
	}](t, rec)
	if len(versions.Versions) != 2 || versions.Versions[0].Version != 2 || versions.Versions[0].BodySHA256 != content.HashBytes([]byte("Hello v2")).Prefixed() ||
		versions.Versions[0].Message != "v2" || versions.Versions[1].Version != 1 {
		t.Errorf("versions = %+v", versions)
	}

	// Size is the current body's length, in the detail and the list.
	rec = a.json(http.MethodGet, "/api/v1/instructions/rules", "alice", nil)
	if got := decode[struct {
		Instruction struct {
			Size int64 `json:"size"`
		} `json:"instruction"`
	}](t, rec); rec.Code != http.StatusOK || got.Instruction.Size != int64(len("Hello v2")) {
		t.Errorf("detail size = %d %+v", rec.Code, got)
	}

	// Archive: archived_at is set, the default list leaves it out, include_archived brings it back, and a new
	// version on it is 409 instruction_archived.
	rec = a.json(http.MethodDelete, "/api/v1/instructions/rules", "alice", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("archive = %d %s", rec.Code, rec.Body)
	}
	archived := decode[struct {
		Instruction struct {
			Slug       string     `json:"slug"`
			Size       int64      `json:"size"`
			ArchivedAt *time.Time `json:"archived_at"`
		} `json:"instruction"`
	}](t, rec)
	if archived.Instruction.Slug != "rules" || archived.Instruction.ArchivedAt == nil || archived.Instruction.Size != int64(len("Hello v2")) {
		t.Errorf("archived = %+v", archived)
	}
	rec = a.json(http.MethodGet, "/api/v1/instructions", "alice", nil)
	if got := decode[struct {
		Instructions []struct {
			Slug string `json:"slug"`
		} `json:"instructions"`
	}](t, rec); len(got.Instructions) != 0 {
		t.Errorf("default list includes archived: %+v", got)
	}
	rec = a.json(http.MethodGet, "/api/v1/instructions?include_archived=true", "alice", nil)
	if got := decode[struct {
		Instructions []struct {
			Slug       string     `json:"slug"`
			ArchivedAt *time.Time `json:"archived_at"`
		} `json:"instructions"`
	}](t, rec); len(got.Instructions) != 1 || got.Instructions[0].ArchivedAt == nil {
		t.Errorf("include_archived list = %+v", got)
	}
	// Archived versions stay readable.
	rec = a.json(http.MethodGet, "/api/v1/instructions/rules/versions", "alice", nil)
	if rec.Code != http.StatusOK || len(decode[struct {
		Versions []struct{} `json:"versions"`
	}](t, rec).Versions) != 2 {
		t.Errorf("archived versions = %d %s", rec.Code, rec.Body)
	}
	// A new version or a PATCH on an archived fragment conflicts.
	wantProblem(t, a.json(http.MethodPost, "/api/v1/instructions/rules/versions", "alice", map[string]any{"body": "x", "base_version": 2}), http.StatusConflict, "instruction_archived")
	wantProblem(t, a.json(http.MethodPatch, "/api/v1/instructions/rules", "alice", map[string]any{"title": "x"}), http.StatusConflict, "instruction_archived")
	// The render no longer includes it.
	rec = a.json(http.MethodGet, "/api/v1/profiles/personal/instructions/opencode", "alice", nil)
	if got := decode[struct {
		Content string `json:"content"`
	}](t, rec); rec.Code != http.StatusOK || strings.Contains(got.Content, "Hello v2") {
		t.Errorf("render of an archived fragment = %d %q", rec.Code, got.Content)
	}

	// Unarchive: archived_at is gone and the list has it again.
	rec = a.json(http.MethodPost, "/api/v1/instructions/rules/unarchive", "alice", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("unarchive = %d %s", rec.Code, rec.Body)
	}
	if got := decode[struct {
		Instruction struct {
			ArchivedAt *time.Time `json:"archived_at"`
		} `json:"instruction"`
	}](t, rec); got.Instruction.ArchivedAt != nil {
		t.Errorf("unarchive = %+v", got)
	}
	rec = a.json(http.MethodGet, "/api/v1/instructions", "alice", nil)
	if got := decode[struct {
		Instructions []struct {
			Slug string `json:"slug"`
		} `json:"instructions"`
	}](t, rec); len(got.Instructions) != 1 || got.Instructions[0].Slug != "rules" {
		t.Errorf("list after unarchive = %+v", got)
	}

	// Owner isolation.
	wantProblem(t, a.json(http.MethodGet, "/api/v1/instructions/rules", "bob", nil), http.StatusNotFound, "not_found")
	wantProblem(t, a.json(http.MethodPatch, "/api/v1/instructions/rules", "bob", map[string]any{"title": "x"}), http.StatusNotFound, "not_found")
	wantProblem(t, a.json(http.MethodPost, "/api/v1/instructions/rules/versions", "bob", map[string]any{"body": "x", "base_version": 2}), http.StatusNotFound, "not_found")
	wantProblem(t, a.json(http.MethodGet, "/api/v1/instructions/rules/versions", "bob", nil), http.StatusNotFound, "not_found")
	wantProblem(t, a.json(http.MethodDelete, "/api/v1/instructions/rules", "bob", nil), http.StatusNotFound, "not_found")
	wantProblem(t, a.json(http.MethodPost, "/api/v1/instructions/rules/unarchive", "bob", nil), http.StatusNotFound, "not_found")
	wantProblem(t, a.json(http.MethodGet, "/api/v1/instructions/nope/versions", "alice", nil), http.StatusNotFound, "not_found")
}

func TestProfilesAndManifestAPI(t *testing.T) {
	a := newTestAPI(t)
	// Create a skill and a fragment to include.
	rec := a.json(http.MethodPost, "/api/v1/skills", "alice", map[string]any{
		"slug":  "demo",
		"files": filesBody(skillFile("SKILL.md", mdFor("demo", "A demo"), "")),
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create skill = %d %s", rec.Code, rec.Body)
	}
	skillID := decode[struct {
		Skill struct {
			ID uuid.UUID `json:"id"`
		} `json:"skill"`
	}](t, rec).Skill.ID
	rec = a.json(http.MethodPost, "/api/v1/instructions", "alice", map[string]any{
		"slug": "rules", "title": "Rules", "body": "Rule body",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create instruction = %d %s", rec.Code, rec.Body)
	}
	fragID := decode[struct {
		Instruction struct {
			ID uuid.UUID `json:"id"`
		} `json:"instruction"`
	}](t, rec).Instruction.ID

	type profileOut struct {
		Profile struct {
			ID       uuid.UUID `json:"id"`
			Slug     string    `json:"slug"`
			Name     string    `json:"name"`
			Parent   *string   `json:"parent"`
			Targets  []string  `json:"targets"`
			Revision int64     `json:"revision"`
		} `json:"profile"`
	}

	// Create root profile: default targets are all four.
	rec = a.json(http.MethodPost, "/api/v1/profiles", "alice", map[string]any{"slug": "base", "name": "Base"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create base = %d %s", rec.Code, rec.Body)
	}
	base := decode[profileOut](t, rec).Profile
	if strings.Join(base.Targets, ",") != "opencode,claude-code,codex,agents" || base.Revision != 1 || base.Parent != nil {
		t.Errorf("base = %+v", base)
	}
	// Child inherits the parent's targets and records the parent slug.
	rec = a.json(http.MethodPost, "/api/v1/profiles", "alice", map[string]any{"slug": "personal", "name": "Personal", "parent": "base"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create personal = %d %s", rec.Code, rec.Body)
	}
	personal := decode[profileOut](t, rec).Profile
	if personal.Parent == nil || *personal.Parent != "base" || len(personal.Targets) != 4 {
		t.Errorf("personal = %+v", personal)
	}
	// Explicit targets.
	rec = a.json(http.MethodPost, "/api/v1/profiles", "alice", map[string]any{"slug": "work", "name": "Work", "targets": []string{"codex", "opencode"}})
	work := decode[profileOut](t, rec).Profile
	if strings.Join(work.Targets, ",") != "opencode,codex" {
		t.Errorf("work targets = %v", work.Targets)
	}
	// Validation: duplicate slug, two-level inheritance, unknown parent, bad targets, bad slug.
	wantProblem(t, a.json(http.MethodPost, "/api/v1/profiles", "alice", map[string]any{"slug": "base", "name": "x"}), http.StatusConflict, "slug_taken")
	wantProblem(t, a.json(http.MethodPost, "/api/v1/profiles", "alice", map[string]any{"slug": "grand", "name": "x", "parent": "personal"}), http.StatusUnprocessableEntity, "invalid")
	wantProblem(t, a.json(http.MethodPost, "/api/v1/profiles", "alice", map[string]any{"slug": "orphan", "name": "x", "parent": "nope"}), http.StatusNotFound, "not_found")
	wantProblem(t, a.json(http.MethodPost, "/api/v1/profiles", "alice", map[string]any{"slug": "x", "name": "x", "targets": []string{"vim"}}), http.StatusUnprocessableEntity, "invalid")
	wantProblem(t, a.json(http.MethodPost, "/api/v1/profiles", "alice", map[string]any{"slug": "Bad", "name": "x"}), http.StatusUnprocessableEntity, "invalid")

	// List and get.
	rec = a.json(http.MethodGet, "/api/v1/profiles", "alice", nil)
	list := decode[struct {
		Profiles []struct {
			Slug string `json:"slug"`
		} `json:"profiles"`
	}](t, rec)
	var slugs []string
	for _, p := range list.Profiles {
		slugs = append(slugs, p.Slug)
	}
	if strings.Join(slugs, ",") != "base,personal,work" {
		t.Errorf("profile list = %v", slugs)
	}
	rec = a.json(http.MethodGet, "/api/v1/profiles/personal", "alice", nil)
	if got := decode[profileOut](t, rec).Profile; got.Slug != "personal" || got.Revision != 1 {
		t.Errorf("get personal = %+v", got)
	}
	wantProblem(t, a.json(http.MethodGet, "/api/v1/profiles/nope", "alice", nil), http.StatusNotFound, "not_found")

	// Patch: name, targets, parent ("": remove).
	rec = a.json(http.MethodPatch, "/api/v1/profiles/personal", "alice", map[string]any{"name": "Personal 2"})
	if got := decode[profileOut](t, rec).Profile; rec.Code != http.StatusOK || got.Name != "Personal 2" || got.Revision != 2 || got.Parent == nil {
		t.Errorf("patch name = %d %+v", rec.Code, got)
	}
	rec = a.json(http.MethodPatch, "/api/v1/profiles/personal", "alice", map[string]any{"targets": []string{"opencode", "claude-code"}})
	if got := decode[profileOut](t, rec).Profile; rec.Code != http.StatusOK || strings.Join(got.Targets, ",") != "opencode,claude-code" || got.Revision != 3 {
		t.Errorf("patch targets = %d %+v", rec.Code, got)
	}
	wantProblem(t, a.json(http.MethodPatch, "/api/v1/profiles/base", "alice", map[string]any{"parent": "base"}), http.StatusUnprocessableEntity, "invalid")
	wantProblem(t, a.json(http.MethodPatch, "/api/v1/profiles/base", "alice", map[string]any{"parent": "work"}), http.StatusUnprocessableEntity, "invalid")
	rec = a.json(http.MethodPatch, "/api/v1/profiles/personal", "alice", map[string]any{"parent": ""})
	if got := decode[profileOut](t, rec).Profile; rec.Code != http.StatusOK || got.Parent != nil || got.Revision != 4 {
		t.Errorf("patch clear parent = %d %+v", rec.Code, got)
	}
	rec = a.json(http.MethodPatch, "/api/v1/profiles/personal", "alice", map[string]any{"parent": "base"})
	if got := decode[profileOut](t, rec).Profile; rec.Code != http.StatusOK || got.Parent == nil || *got.Parent != "base" || got.Revision != 5 {
		t.Errorf("patch set parent = %d %+v", rec.Code, got)
	}

	// Items: GET, PUT with base_revision, stale conflict, and child revision bumps.
	rec = a.json(http.MethodGet, "/api/v1/profiles/base/items", "alice", nil)
	baseItems := decode[struct {
		Revision int64             `json:"revision"`
		Items    []json.RawMessage `json:"items"`
	}](t, rec)
	if rec.Code != http.StatusOK || baseItems.Revision != 1 || len(baseItems.Items) != 0 {
		t.Fatalf("base items = %d %+v", rec.Code, baseItems)
	}
	rec = a.json(http.MethodPut, "/api/v1/profiles/base/items", "alice", map[string]any{
		"base_revision": 1,
		"items": []map[string]any{
			{"kind": "skill", "ref_id": skillID, "mode": "include"},
			{"kind": "instruction_fragment", "ref_id": fragID, "mode": "include", "pin": map[string]any{"version": 1}},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("put base items = %d %s", rec.Code, rec.Body)
	}
	put := decode[struct {
		Revision int64 `json:"revision"`
		Items    []struct {
			Kind    string `json:"kind"`
			RefSlug string `json:"ref_slug"`
			Mode    string `json:"mode"`
			Pin     *struct {
				Version int `json:"version"`
			} `json:"pin"`
		} `json:"items"`
	}](t, rec)
	if put.Revision != 2 || len(put.Items) != 2 {
		t.Fatalf("put base items = %+v", put)
	}
	foundFragment := false
	for _, it := range put.Items {
		if it.Kind == "instruction_fragment" {
			foundFragment = true
			if it.RefSlug != "rules" || it.Pin == nil || it.Pin.Version != 1 {
				t.Errorf("fragment item = %+v", it)
			}
		}
		if it.Kind == "skill" && it.RefSlug != "demo" {
			t.Errorf("skill item = %+v", it)
		}
	}
	if !foundFragment {
		t.Error("fragment item missing")
	}
	// The parent's items change bumped the child's revision from 5 to 6.
	rec = a.json(http.MethodGet, "/api/v1/profiles/personal", "alice", nil)
	if got := decode[profileOut](t, rec).Profile; got.Revision != 6 {
		t.Errorf("child revision = %d, want 6", got.Revision)
	}
	// Stale base_revision conflicts.
	rec = a.json(http.MethodPut, "/api/v1/profiles/base/items", "alice", map[string]any{"base_revision": 1, "items": []any{}})
	p := wantProblem(t, rec, http.StatusConflict, "stale_revision")
	if !strings.Contains(p.Detail, "revision") {
		t.Errorf("conflict detail = %q", p.Detail)
	}
	// Child excludes the skill; its revision goes to 7.
	rec = a.json(http.MethodPut, "/api/v1/profiles/personal/items", "alice", map[string]any{
		"base_revision": 6,
		"items": []map[string]any{
			{"kind": "skill", "ref_id": skillID, "mode": "exclude"},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("put personal items = %d %s", rec.Code, rec.Body)
	}
	if got := decode[struct {
		Revision int64 `json:"revision"`
	}](t, rec); got.Revision != 7 {
		t.Errorf("personal revision = %d, want 7", got.Revision)
	}

	// Manifest preview for the child: skill excluded, instructions inherited and rendered for its targets.
	rec = a.json(http.MethodGet, "/api/v1/profiles/personal/manifest", "alice", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("manifest = %d %s", rec.Code, rec.Body)
	}
	m := decode[struct {
		Revision     int64               `json:"revision"`
		Profile      string              `json:"profile"`
		Targets      []string            `json:"targets"`
		Skills       []json.RawMessage   `json:"skills"`
		Instructions map[string][]string `json:"instructions"`
		MCP          []json.RawMessage   `json:"mcp"`
		Secrets      []json.RawMessage   `json:"secrets"`
	}](t, rec)
	bodyHash := content.HashBytes([]byte("Rule body")).Prefixed()
	if m.Revision != 7 || m.Profile != "personal" || strings.Join(m.Targets, ",") != "opencode,claude-code" {
		t.Errorf("manifest head = %+v", m)
	}
	if len(m.Skills) != 0 {
		t.Errorf("excluded skill in manifest: %+v", m.Skills)
	}
	if strings.Join(m.Instructions["opencode"], ",") != bodyHash || strings.Join(m.Instructions["claude-code"], ",") != bodyHash {
		t.Errorf("instructions = %+v", m.Instructions)
	}
	if m.MCP == nil || m.Secrets == nil || len(m.MCP) != 0 || len(m.Secrets) != 0 {
		t.Errorf("mcp/secrets should be empty arrays: %v %v", m.MCP, m.Secrets)
	}
	// Base's manifest has the skill and instructions for all four targets.
	rec = a.json(http.MethodGet, "/api/v1/profiles/base/manifest", "alice", nil)
	bm := decode[struct {
		Revision int64 `json:"revision"`
		Skills   []struct {
			ID      string `json:"id"`
			Origin  string `json:"origin"`
			Version int    `json:"version"`
			Tree    string `json:"tree"`
		} `json:"skills"`
		Instructions map[string][]string `json:"instructions"`
	}](t, rec)
	if bm.Revision != 2 || len(bm.Skills) != 1 || bm.Skills[0].ID != "demo" || bm.Skills[0].Origin != "own" ||
		bm.Skills[0].Version != 1 || !strings.HasPrefix(bm.Skills[0].Tree, "sha256:") {
		t.Errorf("base manifest = %+v", bm)
	}
	for _, target := range []string{"opencode", "claude-code", "codex", "agents"} {
		if strings.Join(bm.Instructions[target], ",") != bodyHash {
			t.Errorf("base instructions[%s] = %v", target, bm.Instructions[target])
		}
	}

	// Item validation errors.
	baseNow := decode[struct {
		Revision int64 `json:"revision"`
	}](t, a.json(http.MethodGet, "/api/v1/profiles/base/items", "alice", nil)).Revision
	badItems := []map[string]any{
		{"kind": "secret", "ref_id": skillID, "mode": "include"},
		{"kind": "skill", "ref_id": skillID, "mode": "maybe"},
		{"kind": "skill", "ref_id": uuid.NewV7(), "mode": "include"},
	}
	for _, item := range badItems {
		rec = a.json(http.MethodPut, "/api/v1/profiles/base/items", "alice", map[string]any{"base_revision": baseNow, "items": []map[string]any{item}})
		wantProblem(t, rec, http.StatusUnprocessableEntity, "invalid")
	}
	wantProblem(t, a.json(http.MethodPut, "/api/v1/profiles/base/items", "alice", map[string]any{"items": []any{}}), http.StatusUnprocessableEntity, "invalid")

	// Delete: parent with child conflicts; child then parent delete.
	wantProblem(t, a.json(http.MethodDelete, "/api/v1/profiles/base", "alice", nil), http.StatusConflict, "has_children")
	if rec := a.json(http.MethodDelete, "/api/v1/profiles/work", "alice", nil); rec.Code != http.StatusNoContent {
		t.Errorf("delete work = %d %s", rec.Code, rec.Body)
	}
	if rec := a.json(http.MethodPatch, "/api/v1/profiles/personal", "alice", map[string]any{"parent": ""}); rec.Code != http.StatusOK {
		t.Fatalf("clear parent = %d %s", rec.Code, rec.Body)
	}
	if rec := a.json(http.MethodDelete, "/api/v1/profiles/personal", "alice", nil); rec.Code != http.StatusNoContent {
		t.Errorf("delete personal = %d %s", rec.Code, rec.Body)
	}
	if rec := a.json(http.MethodDelete, "/api/v1/profiles/base", "alice", nil); rec.Code != http.StatusNoContent {
		t.Errorf("delete base = %d %s", rec.Code, rec.Body)
	}
	wantProblem(t, a.json(http.MethodGet, "/api/v1/profiles/base", "alice", nil), http.StatusNotFound, "not_found")

	// Owner isolation: bob can't see or change alice's profile, and can't include her skill.
	rec = a.json(http.MethodPost, "/api/v1/profiles", "bob", map[string]any{"slug": "bob-profile", "name": "Bob"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("bob profile = %d %s", rec.Code, rec.Body)
	}
	rec = a.json(http.MethodPost, "/api/v1/profiles", "alice", map[string]any{"slug": "alice-profile", "name": "Alice"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("alice profile = %d %s", rec.Code, rec.Body)
	}
	for _, call := range []struct {
		method string
		path   string
		body   any
		status int
	}{
		{http.MethodGet, "/api/v1/profiles/alice-profile", nil, http.StatusNotFound},
		{http.MethodPatch, "/api/v1/profiles/alice-profile", map[string]any{"name": "x"}, http.StatusNotFound},
		{http.MethodDelete, "/api/v1/profiles/alice-profile", nil, http.StatusNotFound},
		{http.MethodGet, "/api/v1/profiles/alice-profile/items", nil, http.StatusNotFound},
		{http.MethodPut, "/api/v1/profiles/alice-profile/items", map[string]any{"base_revision": 1, "items": []any{}}, http.StatusNotFound},
		{http.MethodGet, "/api/v1/profiles/alice-profile/manifest", nil, http.StatusNotFound},
	} {
		rec = a.json(call.method, call.path, "bob", call.body)
		if rec.Code != call.status {
			t.Errorf("bob %s %s = %d %s, want %d", call.method, call.path, rec.Code, rec.Body, call.status)
		}
	}
	rec = a.json(http.MethodPut, "/api/v1/profiles/bob-profile/items", "bob", map[string]any{
		"base_revision": 1,
		"items":         []map[string]any{{"kind": "skill", "ref_id": skillID, "mode": "include"}},
	})
	wantProblem(t, rec, http.StatusUnprocessableEntity, "invalid")
}
