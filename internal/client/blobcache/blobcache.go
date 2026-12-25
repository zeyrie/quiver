// Package blobcache is the CLI's content-addressed store (~/.cache/quiver/store/): blobs keyed by SHA-256, verified
// on the way in and on the way out, shared across profiles and syncs.
package blobcache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/manifest"
)

// Fetcher downloads a blob by its hex SHA-256 (the API client).
type Fetcher interface {
	Blob(ctx context.Context, sha256hex string) ([]byte, error)
}

// Cache is a directory of blobs: <dir>/<first two hex chars>/<hex>.
type Cache struct {
	Dir string
}

// New returns a cache in dir.
func New(dir string) *Cache { return &Cache{Dir: dir} }

// ErrMissing is returned when a blob isn't in the cache.
var ErrMissing = errors.New("blob not in the local cache")

// HashMismatchError means content didn't hash to the name it was requested by.
type HashMismatchError struct{ Want, Got string }

func (e *HashMismatchError) Error() string {
	return fmt.Sprintf("content hash mismatch: expected %s, got %s", e.Want, e.Got)
}

// Sum returns the hex SHA-256 of data.
func Sum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

func (c *Cache) path(h string) string { return filepath.Join(c.Dir, h[:2], h) }

// Has reports whether the blob is cached.
func (c *Cache) Has(h string) bool {
	_, err := os.Stat(c.path(h))
	return err == nil
}

// Get returns a cached blob after checking its hash (a damaged cache entry is removed and reported missing).
func (c *Cache) Get(hash string) ([]byte, error) {
	h, err := manifest.ParseHash(hash)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(c.path(h))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrMissing, h)
	}
	if err != nil {
		return nil, err
	}
	if got := Sum(data); got != h {
		_ = fsx.Remove(c.path(h))
		return nil, fmt.Errorf("%w: %s (the cached copy was damaged and has been removed)", ErrMissing, h)
	}
	return data, nil
}

// Put stores data under hash, refusing it if it doesn't hash to that name.
func (c *Cache) Put(hash string, data []byte) error {
	h, err := manifest.ParseHash(hash)
	if err != nil {
		return err
	}
	if got := Sum(data); got != h {
		return &HashMismatchError{Want: h, Got: got}
	}
	if c.Has(h) {
		return nil
	}
	if err := fsx.MkdirAll(filepath.Dir(c.path(h)), 0o755); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(c.path(h), data, 0o444, false)
}

// Fetch makes sure every blob the manifest needs is cached: the manifest's direct blobs, and for trees, every
// file they list. Downloads are verified before they're stored. It returns how many blobs it downloaded.
func (c *Cache) Fetch(ctx context.Context, m *manifest.Manifest, f Fetcher) (int, error) {
	n := 0
	get := func(h string) ([]byte, error) {
		if data, err := c.Get(h); err == nil {
			return data, nil
		} else if !errors.Is(err, ErrMissing) {
			return nil, err
		}
		if f == nil {
			return nil, fmt.Errorf("%w: %s (and the server is unreachable)", ErrMissing, h)
		}
		data, err := f.Blob(ctx, h)
		if err != nil {
			return nil, fmt.Errorf("downloading blob %s: %w", h, err)
		}
		if err := c.Put(h, data); err != nil {
			return nil, fmt.Errorf("blob %s from the server: %w", h, err)
		}
		n++
		return data, nil
	}
	trees := map[string]bool{}
	for _, s := range m.Skills {
		if s.Tree != "" {
			h, _ := manifest.ParseHash(s.Tree)
			trees[h] = true
		}
	}
	for _, h := range m.Blobs() {
		data, err := get(h)
		if err != nil {
			return n, err
		}
		if !trees[h] {
			continue
		}
		entries, err := manifest.ParseTree(data)
		if err != nil {
			return n, err
		}
		for _, e := range entries {
			if _, err := get(e.Blob); err != nil {
				return n, err
			}
		}
	}
	return n, nil
}

// Tree reads and parses a cached tree blob.
func (c *Cache) Tree(hash string) ([]manifest.TreeEntry, error) {
	data, err := c.Get(hash)
	if err != nil {
		return nil, err
	}
	return manifest.ParseTree(data)
}
