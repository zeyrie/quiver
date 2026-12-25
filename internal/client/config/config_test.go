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
	if err != nil || got.ServerURL != c.ServerURL || got.MachineID != c.MachineID || got.Label != c.Label || got.Profile != c.Profile || !got.Enrolled() {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if (Config{ServerURL: "https://x"}).Enrolled() {
		t.Fatal("enrolled without a machine ID")
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `server_url = "https://quiver.example"`) {
		t.Fatalf("file: %s", b)
	}
	// The [targets] override round-trips too.
	c.Targets = Targets{Enable: []string{"codex"}, Disable: []string{"opencode"}}
	if err := Save(path, c); err != nil {
		t.Fatal(err)
	}
	got, err = Load(path)
	if err != nil || len(got.Targets.Enable) != 1 || got.Targets.Enable[0] != "codex" || len(got.Targets.Disable) != 1 || got.Targets.Disable[0] != "opencode" {
		t.Fatalf("targets round trip: %+v %v", got.Targets, err)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "[targets]") {
		t.Fatalf("targets table missing: %s", b)
	}
	if err := os.WriteFile(path, []byte("server_url = [broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("accepted a broken file")
	}
}
