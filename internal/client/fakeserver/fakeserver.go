// Package fakeserver is an in-process stand-in for quiver-server's machine endpoints (docs/04-api.md:
// enroll, poll, manifest with ETag, blobs, report), for CLI tests until QVR-5/QVR-7 ship the real ones.
// Nothing here is used by the real CLI.
package fakeserver

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zeyrie/quiver/internal/client/api"
	"github.com/zeyrie/quiver/internal/client/manifest"
)

// Server is a fake quiver server.
type Server struct {
	*httptest.Server

	mu sync.Mutex
	// Token is the machine token handed out on approval: a generated fake value, never a real one.
	Token string
	// ApproveAfterPolls approves the enrollment on that poll (0 = never, unless Approve is called).
	ApproveAfterPolls int
	// ExpireAfterPolls answers expired_token on that poll (0 = never).
	ExpireAfterPolls int
	// ExpiresIn is sent as expires_in (seconds).
	ExpiresIn int

	// Busy answers the next Busy blob requests (GET or PUT) with 429 too_many_requests.
	Busy int
	// RetryAfter is sent as Retry-After with those 429s ("" = none).
	RetryAfter string
	// UploadDelay keeps each upload in flight this long (to observe parallelism).
	UploadDelay time.Duration
	// MaxUploads is the server's concurrent upload limit (like QVR-6: 2 per user); 0 = 2.
	MaxUploads int
	// FailSelfRevoke answers DELETE /api/v1/machines/me with 500 internal (and doesn't revoke), for the
	// offline/error fallback of `quiver unenroll`.
	FailSelfRevoke bool

	inflight    atomic.Int32
	maxInflight atomic.Int32
	tooMany     int

	approved    bool
	polls       int
	revoked     bool
	selfRevokes int
	manifest    manifest.Manifest
	blobs       map[string][]byte
	enrollments []api.EnrollRequest
	reports     []api.Report
	ifNoneMatch []string
}

// New starts a fake server; it's closed when the test ends.
func New(t testing.TB) *Server {
	t.Helper()
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	s := &Server{
		Token:     "qv_dev_" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)),
		ExpiresIn: 600,
		blobs:     map[string][]byte{},
		manifest:  manifest.Manifest{Revision: 1, Profile: "personal"},
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.Close)
	return s
}

// AddBlob stores content and returns "sha256:<hex>".
func (s *Server) AddBlob(content []byte) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addBlobLocked(content)
}

func (s *Server) addBlobLocked(content []byte) string {
	sum := sha256.Sum256(content)
	h := hex.EncodeToString(sum[:])
	s.blobs[h] = append([]byte(nil), content...)
	return "sha256:" + h
}

// AddTree stores files (path → content; paths ending in .sh are executable) and their tree; returns the
// tree's "sha256:<hex>".
func (s *Server) AddTree(files map[string]string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := []manifest.TreeEntry{}
	for p, c := range files {
		mode := "0644"
		if strings.HasSuffix(p, ".sh") {
			mode = "0755"
		}
		entries = append(entries, manifest.TreeEntry{Path: p, Mode: mode, Blob: strings.TrimPrefix(s.addBlobLocked([]byte(c)), "sha256:")})
	}
	tree, _ := json.Marshal(entries)
	return s.addBlobLocked(tree)
}

// SetManifest replaces the manifest; the revision is set by the caller.
func (s *Server) SetManifest(m manifest.Manifest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.manifest = m
}

// Manifest returns a copy of the current manifest.
func (s *Server) Manifest() manifest.Manifest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.manifest
}

// Approve approves the pending enrollment.
func (s *Server) Approve() { s.mu.Lock(); s.approved = true; s.mu.Unlock() }

// Revoke makes every machine request fail with 401 machine_revoked.
func (s *Server) Revoke() { s.mu.Lock(); s.revoked = true; s.mu.Unlock() }

// SelfRevokes counts the successful DELETE /api/v1/machines/me requests (each revoked the machine itself).
func (s *Server) SelfRevokes() int { s.mu.Lock(); defer s.mu.Unlock(); return s.selfRevokes }

// Enrollments returns the enrollment requests received.
func (s *Server) Enrollments() []api.EnrollRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]api.EnrollRequest(nil), s.enrollments...)
}

// Reports returns the sync reports received.
func (s *Server) Reports() []api.Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]api.Report(nil), s.reports...)
}

// IfNoneMatch returns the If-None-Match header of every manifest request ("" when absent).
func (s *Server) IfNoneMatch() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ifNoneMatch...)
}

func problem(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(api.Problem{Status: status, Title: http.StatusText(status), Code: code, Detail: detail})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// MaxInflightUploads is the most uploads that were in flight at once.
func (s *Server) MaxInflightUploads() int { return int(s.maxInflight.Load()) }

// TooManyAnswers counts the 429s sent.
func (s *Server) TooManyAnswers() int { s.mu.Lock(); defer s.mu.Unlock(); return s.tooMany }

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	isBlob := strings.HasPrefix(r.URL.Path, "/api/v1/blobs/")
	s.mu.Lock()
	if isBlob && s.Busy > 0 {
		s.Busy--
		s.tooMany++
		if s.RetryAfter != "" {
			w.Header().Set("Retry-After", s.RetryAfter)
		}
		s.mu.Unlock()
		problem(w, http.StatusTooManyRequests, "too_many_requests", "Too many uploads at once; try again shortly.")
		return
	}
	authOK := r.Header.Get("Authorization") == "Bearer "+s.Token && !s.revoked
	limit, delay := s.MaxUploads, s.UploadDelay
	s.mu.Unlock()
	if isBlob && r.Method == http.MethodPut && authOK {
		s.upload(w, r, limit, delay)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/enroll":
		var req api.EnrollRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.PublicKey == "" {
			problem(w, http.StatusUnprocessableEntity, "invalid_input", "public_key is required")
			return
		}
		s.enrollments = append(s.enrollments, req)
		writeJSON(w, api.EnrollResponse{
			DeviceCode: "dc-1", UserCode: "KXQM-4TRB", VerificationURI: s.URL + "/auth/device", Interval: 1, ExpiresIn: s.ExpiresIn,
		})
		return
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/enroll/poll":
		s.polls++
		if s.ExpireAfterPolls > 0 && s.polls >= s.ExpireAfterPolls {
			problem(w, http.StatusBadRequest, "expired_token", "The enrollment request expired.")
			return
		}
		if s.ApproveAfterPolls > 0 && s.polls >= s.ApproveAfterPolls {
			s.approved = true
		}
		if !s.approved {
			problem(w, http.StatusPreconditionRequired, "authorization_pending", "Waiting for approval.")
			return
		}
		writeJSON(w, map[string]any{"machine_id": "m-test-1", "token": s.Token,
			"account": map[string]string{"username": "ann", "display_name": "Ann Example"}})
		return
	}

	if r.Header.Get("Authorization") != "Bearer "+s.Token {
		problem(w, http.StatusUnauthorized, "unauthorized", "Sign in first.")
		return
	}
	if s.revoked {
		problem(w, http.StatusUnauthorized, "machine_revoked", "This machine was revoked.")
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/machines/me/manifest":
		etag := fmt.Sprintf(`"%d"`, s.manifest.Revision)
		s.ifNoneMatch = append(s.ifNoneMatch, r.Header.Get("If-None-Match"))
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		writeJSON(w, s.manifest)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/blobs/"):
		b, ok := s.blobs[strings.TrimPrefix(r.URL.Path, "/api/v1/blobs/")]
		if !ok {
			problem(w, http.StatusNotFound, "not_found", "No such blob.")
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(b)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/machines/me/report":
		var rep api.Report
		if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
			problem(w, http.StatusUnprocessableEntity, "invalid_input", "bad report")
			return
		}
		s.reports = append(s.reports, rep)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/machines/me":
		if s.FailSelfRevoke {
			problem(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
		s.revoked = true
		s.selfRevokes++
		w.WriteHeader(http.StatusNoContent)
	default:
		problem(w, http.StatusNotFound, "not_found", "No such endpoint.")
	}
}

// upload handles PUT /api/v1/blobs/{sha256} without holding the lock, so parallel uploads can be observed. Like
// the real server, it answers 429 before reading the body when too many are in flight.
func (s *Server) upload(w http.ResponseWriter, r *http.Request, limit int, delay time.Duration) {
	if limit == 0 {
		limit = 2
	}
	n := s.inflight.Add(1)
	defer s.inflight.Add(-1)
	if int(n) > limit {
		s.mu.Lock()
		s.tooMany++
		s.mu.Unlock()
		problem(w, http.StatusTooManyRequests, "too_many_requests", "Too many uploads at once; try again shortly.")
		return
	}
	for {
		m := s.maxInflight.Load()
		if n <= m || s.maxInflight.CompareAndSwap(m, n) {
			break
		}
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 6<<20))
	if err != nil {
		problem(w, http.StatusBadRequest, "invalid_input", "unreadable body")
		return
	}
	time.Sleep(delay)
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != strings.TrimPrefix(r.URL.Path, "/api/v1/blobs/") {
		problem(w, http.StatusUnprocessableEntity, "hash_mismatch", "The content doesn't match its hash.")
		return
	}
	s.mu.Lock()
	s.blobs[hex.EncodeToString(sum[:])] = body
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}
