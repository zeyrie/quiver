package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := Load(path); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing file: %v", err)
	}
	c := Config{ServerURL: "https://quiver.example", MachineID: "m1", Label: "laptop", Profile: "work"}
	if err := Save(path, c); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil || got != c || !got.Enrolled() {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if (Config{ServerURL: "https://x"}).Enrolled() {
		t.Fatal("enrolled without a machine ID")
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `server_url = "https://quiver.example"`) {
		t.Fatalf("file: %s", b)
	}
	if err := os.WriteFile(path, []byte("server_url = [broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("accepted a broken file")
	}
}
