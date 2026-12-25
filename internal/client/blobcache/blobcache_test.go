package blobcache

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/zeyrie/quiver/internal/client/manifest"
)

type mapFetcher struct {
	blobs map[string][]byte
	calls int
	lie   bool // return the wrong bytes
}

func (f *mapFetcher) Blob(_ context.Context, h string) ([]byte, error) {
	f.calls++
	b, ok := f.blobs[h]
	if !ok {
		return nil, errors.New("not found")
	}
	if f.lie {
		return append([]byte("tampered "), b...), nil
	}
	return b, nil
}

// fixture builds a manifest with one skill (a tree of two files) and instructions, and the blobs it needs.
func fixture(t *testing.T) (*manifest.Manifest, map[string][]byte) {
	t.Helper()
	blobs := map[string][]byte{}
	add := func(b []byte) string {
		h := Sum(b)
		blobs[h] = b
		return h
	}
	skill := add([]byte("---\nname: demo\n---\n"))
	script := add([]byte("#!/bin/sh\necho hi\n"))
	tree, err := json.Marshal([]manifest.TreeEntry{
		{Path: "SKILL.md", Mode: "0644", Blob: skill},
		{Path: "scripts/run.sh", Mode: "0755", Blob: script},
	})
	if err != nil {
		t.Fatal(err)
	}
	th := add(tree)
	instr := add([]byte("# Be nice\n"))
	m := &manifest.Manifest{
		Revision:     1,
		Skills:       []manifest.Skill{{ID: "demo", Origin: "own", Tree: "sha256:" + th}},
		Instructions: map[string][]string{"opencode": {"sha256:" + instr}},
	}
	return m, blobs
}

func TestFetchVerifiesAndCaches(t *testing.T) {
	c := New(filepath.Join(t.TempDir(), "store"))
	m, blobs := fixture(t)

	liar := &mapFetcher{blobs: blobs, lie: true}
	_, err := c.Fetch(context.Background(), m, liar)
	var mm *HashMismatchError
	if !errors.As(err, &mm) {
		t.Fatalf("tampered blob: err = %v, want HashMismatchError", err)
	}

	f := &mapFetcher{blobs: blobs}
	n, err := c.Fetch(context.Background(), m, f)
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Fatalf("downloaded %d blobs, want 4 (tree, 2 files, instructions)", n)
	}
	// Everything is cached now: no downloads, and offline (no fetcher) works too.
	if n, err := c.Fetch(context.Background(), m, f); err != nil || n != 0 {
		t.Fatalf("second fetch: %d, %v", n, err)
	}
	if _, err := c.Fetch(context.Background(), m, nil); err != nil {
		t.Fatalf("offline fetch with a full cache: %v", err)
	}
	entries, err := c.Tree(m.Skills[0].Tree)
	if err != nil || len(entries) != 2 || !entries[1].Executable() || entries[0].Executable() {
		t.Fatalf("tree: %+v, %v", entries, err)
	}

	// A damaged cache entry is detected, removed and fetched again.
	h, _ := manifest.ParseHash(m.Instructions["opencode"][0])
	p := filepath.Join(c.Dir, h[:2], h)
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("bit rot"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(h); !errors.Is(err, ErrMissing) {
		t.Fatalf("damaged blob: %v, want ErrMissing", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("damaged blob wasn't removed")
	}
	if _, err := c.Fetch(context.Background(), m, nil); !errors.Is(err, ErrMissing) {
		t.Fatalf("offline with a missing blob: %v", err)
	}
	if n, err := c.Fetch(context.Background(), m, f); err != nil || n != 1 {
		t.Fatalf("refetch: %d, %v", n, err)
	}
}

func TestPutRejectsWrongHash(t *testing.T) {
	c := New(t.TempDir())
	if err := c.Put(Sum([]byte("a")), []byte("b")); err == nil {
		t.Fatal("Put accepted content under the wrong hash")
	}
	if err := c.Put("not-a-hash", []byte("b")); err == nil {
		t.Fatal("Put accepted an invalid hash")
	}
}

func TestUnsafeTreePaths(t *testing.T) {
	h := Sum([]byte("x"))
	for _, p := range []string{"../escape", "/abs", "a/../../b", "a//b", "", "a\\b", "./a"} {
		tree, _ := json.Marshal([]manifest.TreeEntry{{Path: p, Mode: "0644", Blob: h}})
		if _, err := manifest.ParseTree(tree); err == nil {
			t.Errorf("ParseTree accepted %q", p)
		}
	}
}
