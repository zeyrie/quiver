package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/zeyrie/gokit/clock"
	"github.com/zeyrie/gokit/ids"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/auth/authtest"
	"github.com/zeyrie/quiver/internal/content"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/manifest"
	"github.com/zeyrie/quiver/internal/store/storetest"
)

// libraryAPI serves the whole API (sign-in and library) with the real guard, as the server does.
func libraryAPI(t *testing.T) (*authtest.Fixture, http.Handler) {
	t.Helper()
	f := authtest.New(t)
	l, err := NewLimits(roomyLimits, f.Clock)
	if err != nil {
		t.Fatal(err)
	}
	svc := library.New(f.Store, events.NewRecorder(f.Clock), ids.V7{}, f.Clock)
	router := chi.NewRouter()
	New(router, Deps{Logger: f.Logger, Auth: f.Auth, PublicURL: authtest.PublicURL, Limits: l, Library: svc})
	return f, router
}

func skillMD(slug, description string) string {
	return fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n# %s\n", slug, description, slug)
}

func filesJSON(slug, description string) []map[string]string {
	return []map[string]string{{"path": "SKILL.md", "content_base64": base64.StdEncoding.EncodeToString([]byte(skillMD(slug, description)))}}
}

// multipartPush builds a multipart/form-data skill push holding a tar.gz of one SKILL.md.
func multipartPush(t *testing.T, message, md string) (string, string) {
	t.Helper()
	files := []content.File{{Path: "SKILL.md", Data: []byte(md)}}
	tree, err := content.BuildTree(files)
	if err != nil {
		t.Fatal(err)
	}
	var tarGz bytes.Buffer
	if err := content.ExportTarGz(&tarGz, tree, func(content.Hash) ([]byte, error) { return files[0].Data, nil }); err != nil {
		t.Fatal(err)
	}
	b := "--qv\r\nContent-Disposition: form-data; name=\"message\"\r\n\r\n" + message +
		"\r\n--qv\r\nContent-Disposition: form-data; name=\"file\"; filename=\"s.tar.gz\"\r\n\r\n" + tarGz.String() + "\r\n--qv--\r\n"
	return b, "multipart/form-data; boundary=qv"
}

// A user signs in over HTTP exactly as the console does (setup link, TOTP setup), then builds and resolves a profile
// with the session cookie alone.
func TestLibraryEndToEndWithSignIn(t *testing.T) {
	f, h := libraryAPI(t)
	created, err := f.Auth.CreateOwner(context.Background(), "ann", "ann@example.com")
	if err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, h: h}
	setUpOverHTTP(t, f, b, created)

	type skillOut struct {
		Skill struct {
			ID             uuid.UUID `json:"id"`
			CurrentVersion int       `json:"current_version"`
		} `json:"skill"`
	}
	skill := expect[skillOut](t, b.do("POST", "/skills", body(map[string]any{"slug": "demo", "files": filesJSON("demo", "v1")})), 201)
	// The second version comes as a multipart tar.gz, as `quiver skill push` sends it.
	push, ct := multipartPush(t, "second", skillMD("demo", "v2"))
	version := expect[struct {
		Version struct {
			Version     int    `json:"version"`
			CreatedFrom string `json:"created_from"`
			Tree        string `json:"tree_sha256"`
		} `json:"version"`
	}](t, b.do("POST", "/skills/demo/versions", push, "Content-Type", ct), 201)
	if version.Version.Version != 2 || version.Version.CreatedFrom != library.FromCLIPush {
		t.Fatalf("pushed version = %+v", version.Version)
	}
	expect[struct{}](t, b.do("POST", "/instructions", body(map[string]any{"slug": "rules", "title": "Rules", "body": "Be kind."})), 201)
	fragID := expect[struct {
		Instruction struct {
			ID uuid.UUID `json:"id"`
		} `json:"instruction"`
	}](t, b.do("GET", "/instructions/rules", ""), 200).Instruction.ID
	expect[struct{}](t, b.do("POST", "/profiles", body(map[string]any{"slug": "personal", "name": "Personal"})), 201)
	expect[struct{}](t, b.do("PUT", "/profiles/personal/items", body(map[string]any{
		"base_revision": 1,
		"items": []map[string]any{
			{"kind": "skill", "ref_id": skill.Skill.ID, "mode": "include"},
			{"kind": "instruction_fragment", "ref_id": fragID, "mode": "include"},
		},
	})), 200)

	m := expect[manifest.Manifest](t, b.do("GET", "/profiles/personal/manifest", ""), 200)
	if m.Revision != 2 || len(m.Skills) != 1 || m.Skills[0].ID != "demo" || m.Skills[0].Version != 2 ||
		m.Skills[0].Tree != version.Version.Tree || len(m.Instructions["opencode"]) != 1 {
		t.Fatalf("manifest = %+v", m)
	}
	// The events name the signed-in user as the actor.
	var actorType string
	var actorID uuid.UUID
	if err := f.Store.Pool.QueryRow(context.Background(),
		`SELECT actor_type, actor_id FROM events WHERE kind = $1 ORDER BY id DESC LIMIT 1`, library.EventSkillVersion).Scan(&actorType, &actorID); err != nil {
		t.Fatal(err)
	}
	if actorType != "user" || actorID != created.User.ID {
		t.Errorf("event actor = %s %s, want user %s", actorType, actorID, created.User.ID)
	}
}

type spyBody struct{ read bool }

func (s *spyBody) Read([]byte) (int, error) { s.read = true; return 0, io.EOF }

func libraryRequest(method, path, ct string, body io.Reader, cookie string, header ...string) *http.Request {
	req := httptest.NewRequest(method, "https://quiver.example.com"+path, body)
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: cookieName, Value: cookie})
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	return req
}

var libraryWrites = []struct{ method, path, ct string }{
	{"POST", "/skills", "application/json"},
	{"POST", "/skills", "multipart/form-data; boundary=qv"},
	{"POST", "/skills/demo/versions", "multipart/form-data; boundary=qv"},
	{"PUT", "/blobs/" + strings.Repeat("ab", 32), "application/octet-stream"},
	{"POST", "/blobs/missing", "application/json"},
	{"PUT", "/profiles/p/items", "application/json"},
	{"PATCH", "/instructions/rules", "application/json"},
	{"DELETE", "/skills/demo", ""},
	{"POST", "/skills/demo/unarchive", "application/json"},
	{"DELETE", "/instructions/rules", ""},
	{"POST", "/instructions/rules/unarchive", "application/json"},
}

// Without a session, or with one that hasn't finished TOTP, library requests are refused by the guard before
// anything reads the body.
func TestLibraryNeedsAFullSession(t *testing.T) {
	f, h := libraryAPI(t)
	ctx := context.Background()
	setUp := f.CreateAndSetUp("ann", "ann@example.com", true)
	if err := f.Auth.RequestMagicLink(ctx, "ann@example.com", auth.Client{}); err != nil {
		t.Fatal(err)
	}
	f.Auth.Wait()
	msg, _ := f.Mailer.Last("ann@example.com")
	pending, err := f.Auth.ConfirmLink(ctx, authtest.Token(t, authtest.LinkIn(msg.Text)), auth.Client{})
	if err != nil {
		t.Fatal(err)
	}

	cases := append([]struct{ method, path, ct string }{
		{"GET", "/skills", ""},
		{"GET", "/blobs/" + strings.Repeat("ab", 32), ""},
		{"GET", "/profiles/p/manifest", ""},
	}, libraryWrites...)
	for _, who := range []struct {
		name, cookie, code string
	}{
		{"no session", "", auth.CodeSignInRequired},
		{"unknown session", "not-a-session", auth.CodeSignInRequired},
		{"TOTP not done", pending.Token, auth.CodeSignInIncomplete},
	} {
		for _, c := range cases {
			t.Run(who.name+" "+c.method+" "+c.path+" "+c.ct, func(t *testing.T) {
				spy := &spyBody{}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, libraryRequest(c.method, c.path, c.ct, spy, who.cookie))
				expectProblem(t, rec, http.StatusUnauthorized, who.code)
				if spy.read {
					t.Error("the body was read before the request was refused")
				}
			})
		}
	}
	// The full session works.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, libraryRequest("GET", "/skills", "", nil, setUp.Session.Token))
	if rec.Code != http.StatusOK {
		t.Fatalf("signed in = %d %s", rec.Code, rec.Body)
	}
}

// Another website can't make a signed-in browser change the library: every state-changing library request with a
// cross-site Sec-Fetch-Site (or a foreign Origin) is 403 cross_origin, before the body is read. Reads still work.
func TestLibraryRefusesCrossOriginChanges(t *testing.T) {
	f, h := libraryAPI(t)
	setUp := f.CreateAndSetUp("ann", "ann@example.com", true)
	for _, c := range libraryWrites {
		for _, hdr := range [][]string{
			{"Sec-Fetch-Site", "cross-site"},
			{"Origin", "https://evil.example"},
		} {
			t.Run(c.method+" "+c.path+" "+c.ct+" "+hdr[0], func(t *testing.T) {
				spy := &spyBody{}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, libraryRequest(c.method, c.path, c.ct, spy, setUp.Session.Token, hdr...))
				expectProblem(t, rec, http.StatusForbidden, CodeCrossOrigin)
				if spy.read {
					t.Error("the body was read before the request was refused")
				}
			})
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, libraryRequest("GET", "/skills", "", nil, setUp.Session.Token, "Sec-Fetch-Site", "cross-site"))
	if rec.Code != http.StatusOK {
		t.Errorf("cross-site read = %d %s", rec.Code, rec.Body)
	}
	// The same write from the console's own origin goes through.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, libraryRequest("POST", "/skills", "application/json",
		strings.NewReader(body(map[string]any{"slug": "demo", "files": filesJSON("demo", "d")})), setUp.Session.Token,
		"Sec-Fetch-Site", "same-origin"))
	if rec.Code != http.StatusCreated {
		t.Errorf("same-origin write = %d %s", rec.Code, rec.Body)
	}
}

// Machine and token actors don't have a sign-in path yet (QVR-5). This test puts them where the guard puts every
// actor (actorKey, via huma.WithValue) to check what the library lets each kind do through the API.
func TestLibraryActorKinds(t *testing.T) {
	st := storetest.New(t)
	c := clock.NewFake(authtest.Start)
	svc := library.New(st, events.NewRecorder(c), &ids.Sequence{}, c)
	owner := uuid.NewV7()
	if _, err := st.Pool.Exec(context.Background(),
		`INSERT INTO users (id, username, email, created_at, updated_at) VALUES ($1, 'ann', 'ann@example.com', $2, $2)`,
		owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	actors := map[string]actor.Actor{
		"user":    {Kind: actor.User, ID: owner, OwnerID: owner},
		"machine": {Kind: actor.Machine, ID: uuid.NewV7(), OwnerID: owner},
		"token":   {Kind: actor.Token, ID: uuid.NewV7(), OwnerID: owner},
		"reader":  {Kind: actor.Token, ID: uuid.NewV7(), OwnerID: owner, Scopes: []string{library.ScopeLibraryRead}},
		"writer":  {Kind: actor.Token, ID: uuid.NewV7(), OwnerID: owner, Scopes: []string{library.ScopeLibraryWrite}},
	}
	router := chi.NewRouter()
	useProblems()
	hapi := humachi.New(router, huma.DefaultConfig("test", "0"))
	hapi.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		if a, ok := actors[ctx.Header("X-Test-Actor")]; ok {
			ctx = huma.WithValue(ctx, actorKey{}, a)
		}
		next(ctx)
	})
	lh := apiHandlers{svc: svc, logger: slog.New(slog.DiscardHandler), uploads: newUploadLimiter(maxUploadsPerOwner, maxUploadsTotal)}
	lh.registerSkills(hapi)
	lh.registerInstructions(hapi)
	lh.registerProfiles(hapi)

	do := func(who, method, path string, b []byte, ct string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(b))
		req.Header.Set("X-Test-Actor", who)
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	jsonBody := func(v any) []byte { return []byte(body(v)) }
	push := func(who string) *httptest.ResponseRecorder {
		return do(who, "POST", "/skills/demo/versions", jsonBody(map[string]any{"files": filesJSON("demo", "by "+who)}), "application/json")
	}
	if rec := do("user", "POST", "/skills", jsonBody(map[string]any{"slug": "demo", "files": filesJSON("demo", "d")}), "application/json"); rec.Code != 201 {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	if rec := do("user", "POST", "/profiles", jsonBody(map[string]any{"slug": "base", "name": "Base"}), "application/json"); rec.Code != 201 {
		t.Fatalf("profile = %d %s", rec.Code, rec.Body)
	}
	data := []byte("blob")
	h := content.HashBytes(data)
	if rec := do("user", "PUT", "/blobs/"+h.String(), data, "application/octet-stream"); rec.Code != 204 {
		t.Fatalf("put = %d %s", rec.Code, rec.Body)
	}

	// Machines: no library reads or writes. Blobs only when reachable from their manifest; this machine has no row
	// (so no profile), so it's treated as revoked. machines_test.go covers reachability with real machines.
	expectProblem(t, do("machine", "GET", "/skills", nil, ""), 403, "forbidden")
	expectProblem(t, do("machine", "GET", "/profiles/base/manifest", nil, ""), 403, "forbidden")
	expectProblem(t, push("machine"), 403, "forbidden")
	expectProblem(t, do("machine", "PUT", "/blobs/"+h.String(), data, "application/octet-stream"), 403, "forbidden")
	expectProblem(t, do("machine", "POST", "/profiles", jsonBody(map[string]any{"slug": "m", "name": "m"}), "application/json"), 403, "forbidden")
	expectProblem(t, do("machine", "GET", "/blobs/"+h.String(), nil, ""), 401, "machine_revoked")
	if rec := do("user", "POST", "/instructions", jsonBody(map[string]any{"slug": "rules", "title": "Rules", "body": "Be kind."}), "application/json"); rec.Code != 201 {
		t.Fatalf("create fragment = %d %s", rec.Code, rec.Body)
	}
	// Tokens: scopes decide.
	expectProblem(t, do("token", "GET", "/skills", nil, ""), 403, "forbidden")
	expectProblem(t, do("token", "GET", "/blobs/"+h.String(), nil, ""), 403, "forbidden")
	if rec := do("reader", "GET", "/skills", nil, ""); rec.Code != 200 {
		t.Errorf("reader list = %d %s", rec.Code, rec.Body)
	}
	expectProblem(t, push("reader"), 403, "forbidden")
	if rec := push("writer"); rec.Code != 201 {
		t.Errorf("writer push = %d %s", rec.Code, rec.Body)
	}
	// A library:read token may list skills and their versions, but archiving and unarchiving need a writer.
	if rec := do("reader", "GET", "/skills/demo/versions", nil, ""); rec.Code != 200 {
		t.Errorf("reader list skill versions = %d %s", rec.Code, rec.Body)
	}
	expectProblem(t, do("reader", "DELETE", "/skills/demo", nil, ""), 403, "forbidden")
	expectProblem(t, do("reader", "POST", "/skills/demo/unarchive", nil, ""), 403, "forbidden")
	if rec := do("writer", "DELETE", "/skills/demo", nil, ""); rec.Code != 200 {
		t.Errorf("writer archive = %d %s", rec.Code, rec.Body)
	}
	if rec := do("writer", "POST", "/skills/demo/unarchive", nil, ""); rec.Code != 200 {
		t.Errorf("writer unarchive = %d %s", rec.Code, rec.Body)
	}
	expectProblem(t, do("machine", "POST", "/skills/demo/unarchive", nil, ""), 403, "forbidden")
	expectProblem(t, do("token", "POST", "/skills/demo/unarchive", nil, ""), 403, "forbidden")
	// A library:read token may list fragment versions, but archiving and unarchiving need a writer.
	if rec := do("reader", "GET", "/instructions/rules/versions", nil, ""); rec.Code != 200 {
		t.Errorf("reader list versions = %d %s", rec.Code, rec.Body)
	}
	expectProblem(t, do("reader", "DELETE", "/instructions/rules", nil, ""), 403, "forbidden")
	expectProblem(t, do("reader", "POST", "/instructions/rules/unarchive", nil, ""), 403, "forbidden")
	if rec := do("writer", "DELETE", "/instructions/rules", nil, ""); rec.Code != 200 {
		t.Errorf("writer archive = %d %s", rec.Code, rec.Body)
	}
	if rec := do("writer", "POST", "/instructions/rules/unarchive", nil, ""); rec.Code != 200 {
		t.Errorf("writer unarchive = %d %s", rec.Code, rec.Body)
	}
	// Reordering fragments needs a writer too.
	order := jsonBody(map[string]any{"slugs": []string{"rules"}})
	expectProblem(t, do("reader", "PUT", "/instructions/order", order, "application/json"), 403, "forbidden")
	expectProblem(t, do("token", "PUT", "/instructions/order", order, "application/json"), 403, "forbidden")
	expectProblem(t, do("machine", "PUT", "/instructions/order", order, "application/json"), 403, "forbidden")
	if rec := do("writer", "PUT", "/instructions/order", order, "application/json"); rec.Code != 200 {
		t.Errorf("writer reorder = %d %s", rec.Code, rec.Body)
	}
	// Nobody: the handlers' own backstop, should the guard ever let one through.
	expectProblem(t, do("", "GET", "/skills", nil, ""), 401, auth.CodeSignInRequired)
	expectProblem(t, do("", "PUT", "/blobs/"+h.String(), data, "application/octet-stream"), 401, auth.CodeSignInRequired)
}

// Every library operation declares user-or-token access for the guard (and documents the session cookie and
// personal access tokens). Fetching a blob also takes a machine token.
func TestLibraryOperationsDeclareAccess(t *testing.T) {
	hapi := New(chi.NewRouter(), Deps{})
	n := 0
	for path, item := range hapi.OpenAPI().Paths {
		for _, op := range []*huma.Operation{item.Get, item.Post, item.Put, item.Patch, item.Delete} {
			if op == nil || len(op.Tags) == 0 || (op.Tags[0] != "Library" && op.Tags[0] != "Blobs" && op.Tags[0] != "Profiles") {
				continue
			}
			n++
			want := AccessUserOrToken
			if op.OperationID == "get-blob" {
				want = AccessUserOrMachine
			}
			if accessOf(op) != want || len(op.Security) == 0 {
				t.Errorf("%s %s: access %q, security %v", op.Method, path, accessOf(op), op.Security)
			}
		}
	}
	if n < 25 {
		t.Errorf("found %d library operations, want 25", n)
	}
}
