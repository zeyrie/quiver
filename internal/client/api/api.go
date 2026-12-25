// Package api is the CLI's HTTP client for the machine endpoints in docs/04-api.md: enrollment, the manifest,
// blobs and reports.
//
// It's hand-written against the spec because the server endpoints don't exist yet (QVR-5, QVR-7). It's kept
// small and isolated behind this package so it can be replaced with the oapi-codegen client generated from
// api/openapi.yaml once those endpoints ship (docs/02, "CLI — Go").
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zeyrie/quiver/internal/version"
)

// Client talks to one quiver server.
type Client struct {
	base    *url.URL
	http    *http.Client
	token   string // machine token; empty before enrollment
	sleep   func(ctx context.Context, d time.Duration) error
	jitter  func(d time.Duration) time.Duration
	uploads chan struct{} // at most MaxParallelUploads uploads at once

	budgetMu sync.Mutex
	budget   time.Duration // retry wait left for this client (one sync)
}

// Retry policy for 429 too_many_requests (the server limits concurrent uploads per user and overall).
const (
	MaxAttempts        = 5
	MaxRetryAfter      = 30 * time.Second
	baseBackoff        = 500 * time.Millisecond
	MaxParallelUploads = 2
	// RetryBudget is the most a client (one sync) waits on 429 retries in total, across all requests.
	RetryBudget = 2 * time.Minute
)

// ErrRetryBudget is returned (wrapping the server's 429) once a client has used up RetryBudget.
var ErrRetryBudget = errors.New("the server is busy and quiver has already waited as long as it will in this run; try again in a few minutes")

// WithRetryBudget replaces RetryBudget (tests).
func WithRetryBudget(d time.Duration) Option {
	return func(c *Client) { c.budget = d }
}

// spend takes d from the retry budget; false if there isn't enough left.
func (c *Client) spend(d time.Duration) bool {
	c.budgetMu.Lock()
	defer c.budgetMu.Unlock()
	if d > c.budget {
		c.budget = 0
		return false
	}
	c.budget -= d
	return true
}

// Option configures a Client.
type Option func(*Client)

// WithSleep replaces the wait between retries (tests make it instant and record it).
func WithSleep(f func(ctx context.Context, d time.Duration) error) Option {
	return func(c *Client) { c.sleep = f }
}

// New returns a client for serverURL. token is the machine token (empty for enrollment).
func New(serverURL, token string, hc *http.Client, opts ...Option) (*Client, error) {
	u, err := ParseServerURL(serverURL)
	if err != nil {
		return nil, err
	}
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	// Never follow redirects: the request carries the machine token, and a redirect (to http, or to another
	// host) would send it somewhere the user didn't enroll with. The 3xx comes back as an error instead.
	c := *hc
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cl := &Client{base: u, http: &c, token: token, sleep: sleepCtx, jitter: jitter, uploads: make(chan struct{}, MaxParallelUploads), budget: RetryBudget}
	for _, o := range opts {
		o(cl)
	}
	return cl, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// jitter returns a random duration in [d/2, d).
func jitter(d time.Duration) time.Duration {
	if d <= 1 {
		return d
	}
	return d/2 + time.Duration(rand.Int64N(int64(d/2))) // #nosec G404 -- backoff jitter, not security
}

// retryDelay is how long to wait before attempt+1 after a 429: Retry-After (seconds or an HTTP date) capped at
// MaxRetryAfter, otherwise exponential backoff with jitter.
func (c *Client) retryDelay(resp *http.Response, attempt int) time.Duration {
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(ra)); err == nil && n >= 0 {
			return min(time.Duration(n)*time.Second, MaxRetryAfter)
		}
		if t, err := http.ParseTime(ra); err == nil {
			return min(max(time.Until(t), 0), MaxRetryAfter)
		}
	}
	return min(c.jitter(baseBackoff<<attempt), MaxRetryAfter)
}

// ParseServerURL checks a server URL: https, or http only for loopback addresses (development and tests).
func ParseServerURL(s string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(s), "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%q isn't a server URL (expected https://quiver.example)", s)
	}
	switch u.Scheme {
	case "https":
	case "http":
		host := u.Hostname()
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, errors.New("the server URL must use https (plain http is only allowed for localhost)")
		}
	default:
		return nil, fmt.Errorf("%q isn't a server URL (expected https://quiver.example)", s)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("the server URL can't contain credentials, a query or a fragment")
	}
	return u, nil
}

// BaseURL is the normalised server URL.
func (c *Client) BaseURL() string { return c.base.String() }

// Problem is an RFC 9457 problem+json error from the server.
type Problem struct {
	Status    int    `json:"status"`
	Title     string `json:"title"`
	Detail    string `json:"detail,omitempty"`
	Code      string `json:"code"`
	RequestID string `json:"request_id,omitempty"`
}

func (p *Problem) Error() string {
	msg := p.Detail
	if msg == "" {
		msg = p.Title
	}
	if msg == "" {
		msg = http.StatusText(p.Status)
	}
	s := fmt.Sprintf("server: %s (%d", msg, p.Status)
	if p.Code != "" {
		s += " " + p.Code
	}
	if p.RequestID != "" {
		s += ", request " + p.RequestID
	}
	return s + ")"
}

// ErrMachineRevoked is returned (wrapped) when the server answers 401 machine_revoked.
var ErrMachineRevoked = errors.New("this machine has been revoked")

// ErrUnauthorized is returned (wrapped) for other 401 answers.
var ErrUnauthorized = errors.New("the server didn't accept this machine's token")

// NetworkError means the server couldn't be reached at all (offline, DNS, refused, TLS).
type NetworkError struct{ Err error }

func (e *NetworkError) Error() string { return "can't reach the server: " + e.Err.Error() }
func (e *NetworkError) Unwrap() error { return e.Err }

// IsOffline reports whether err means the server couldn't be reached.
func IsOffline(err error) bool {
	var ne *NetworkError
	return errors.As(err, &ne)
}

func (c *Client) url(p string) string {
	u := *c.base
	p, query, _ := strings.Cut(p, "?")
	u.Path = strings.TrimRight(u.Path, "/") + p
	u.RawQuery = query
	return u.String()
}

// do sends a JSON request (body may be nil), retrying 429 answers.
func (c *Client) do(ctx context.Context, method, p string, body any, hdr http.Header) (*http.Response, error) {
	var b []byte
	ctype := ""
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			return nil, err
		}
		ctype = "application/json"
	}
	return c.send(ctx, method, p, b, ctype, hdr, true)
}

// send sends one request, and with retry, sends it again after a 429 (up to MaxAttempts in all).
func (c *Client) send(ctx context.Context, method, p string, body []byte, ctype string, hdr http.Header, retry bool) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := c.sendOnce(ctx, method, p, body, ctype, hdr)
		if err != nil || resp.StatusCode != http.StatusTooManyRequests || !retry || attempt+1 >= MaxAttempts {
			return resp, err
		}
		wait := c.retryDelay(resp, attempt)
		if !c.spend(wait) {
			err := decodeError(resp)
			_ = resp.Body.Close()
			return nil, fmt.Errorf("%w (%w)", ErrRetryBudget, err)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

func (c *Client) sendOnce(ctx context.Context, method, p string, body []byte, ctype string, hdr http.Header) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url(p), rd)
	if err != nil {
		return nil, err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("Accept", "application/json, application/problem+json")
	req.Header.Set("User-Agent", "quiver/"+version.Version)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req) // #nosec G704 -- the server URL is the one the user enrolled with
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &NetworkError{Err: stripURL(err)}
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.StatusCode != http.StatusNotModified {
		loc := resp.Header.Get("Location")
		_ = resp.Body.Close()
		return nil, &RedirectError{Status: resp.StatusCode, Location: loc}
	}
	return resp, nil
}

// RedirectError means the server answered with a redirect, which quiver doesn't follow (the request carries
// the machine token). Usually the server URL is wrong, e.g. http instead of https, or a missing path prefix.
type RedirectError struct {
	Status   int
	Location string
}

func (e *RedirectError) Error() string {
	loc := e.Location
	if u, err := url.Parse(loc); err == nil {
		u.RawQuery, u.Fragment, u.User = "", "", nil
		loc = u.String()
	}
	return fmt.Sprintf("the server redirected (%d) to %q; quiver doesn't follow redirects, so check the server URL you enrolled with", e.Status, loc)
}

// stripURL drops the request URL from net/http errors (it's noise, and keeps errors short).
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// decodeError turns a non-2xx response into an error. The body is read but never echoed beyond the
// problem's detail, so a misbehaving proxy can't make us print whatever it returned.
func decodeError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	p := &Problem{Status: resp.StatusCode}
	if strings.Contains(resp.Header.Get("Content-Type"), "json") {
		// The error is discarded and only the problem's own code and detail are shown (never echoed beyond
		// them): a server's error body can't make us print a value from this machine.
		_ = json.Unmarshal(body, p)
		p.Status = resp.StatusCode
	}
	if resp.StatusCode == http.StatusUnauthorized {
		if p.Code == "machine_revoked" {
			return fmt.Errorf("%w: %w", ErrMachineRevoked, p)
		}
		return fmt.Errorf("%w: %w", ErrUnauthorized, p)
	}
	return p
}

func decodeJSON(resp *http.Response, v any) error {
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(v); err != nil {
		return fmt.Errorf("the server sent an invalid response: %w", err)
	}
	return nil
}

// EnrollRequest is POST /api/v1/enroll.
type EnrollRequest struct {
	PublicKey string `json:"public_key"` // base64 of the raw X25519 public key
	Platform  string `json:"platform"`   // e.g. darwin/arm64
	Hostname  string `json:"hostname"`
	Label     string `json:"label,omitempty"`
	Profile   string `json:"profile,omitempty"`
}

// EnrollResponse is the device authorization answer (RFC 8628 shaped).
type EnrollResponse struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete,omitempty"`
	Interval                int    `json:"interval"`             // seconds between polls
	ExpiresIn               int    `json:"expires_in,omitempty"` // seconds; docs/05 says 10 minutes
}

// Enroll starts enrollment.
func (c *Client) Enroll(ctx context.Context, r EnrollRequest) (*EnrollResponse, error) {
	resp, err := c.do(ctx, http.MethodPost, "/api/v1/enroll", r, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return nil, decodeError(resp)
	}
	var out EnrollResponse
	if err := decodeJSON(resp, &out); err != nil {
		return nil, err
	}
	if out.DeviceCode == "" || out.UserCode == "" {
		return nil, errors.New("the server's enrollment answer is missing the device or user code")
	}
	return &out, nil
}

// PollResult is the outcome of one poll.
type PollResult struct {
	Pending   bool    `json:"-"` // not approved yet; keep polling
	SlowDown  bool    `json:"-"` // poll less often
	MachineID string  `json:"machine_id"`
	Token     string  `json:"token"` // qv_dev_…, shown once
	Account   Account `json:"account"`
}

// Account is the user a machine was enrolled into. Older servers don't send it (empty).
type Account struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
}

// Name is how the CLI names the account: "Ann Example (ann)", "ann", or "" when unknown.
func (a Account) Name() string {
	switch {
	case a.Username == "":
		return ""
	case a.DisplayName == "" || a.DisplayName == a.Username:
		return a.Username
	default:
		return a.DisplayName + " (" + a.Username + ")"
	}
}

// Enrollment outcomes that end polling.
var (
	ErrEnrollExpired = errors.New("the enrollment request expired before it was approved")
	ErrEnrollDenied  = errors.New("the enrollment request was denied in the console")
)

// Poll asks whether enrollment was approved: 428 → pending; 200 → the machine token.
func (c *Client) Poll(ctx context.Context, deviceCode string) (*PollResult, error) {
	b, err := json.Marshal(map[string]string{"device_code": deviceCode})
	if err != nil {
		return nil, err
	}
	// No retry here: for polling, 429 means "slow down", which the caller handles.
	resp, err := c.send(ctx, http.MethodPost, "/api/v1/enroll/poll", b, "application/json", nil, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusPreconditionRequired {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return &PollResult{Pending: true}, nil
	}
	if resp.StatusCode/100 != 2 {
		err := decodeError(resp)
		var p *Problem
		if errors.As(err, &p) {
			switch {
			case p.Code == "slow_down" || resp.StatusCode == http.StatusTooManyRequests:
				return &PollResult{Pending: true, SlowDown: true}, nil
			case p.Code == "authorization_pending" || p.Code == "conflict_retry":
				// conflict_retry: the poll collided with another change on the server; the next poll retries it.
				return &PollResult{Pending: true}, nil
			case p.Code == "expired_token" || p.Code == "expired" || resp.StatusCode == http.StatusGone:
				return nil, ErrEnrollExpired
			case p.Code == "access_denied":
				return nil, ErrEnrollDenied
			}
		}
		return nil, err
	}
	var out PollResult
	if err := decodeJSON(resp, &out); err != nil {
		return nil, err
	}
	if out.Token == "" || out.MachineID == "" {
		return nil, errors.New("the server approved the enrollment but sent no token")
	}
	return &out, nil
}

// ManifestResult is a manifest fetch: either NotModified, or the raw body with its ETag.
type ManifestResult struct {
	NotModified bool
	ETag        string
	Body        []byte
}

// Manifest fetches GET /api/v1/machines/me/manifest, sending If-None-Match when etag isn't empty.
func (c *Client) Manifest(ctx context.Context, etag string) (*ManifestResult, error) {
	hdr := http.Header{}
	if etag != "" {
		hdr.Set("If-None-Match", etag)
	}
	resp, err := c.do(ctx, http.MethodGet, "/api/v1/machines/me/manifest", nil, hdr)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified {
		return &ManifestResult{NotModified: true, ETag: etag}, nil
	}
	if resp.StatusCode/100 != 2 {
		return nil, decodeError(resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, &NetworkError{Err: err}
	}
	return &ManifestResult{ETag: resp.Header.Get("ETag"), Body: body}, nil
}

// MaxBlobSize is the largest blob the CLI downloads: the server's limit for one file in a skill (5 MiB);
// trees and instruction documents are far smaller.
const MaxBlobSize = 5 << 20

// Blob fetches GET /api/v1/blobs/{sha256}. The caller verifies the hash.
func (c *Client) Blob(ctx context.Context, sha256hex string) ([]byte, error) {
	resp, err := c.do(ctx, http.MethodGet, "/api/v1/blobs/"+url.PathEscape(sha256hex), nil, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return nil, decodeError(resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxBlobSize+1))
	if err != nil {
		return nil, &NetworkError{Err: err}
	}
	if len(body) > MaxBlobSize {
		return nil, fmt.Errorf("blob %s is larger than %d bytes, the most the server stores for one file", sha256hex, MaxBlobSize)
	}
	return body, nil
}

// PutBlob uploads a blob (PUT /api/v1/blobs/{sha256}); the server checks the hash. At most
// MaxParallelUploads run at once per client; 429 answers are retried.
func (c *Client) PutBlob(ctx context.Context, sha256hex string, data []byte) error {
	select {
	case c.uploads <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-c.uploads }()
	resp, err := c.send(ctx, http.MethodPut, "/api/v1/blobs/"+url.PathEscape(sha256hex), data, "application/octet-stream", nil, true)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return decodeError(resp)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return nil
}

// Report is POST /api/v1/machines/me/report.
type Report struct {
	AppliedRevision int64        `json:"applied_revision"`
	CLIVersion      string       `json:"cli_version"`
	Doctor          ReportDoctor `json:"doctor"`
	LocalSkills     []string     `json:"local_skills"`
}

// ReportDoctor is the drift summary of a sync.
type ReportDoctor struct {
	Drift     []ReportItem `json:"drift"`     // local edits kept
	Conflicts []ReportItem `json:"conflicts"` // local edits backed up and replaced
	Skipped   []ReportItem `json:"skipped"`   // existing files not adopted (needs confirmation)
	Errors    []ReportItem `json:"errors"`
	// PlainTextSecrets is how many plain-text secrets doctor found in agent config files (a count only, never
	// locations or values). Nil = not checked (a sync).
	PlainTextSecrets *int `json:"plain_text_secrets,omitempty"`
}

// ReportItem is one item in the drift summary.
type ReportItem struct {
	Target  string `json:"target"`
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	KeyPath string `json:"key_path,omitempty"`
	Message string `json:"message,omitempty"`
}

// SendReport posts a sync report.
func (c *Client) SendReport(ctx context.Context, r Report) error {
	resp, err := c.do(ctx, http.MethodPost, "/api/v1/machines/me/report", r, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return decodeError(resp)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return nil
}

// ETagRevision parses a revision out of an ETag like `"42"` or `W/"42"` (0 if it isn't a number).
func ETagRevision(etag string) int64 {
	s := strings.Trim(strings.TrimPrefix(etag, "W/"), `"`)
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}
