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

// TestLoadErrorIsPositionOnly: a syntax error in config.toml (user-editable, dotfiles) names the line only,
// never BurntSushi's error text, which can quote the offending text.
func TestLoadErrorIsPositionOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	const secret = "sk-proj-QWxhZGVFQmpZb0z0R2dtcU1kczlC"
	content := "server_url = \"https://quiver.example\"\n" + `server_url = "x" junk ` + secret + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil {
		t.Fatal("accepted a broken config.toml")
	}
	if !strings.Contains(err.Error(), "reading "+path+": isn't valid TOML (line 2)") {
		t.Errorf("error = %q, want the fixed message with line 2", err.Error())
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "QWxhZGVF") || strings.Contains(err.Error(), "cU1kczlC") {
		t.Errorf("the error holds the value: %q", err.Error())
	}
	// Without a line (no position), the message is still fixed.
	if err := os.WriteFile(path, []byte("= broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Load(path)
	if err == nil || !strings.HasPrefix(err.Error(), "reading "+path+": isn't valid TOML") || strings.Contains(err.Error(), "broken") {
		t.Errorf("error = %v", err)
	}
}

// TestLoadTooDeep: a config.toml with a million nested brackets is refused before the decoder recurses.
func TestLoadTooDeep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	for _, doc := range []string{strings.Repeat("[", 1_000_000), "a = " + strings.Repeat("{b = ", 100_000) + "1"} {
		if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if err == nil || !strings.Contains(err.Error(), "isn't valid TOML (too deeply nested)") {
			t.Errorf("Load(deep) = %v, want the too-deeply-nested error", err)
		}
	}
}
