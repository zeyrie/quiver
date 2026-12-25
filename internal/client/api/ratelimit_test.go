package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/zeyrie/quiver/internal/client/api"
	"github.com/zeyrie/quiver/internal/client/fakeserver"
)

type waits struct {
	mu sync.Mutex
	d  []time.Duration
}

func (w *waits) sleep(_ context.Context, d time.Duration) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.d = append(w.d, d)
	return nil
}

func hash(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestTooManyRequestsIsRetried(t *testing.T) {
	srv := fakeserver.New(t)
	h := srv.AddBlob([]byte("content"))[len("sha256:"):]

	// Retry-After is honoured (and capped at 30 s).
	srv.Busy, srv.RetryAfter = 2, "120"
	w := &waits{}
	c, _ := api.New(srv.URL, srv.Token, srv.Client(), api.WithSleep(w.sleep))
	b, err := c.Blob(context.Background(), h)
	if err != nil || string(b) != "content" {
		t.Fatalf("Blob after two 429s: %q, %v", b, err)
	}
	if len(w.d) != 2 || w.d[0] != api.MaxRetryAfter || w.d[1] != api.MaxRetryAfter {
		t.Fatalf("waits = %v, want two capped Retry-After waits", w.d)
	}

	// Without Retry-After: exponential backoff with jitter, and it gives up after MaxAttempts.
	srv.Busy, srv.RetryAfter = 100, ""
	w = &waits{}
	c, _ = api.New(srv.URL, srv.Token, srv.Client(), api.WithSleep(w.sleep))
	_, err = c.Blob(context.Background(), h)
	var p *api.Problem
	if !errors.As(err, &p) || p.Status != http.StatusTooManyRequests {
		t.Fatalf("err = %v, want the final 429", err)
	}
	if len(w.d) != api.MaxAttempts-1 {
		t.Fatalf("%d waits, want %d", len(w.d), api.MaxAttempts-1)
	}
	for i := 1; i < len(w.d); i++ {
		lo := 500 * time.Millisecond << i / 2
		if w.d[i] < lo || w.d[i] >= 500*time.Millisecond<<i {
			t.Errorf("wait %d = %v, want in [%v, %v)", i, w.d[i], lo, 500*time.Millisecond<<i)
		}
	}
}

func TestUploadsAreLimitedToTwo(t *testing.T) {
	srv := fakeserver.New(t)
	srv.UploadDelay = 30 * time.Millisecond
	w := &waits{}
	c, _ := api.New(srv.URL, srv.Token, srv.Client(), api.WithSleep(w.sleep))
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Go(func() {
			data := []byte(fmt.Sprintf("blob %d", i))
			errs <- c.PutBlob(context.Background(), hash(data), data)
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if m := srv.MaxInflightUploads(); m > api.MaxParallelUploads || m == 0 {
		t.Fatalf("max uploads in flight = %d, want 1..%d", m, api.MaxParallelUploads)
	}
	if srv.TooManyAnswers() != 0 {
		t.Fatalf("the server had to refuse %d uploads", srv.TooManyAnswers())
	}

	// A busy server's 429 on upload is retried too.
	srv.Busy = 1
	data := []byte("late")
	if err := c.PutBlob(context.Background(), hash(data), data); err != nil {
		t.Fatalf("upload after a 429: %v", err)
	}
}

func TestRetryBudgetPerClient(t *testing.T) {
	srv := fakeserver.New(t)
	h := srv.AddBlob([]byte("content"))[len("sha256:"):]
	srv.RetryAfter = "20"
	w := &waits{}
	c, _ := api.New(srv.URL, srv.Token, srv.Client(), api.WithSleep(w.sleep), api.WithRetryBudget(50*time.Second))

	// Two 20 s waits fit in the 50 s budget.
	srv.Busy = 2
	if _, err := c.Blob(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	// The next request's first 20 s wait doesn't: it fails at once, without waiting.
	srv.Busy = 1
	_, err := c.Blob(context.Background(), h)
	var p *api.Problem
	if !errors.Is(err, api.ErrRetryBudget) || !errors.As(err, &p) || p.Status != http.StatusTooManyRequests {
		t.Fatalf("err = %v, want ErrRetryBudget wrapping the 429", err)
	}
	if len(w.d) != 2 {
		t.Fatalf("waited %v, want only the first two waits", w.d)
	}
	// Spent is spent: later 429s fail immediately too.
	srv.Busy = 1
	if _, err := c.Blob(context.Background(), h); !errors.Is(err, api.ErrRetryBudget) {
		t.Fatalf("err = %v", err)
	}
	// A new client (a new sync) has a fresh budget.
	srv.Busy = 1
	c2, _ := api.New(srv.URL, srv.Token, srv.Client(), api.WithSleep(w.sleep))
	if _, err := c2.Blob(context.Background(), h); err != nil {
		t.Fatal(err)
	}
}
