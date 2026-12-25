package importer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/fsx"
)

// keepFile keeps a 0644 file original of path and returns the record.
func keepFile(t *testing.T, state, path, body string) *Originals {
	t.Helper()
	writeFile(t, path, body)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	o, err := LoadOriginals(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Keep(Original{Path: path, Kind: "file", Action: "retire", Hash: hashOf([]byte(body))}, path); err != nil {
		t.Fatal(err)
	}
	return o
}

// The stored copy is 0600 in a 0700 directory, the record has the original's 0644, and Restore gives back the
// same bytes with 0644. A digest check still catches a changed copy and a changed permission record.
func TestOriginalsArePrivateAndRestoreTheMode(t *testing.T) {
	state, home := t.TempDir(), t.TempDir()
	path := filepath.Join(home, ".config", "opencode", "opencode.json")
	const body = "{\"token\": \"fake-not-real\"}\n"
	o := keepFile(t, state, path, body)
	it := o.Items[0]
	if it.Perms["."] != 0o644 {
		t.Fatalf("recorded perms = %v", it.Perms)
	}
	stored := filepath.Join(state, OriginalsDir, it.Stored)
	if fi, err := os.Stat(stored); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("stored copy: %v %v, want 0600", fi, err)
	}
	for _, d := range []string{filepath.Dir(stored), filepath.Join(state, OriginalsDir)} {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v, want 0700", d, fi, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(state, OriginalsFile))
	if err != nil || !strings.Contains(string(data), `"perms": {`) || !strings.Contains(string(data), `".": "0644"`) {
		t.Fatalf("originals.json: %s %v", data, err)
	}

	// A permission record changed by hand no longer matches the digest.
	tampered, err := LoadOriginals(state)
	if err != nil {
		t.Fatal(err)
	}
	tampered.Items[0].Perms = fsx.Perms{".": 0o777}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	res, err := tampered.Restore(nil)
	if err != nil || len(res) != 1 || res[0].Done || !strings.Contains(res[0].Reason, "changed since it was kept") {
		t.Fatalf("restore with a tampered record = %+v %v", res, err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("restored despite the tampered record: %v", err)
	}

	// Restore saved the record it kept (with the tampered permissions): put the true one back.
	tampered.Items[0].Perms = fsx.Perms{".": 0o644}
	if err := tampered.Save(); err != nil {
		t.Fatal(err)
	}
	o, err = LoadOriginals(state)
	if err != nil {
		t.Fatal(err)
	}
	res, err = o.Restore(nil)
	if err != nil || len(res) != 1 || !res[0].Done || res[0].Already {
		t.Fatalf("restore = %+v %v", res, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != body {
		t.Fatalf("restored = %q %v", got, err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("restored mode: %v %v, want 0644", fi, err)
	}
}

// Content identical to the original already at the path (a restore that already happened, by hand or an earlier
// run) is reported as restored, not as "something else is there now".
func TestOriginalsRestoreSeesItAlreadyThere(t *testing.T) {
	state, home := t.TempDir(), t.TempDir()
	path := filepath.Join(home, "CLAUDE.md")
	const body = "my instructions\n"
	o := keepFile(t, state, path, body)
	if err := os.Chmod(path, 0o600); err != nil { // other permissions don't matter
		t.Fatal(err)
	}
	res, err := o.Restore(nil)
	if err != nil || len(res) != 1 || !res[0].Done || !res[0].Already || res[0].Reason != "" {
		t.Fatalf("restore = %+v %v, want done, already", res, err)
	}
	if len(o.Items) != 0 {
		t.Fatalf("the record still holds it: %+v", o.Items)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != body {
		t.Fatalf("path = %q %v", got, err)
	}

	// Other content is still left alone.
	o = keepFile(t, state, path, body)
	writeFile(t, path, "something else\n")
	res, err = o.Restore(nil)
	if err != nil || len(res) != 1 || res[0].Done || res[0].Already || !strings.Contains(res[0].Reason, "something else is there now") {
		t.Fatalf("restore over other content = %+v %v", res, err)
	}
}
