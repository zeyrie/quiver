package keychain

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func exercise(t *testing.T, s Store) {
	t.Helper()
	if _, err := s.Get("machine-token"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get on empty store: %v, want ErrNotFound", err)
	}
	if err := s.Set("machine-token", []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("machine-token", []byte("v2")); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(SecretAccount("api-key"), []byte("s")); err != nil {
		t.Fatal(err)
	}
	v, err := s.Get("machine-token")
	if err != nil || string(v) != "v2" {
		t.Fatalf("Get = %q, %v", v, err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(list, ",") != "machine-token,secret/api-key" {
		t.Fatalf("List = %v", list)
	}
	if err := s.Set("../escape", []byte("x")); err == nil {
		t.Fatal("Set accepted a path-like account")
	}
	if err := Wipe(s); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.List(); len(list) != 0 {
		t.Fatalf("after Wipe: %v", list)
	}
	if err := s.Delete("missing"); err != nil {
		t.Fatalf("Delete missing: %v", err)
	}
}

func TestMemory(t *testing.T) { exercise(t, NewMemory()) }

func TestFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keyring")
	s := NewFile(dir)
	exercise(t, s)
	if err := s.Set("machine-key", []byte("k")); err != nil {
		t.Fatal(err)
	}
	di, err := os.Stat(dir)
	if err != nil || di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %v, %v", di.Mode().Perm(), err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		fi, _ := e.Info()
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v, want 600", e.Name(), fi.Mode().Perm())
		}
	}
}

// TestMacOSKeychain writes to the real login keychain, so it only runs when asked explicitly.
func TestMacOSKeychain(t *testing.T) {
	if os.Getenv("QUIVER_TEST_REAL_KEYCHAIN") != "1" || !macOSAvailable {
		t.Skip("set QUIVER_TEST_REAL_KEYCHAIN=1 on macOS to test the real keychain (it uses service \"quiver-test\", never \"quiver\")")
	}
	exercise(t, newMacOSService("quiver-test"))
}

func TestDefaultFor(t *testing.T) {
	dir := t.TempDir()
	if s, err := defaultFor("file", dir, true, false); err != nil || s.Kind() != "file" {
		t.Fatalf("explicit file: %v %v", s, err)
	}
	if _, err := defaultFor("", dir, false, true); !errors.Is(err, ErrNoMacOSKeychain) {
		t.Fatalf("darwin without cgo: %v, want ErrNoMacOSKeychain", err)
	}
	if s, err := defaultFor("file", dir, false, true); err != nil || s.Kind() != "file" {
		t.Fatalf("darwin without cgo, explicit file: %v", err)
	}
	if s, err := defaultFor("", dir, false, false); err != nil || s.Kind() != "file" {
		t.Fatalf("linux: %v", err)
	}
	if _, err := defaultFor("bogus", dir, true, false); err == nil {
		t.Fatal("accepted an unknown QUIVER_KEYCHAIN")
	}
}
