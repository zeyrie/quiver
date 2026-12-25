package store_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/blobcache"
	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/store"
)

func putTree(t *testing.T, c *blobcache.Cache, files map[string]string, exec ...string) string {
	t.Helper()
	isExec := map[string]bool{}
	for _, e := range exec {
		isExec[e] = true
	}
	var entries []manifest.TreeEntry
	for p, content := range files {
		h := blobcache.Sum([]byte(content))
		if err := c.Put(h, []byte(content)); err != nil {
			t.Fatal(err)
		}
		mode := "0644"
		if isExec[p] {
			mode = "0755"
		}
		entries = append(entries, manifest.TreeEntry{Path: p, Mode: mode, Blob: h})
	}
	tree, _ := json.Marshal(entries)
	th := blobcache.Sum(tree)
	if err := c.Put(th, tree); err != nil {
		t.Fatal(err)
	}
	return "sha256:" + th
}

func TestSkillStore(t *testing.T) {
	sb := clienttest.New(t)
	if err := sb.Paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	c := blobcache.New(sb.Paths.Store())
	e := apply.New(sb.Paths)
	m := &manifest.Manifest{Revision: 1}
	env := apply.Env{Home: sb.Paths.Home, QuiverHome: sb.Paths.QuiverHome, Manifest: m, Blobs: c}
	sync := func() *apply.Result {
		t.Helper()
		p, err := e.Plan(context.Background(), env, []apply.Target{store.New()}, []string{store.Name})
		if err != nil {
			t.Fatal(err)
		}
		res, err := e.Apply(context.Background(), p, apply.Options{})
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range res.Errors() {
			t.Fatalf("item error: %v", o.Err)
		}
		return res
	}
	dir := sb.Paths.SkillDir("demo")

	m.Skills = []manifest.Skill{
		{ID: "demo", Origin: "own", Tree: putTree(t, c, map[string]string{"SKILL.md": "v1", "scripts/run.sh": "#!/bin/sh\n"}, "scripts/run.sh")},
		{ID: "pack-sharing", Origin: "installer", Source: "pack"},
	}
	sync()
	mode := func(rel string) os.FileMode {
		fi, err := os.Stat(filepath.Join(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		return fi.Mode().Perm()
	}
	if mode(".") != 0o555 || mode("scripts") != 0o555 || mode("SKILL.md") != 0o444 || mode("scripts/run.sh") != 0o555 {
		t.Fatalf("modes: dir %v scripts %v SKILL.md %v run.sh %v", mode("."), mode("scripts"), mode("SKILL.md"), mode("scripts/run.sh"))
	}
	if _, err := os.Stat(sb.Paths.SkillDir("pack-sharing")); !os.IsNotExist(err) {
		t.Fatal("installer skills must not be copied into the store")
	}

	// A new version replaces a file inside the read-only directories, adds one and drops one.
	m.Revision = 2
	m.Skills = m.Skills[:1]
	m.Skills[0].Tree = putTree(t, c, map[string]string{"SKILL.md": "v2", "refs/a.md": "a"})
	res := sync()
	if b, _ := os.ReadFile(filepath.Join(dir, "SKILL.md")); string(b) != "v2" {
		t.Fatalf("SKILL.md = %q", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "scripts")); !os.IsNotExist(err) {
		t.Fatal("the dropped directory is still there")
	}
	if mode(".") != 0o555 || mode("refs") != 0o555 {
		t.Fatal("store directories aren't read-only after an update")
	}
	if res.BackupDir != "" {
		t.Fatal("the store (rebuildable from the server) shouldn't be backed up")
	}

	// editable: true makes the store writable.
	m.Revision = 3
	m.Editable = true
	sync()
	if mode(".") != 0o755 || mode("SKILL.md") != 0o644 {
		t.Fatalf("editable modes: %v %v", mode("."), mode("SKILL.md"))
	}
	m.Editable = false

	// The skill leaves the profile: its directory goes.
	m.Revision = 4
	m.Skills = nil
	sync()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("skill directory still there: %v", err)
	}
}
