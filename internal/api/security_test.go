package api_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"uuid"

	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/content"
)

func (a *testAPI) createSkill(who, slug string) uuid.UUID {
	a.t.Helper()
	rec := a.json(http.MethodPost, "/api/v1/skills", who, map[string]any{
		"slug":  slug,
		"files": filesBody(skillFile("SKILL.md", mdFor(slug, "d"), "")),
	})
	if rec.Code != http.StatusCreated {
		a.t.Fatalf("create skill = %d %s", rec.Code, rec.Body)
	}
	return decode[struct {
		Skill struct {
			ID uuid.UUID `json:"id"`
		} `json:"skill"`
	}](a.t, rec).Skill.ID
}

func (a *testAPI) createProfile(who, slug, parent string) {
	a.t.Helper()
	body := map[string]any{"slug": slug, "name": slug}
	if parent != "" {
		body["parent"] = parent
	}
	if rec := a.json(http.MethodPost, "/api/v1/profiles", who, body); rec.Code != http.StatusCreated {
		a.t.Fatalf("create profile = %d %s", rec.Code, rec.Body)
	}
}

func TestBlobCacheHeadersAndConditionalGet(t *testing.T) {
	a := newTestAPI(t)
	data := []byte("<html><script>alert(1)</script>")
	h := content.HashBytes(data)
	if rec := a.raw(http.MethodPut, "/api/v1/blobs/"+h.String(), "alice", data); rec.Code != http.StatusNoContent {
		t.Fatalf("put = %d %s", rec.Code, rec.Body)
	}
	rec := a.raw(http.MethodGet, "/api/v1/blobs/"+h.String(), "alice", nil)
	etag := `"` + h.String() + `"`
	if rec.Code != http.StatusOK ||
		rec.Header().Get("Cache-Control") != "private, max-age=31536000, immutable" ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		rec.Header().Get("Content-Type") != "application/octet-stream" ||
		rec.Header().Get("ETag") != etag {
		t.Fatalf("get = %d %v", rec.Code, rec.Header())
	}
	for _, inm := range []string{etag, "W/" + etag, `"other", ` + etag, "*"} {
		rec := a.do(http.MethodGet, "/api/v1/blobs/"+h.String(), "alice", nil, "", map[string]string{"If-None-Match": inm})
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 || rec.Header().Get("ETag") != etag {
			t.Errorf("If-None-Match %s = %d %q", inm, rec.Code, rec.Body)
		}
	}
	rec = a.do(http.MethodGet, "/api/v1/blobs/"+h.String(), "alice", nil, "", map[string]string{"If-None-Match": `"other"`})
	if rec.Code != http.StatusOK {
		t.Errorf("non-matching If-None-Match = %d", rec.Code)
	}
	// A conditional request for someone else's blob is a 404, never a 304.
	other := a.do(http.MethodGet, "/api/v1/blobs/"+h.String(), "bob", nil, "", map[string]string{"If-None-Match": etag})
	unknownHash := content.HashBytes([]byte("nobody has this"))
	unknown := a.do(http.MethodGet, "/api/v1/blobs/"+unknownHash.String(), "bob", nil, "", map[string]string{"If-None-Match": `"` + unknownHash.String() + `"`})
	po := wantProblem(t, other, http.StatusNotFound, "not_found")
	pu := wantProblem(t, unknown, http.StatusNotFound, "not_found")
	if po.Detail != pu.Detail {
		t.Errorf("foreign %+v vs unknown %+v", po, pu)
	}
}

func TestCrossOwnerProblemsAPI(t *testing.T) {
	a := newTestAPI(t)
	aliceSkill := a.createSkill("alice", "alice-skill")
	a.createProfile("alice", "alice-root", "")
	a.createProfile("bob", "bob", "")
	unknown := uuid.NewV7()

	same := func(t *testing.T, foreign, missing *httptest.ResponseRecorder, status int, foreignID, missingID string) {
		t.Helper()
		f := wantProblem(t, foreign, status, missingCode(status))
		m := wantProblem(t, missing, status, missingCode(status))
		norm := func(s, id string) string { return strings.ReplaceAll(s, id, "<id>") }
		if norm(f.Detail, foreignID) != norm(m.Detail, missingID) || f.Title != m.Title || len(f.Errors) != len(m.Errors) {
			t.Errorf("foreign %+v vs missing %+v", f, m)
		}
		for i := range f.Errors {
			if f.Errors[i].Location != m.Errors[i].Location || norm(f.Errors[i].Message, foreignID) != norm(m.Errors[i].Message, missingID) {
				t.Errorf("foreign %+v vs missing %+v", f.Errors[i], m.Errors[i])
			}
		}
	}
	t.Run("parent on create", func(t *testing.T) {
		same(t,
			a.json(http.MethodPost, "/api/v1/profiles", "bob", map[string]any{"slug": "c", "name": "c", "parent": "alice-root"}),
			a.json(http.MethodPost, "/api/v1/profiles", "bob", map[string]any{"slug": "c", "name": "c", "parent": "nobody"}),
			http.StatusNotFound, "alice-root", "nobody")
	})
	t.Run("parent on update", func(t *testing.T) {
		same(t,
			a.json(http.MethodPatch, "/api/v1/profiles/bob", "bob", map[string]any{"parent": "alice-root"}),
			a.json(http.MethodPatch, "/api/v1/profiles/bob", "bob", map[string]any{"parent": "nobody"}),
			http.StatusNotFound, "alice-root", "nobody")
	})
	items := func(ref uuid.UUID, mode string, pin bool) map[string]any {
		item := map[string]any{"kind": "skill", "ref_id": ref, "mode": mode}
		if pin {
			item["pin"] = map[string]any{"version": 1}
		}
		return map[string]any{"base_revision": 1, "items": []any{item}}
	}
	for _, tc := range []struct {
		name string
		mode string
		pin  bool
	}{{"include", "include", false}, {"pin", "include", true}, {"exclude", "exclude", false}} {
		t.Run("item "+tc.name, func(t *testing.T) {
			same(t,
				a.json(http.MethodPut, "/api/v1/profiles/bob/items", "bob", items(aliceSkill, tc.mode, tc.pin)),
				a.json(http.MethodPut, "/api/v1/profiles/bob/items", "bob", items(unknown, tc.mode, tc.pin)),
				http.StatusUnprocessableEntity, aliceSkill.String(), unknown.String())
		})
	}
	t.Run("restore", func(t *testing.T) {
		same(t,
			a.json(http.MethodPost, "/api/v1/skills/alice-skill/versions/1/restore", "bob", map[string]any{}),
			a.json(http.MethodPost, "/api/v1/skills/nobody/versions/1/restore", "bob", map[string]any{}),
			http.StatusNotFound, "alice-skill", "nobody")
	})
}

func missingCode(status int) string {
	if status == http.StatusNotFound {
		return "not_found"
	}
	return "invalid"
}

// rawTarGz builds an archive with exactly the given names (no validation), for hostile inputs.
func rawTarGz(t *testing.T, names ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		body := []byte(mdFor("x", "d"))
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg, Format: tar.FormatGNU}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestHostileTarNamesAPI(t *testing.T) {
	a := newTestAPI(t)
	for _, tc := range []struct {
		name  string
		files []string
		code  string
	}{
		{"case-only collision", []string{"SKILL.md", "notes.md", "NOTES.md"}, content.CodeDuplicatePath},
		{"normalization collision", []string{"SKILL.md", "caf\u00e9.md", "cafe\u0301.md"}, content.CodeDuplicatePath},
		{"invalid UTF-8", []string{"SKILL.md", "bad\xffname.md"}, content.CodeUnsafePath},
		{"control character", []string{"SKILL.md", "bad\x01name.md"}, content.CodeUnsafePath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := a.multipartUpload("/api/v1/skills", "alice", "hostile", rawTarGz(t, tc.files...))
			wantProblem(t, rec, http.StatusUnprocessableEntity, tc.code)
		})
	}
}

// multipartUpload posts a skill creation as multipart/form-data with a slug.
func (a *testAPI) multipartUpload(target, who, slug string, tarGz []byte) *httptest.ResponseRecorder {
	a.t.Helper()
	var buf bytes.Buffer
	body := "--b\r\nContent-Disposition: form-data; name=\"slug\"\r\n\r\n" + slug +
		"\r\n--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"s.tar.gz\"\r\nContent-Type: application/gzip\r\n\r\n"
	buf.WriteString(body)
	buf.Write(tarGz)
	buf.WriteString("\r\n--b--\r\n")
	return a.do(http.MethodPost, target, who, &buf, "multipart/form-data; boundary=b", nil)
}

// Two uploads in flight per user; a third is 429 until one finishes. Other users aren't affected.
func TestConcurrentUploadLimit(t *testing.T) {
	a := newTestAPI(t)
	data := []byte("slow upload")
	h := content.HashBytes(data)
	var wg sync.WaitGroup
	var writers []*io.PipeWriter
	codes := make([]int, 2)
	for i := range 2 {
		pr, pw := io.Pipe()
		writers = append(writers, pw)
		wg.Go(func() {
			codes[i] = a.do(http.MethodPut, "/api/v1/blobs/"+h.String(), "alice", pr, "application/octet-stream", nil).Code
		})
		// The write returns once the server is reading the body, i.e. after the limiter let the request in.
		if _, err := pw.Write(data[:1]); err != nil {
			t.Fatal(err)
		}
	}
	rec := a.raw(http.MethodPut, "/api/v1/blobs/"+h.String(), "alice", data)
	wantProblem(t, rec, http.StatusTooManyRequests, "too_many_requests")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}
	wantProblem(t, a.multipartUpload("/api/v1/skills", "alice", "x", rawTarGz(t, "SKILL.md")), http.StatusTooManyRequests, "too_many_requests")
	if rec := a.raw(http.MethodPut, "/api/v1/blobs/"+h.String(), "bob", data); rec.Code != http.StatusNoContent {
		t.Errorf("bob's upload = %d %s", rec.Code, rec.Body)
	}
	for _, pw := range writers {
		_, _ = pw.Write(data[1:])
		_ = pw.Close()
	}
	wg.Wait()
	for i, code := range codes {
		if code != http.StatusNoContent {
			t.Errorf("slow upload %d = %d", i, code)
		}
	}
	if rec := a.raw(http.MethodPut, "/api/v1/blobs/"+h.String(), "alice", data); rec.Code != http.StatusNoContent {
		t.Errorf("upload after the slow ones = %d %s", rec.Code, rec.Body)
	}
}

// slowUpload starts a blob upload whose body stays open until finish is called. It returns once the server is
// reading the body, i.e. after the limiter let the request in. finish sends the rest and returns the status
// once the request is done (and its slot is free).
func (a *testAPI) slowUpload(who string, data []byte) (finish func() int) {
	a.t.Helper()
	pr, pw := io.Pipe()
	h := content.HashBytes(data)
	done := make(chan int, 1)
	go func() {
		done <- a.do(http.MethodPut, "/api/v1/blobs/"+h.String(), who, pr, "application/octet-stream", nil).Code
	}()
	if _, err := pw.Write(data[:1]); err != nil {
		a.t.Fatal(err)
	}
	return func() int {
		_, _ = pw.Write(data[1:])
		_ = pw.Close()
		return <-done
	}
}

// The whole server has six upload slots; a seventh upload is 429 even for a user with none in flight.
func TestGlobalUploadLimit(t *testing.T) {
	a := newTestAPI(t)
	var finishers []func() int
	for i := range 3 {
		who := a.newUser()
		for j := range 2 {
			finishers = append(finishers, a.slowUpload(who, []byte(fmt.Sprintf("slow upload %d", 2*i+j))))
		}
	}
	fresh := a.newUser()
	data := []byte("fresh user")
	rec := a.raw(http.MethodPut, "/api/v1/blobs/"+content.HashBytes(data).String(), fresh, data)
	wantProblem(t, rec, http.StatusTooManyRequests, "too_many_requests")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}
	// Reads aren't limited.
	if rec := a.json(http.MethodGet, "/api/v1/skills", fresh, nil); rec.Code != http.StatusOK {
		t.Errorf("list while uploads are full = %d", rec.Code)
	}
	if code := finishers[0](); code != http.StatusNoContent {
		t.Errorf("slow upload 0 = %d", code)
	}
	if rec := a.raw(http.MethodPut, "/api/v1/blobs/"+content.HashBytes(data).String(), fresh, data); rec.Code != http.StatusNoContent {
		t.Errorf("upload after a slot freed = %d %s", rec.Code, rec.Body)
	}
	for i, finish := range finishers[1:] {
		if code := finish(); code != http.StatusNoContent {
			t.Errorf("slow upload %d = %d", i+1, code)
		}
	}
}

type readSpy struct{ read bool }

func (r *readSpy) Read([]byte) (int, error) { r.read = true; return 0, io.EOF }

// The limiter answers anonymous uploads with 401 itself, before anything reads the body.
func TestUploadWithoutActorIsRefusedBeforeReading(t *testing.T) {
	a := newTestAPI(t)
	h := content.HashBytes([]byte("x"))
	for _, tc := range []struct{ method, path, ct string }{
		{http.MethodPut, "/api/v1/blobs/" + h.String(), "application/octet-stream"},
		{http.MethodPost, "/api/v1/skills", "application/json"},
		{http.MethodPost, "/api/v1/skills/demo/versions", "application/json"},
	} {
		spy := &readSpy{}
		wantProblem(t, a.do(tc.method, tc.path, "", spy, tc.ct, nil), http.StatusUnauthorized, auth.CodeSignInRequired)
		if spy.read {
			t.Errorf("%s %s read the body before refusing", tc.method, tc.path)
		}
	}
}
