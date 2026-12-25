package store_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zeyrie/quiver/internal/store"
)

// Connection errors name the problem but never the password in QUIVER_DATABASE_URL.
func TestOpenErrorsDontLeakThePassword(t *testing.T) {
	const password = "pw-LEAKCHECK-123"
	dsns := map[string]string{
		"invalid":     "postgres://quiver:" + password + "@bad host/quiver",
		"unreachable": "postgres://quiver:" + password + "@127.0.0.1:1/quiver?sslmode=disable&connect_timeout=1",
	}
	for name, dsn := range dsns {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			pool, err := store.Open(ctx, dsn)
			if err == nil {
				pool.Close()
				t.Fatal("Open succeeded")
			}
			if strings.Contains(err.Error(), password) {
				t.Errorf("error contains the password: %v", err)
			}
		})
	}
}
