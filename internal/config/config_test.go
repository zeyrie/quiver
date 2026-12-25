package config

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeKey is a generated, obviously fake test key: 32 bytes of 0x42.
var fakeKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, MasterKeySize))

func lookup(env map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	}
}

func valid() map[string]string {
	return map[string]string{
		EnvDatabaseURL: "postgres://quiver@localhost/quiver",
		EnvPublicURL:   "https://quiver.example.com/",
		EnvMasterKey:   fakeKey,
	}
}

func with(changes map[string]string) map[string]string {
	env := valid()
	for k, v := range changes {
		if v == "<unset>" {
			delete(env, k)
			continue
		}
		env[k] = v
	}
	return env
}

func noFiles(string) ([]byte, error) { return nil, fs.ErrNotExist }

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(Options{RequireMasterKey: true, LookupEnv: lookup(valid()), ReadFile: noFiles})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":8080" || cfg.LogLevel != slog.LevelInfo || cfg.LogFormat != "json" || cfg.Dev {
		t.Errorf("defaults = %q %v %q %v", cfg.Listen, cfg.LogLevel, cfg.LogFormat, cfg.Dev)
	}
	if got := cfg.PublicURL.String(); got != "https://quiver.example.com" {
		t.Errorf("public URL = %q, want it without the trailing slash", got)
	}
	if !bytes.Equal(cfg.MasterKey.Bytes(), bytes.Repeat([]byte{0x42}, MasterKeySize)) {
		t.Error("master key bytes differ")
	}
}

func TestLoadValues(t *testing.T) {
	cfg, err := Load(Options{LookupEnv: lookup(with(map[string]string{
		EnvListen: "127.0.0.1:9000", EnvLogLevel: "DEBUG", EnvLogFormat: "text", EnvDev: "1",
	})), ReadFile: noFiles})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:9000" || cfg.LogLevel != slog.LevelDebug || cfg.LogFormat != "text" || !cfg.Dev {
		t.Errorf("got %q %v %q %v", cfg.Listen, cfg.LogLevel, cfg.LogFormat, cfg.Dev)
	}
}

func TestLoadErrors(t *testing.T) {
	short := base64.StdEncoding.EncodeToString([]byte("too short"))
	tests := []struct {
		name       string
		env        map[string]string
		requireKey bool
		want       string
	}{
		{"database URL missing", with(map[string]string{EnvDatabaseURL: "<unset>"}), true, "QUIVER_DATABASE_URL: is required"},
		{"public URL missing", with(map[string]string{EnvPublicURL: "<unset>"}), true, "QUIVER_PUBLIC_URL: is required"},
		{"public URL relative", with(map[string]string{EnvPublicURL: "/quiver"}), true, "QUIVER_PUBLIC_URL: must be an absolute http(s) URL"},
		{"public URL other scheme", with(map[string]string{EnvPublicURL: "ftp://quiver.example.com"}), true, "QUIVER_PUBLIC_URL: must be an absolute http(s) URL"},
		{"public URL without host", with(map[string]string{EnvPublicURL: "https://"}), true, "QUIVER_PUBLIC_URL: must have a host"},
		{"public URL with query", with(map[string]string{EnvPublicURL: "https://q.example.com/?a=b"}), true, "QUIVER_PUBLIC_URL: must not contain"},
		{"log level", with(map[string]string{EnvLogLevel: "verbose"}), true, "QUIVER_LOG_LEVEL: must be debug, info, warn or error"},
		{"log format", with(map[string]string{EnvLogFormat: "xml"}), true, "QUIVER_LOG_FORMAT: must be json or text"},
		{"dev", with(map[string]string{EnvDev: "maybe"}), true, "QUIVER_DEV: must be true or false"},
		{"master key missing", with(map[string]string{EnvMasterKey: "<unset>"}), true, "QUIVER_MASTER_KEY or QUIVER_MASTER_KEY_FILE: one is required"},
		{"master key not base64", with(map[string]string{EnvMasterKey: "not base64!"}), false, "QUIVER_MASTER_KEY: must be base64"},
		{"master key too short", with(map[string]string{EnvMasterKey: short}), false, "QUIVER_MASTER_KEY: must decode to exactly 32 bytes, not 9"},
		{"master key twice", with(map[string]string{EnvMasterKeyFile: "/run/secrets/key"}), false, "set only one of them"},
		{"master key file missing", with(map[string]string{EnvMasterKey: "<unset>", EnvMasterKeyFile: "/nope"}), false, "QUIVER_MASTER_KEY_FILE: can't read /nope"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(Options{RequireMasterKey: tt.requireKey, LookupEnv: lookup(tt.env), ReadFile: noFiles})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestLoadReportsEveryProblem(t *testing.T) {
	_, err := Load(Options{RequireMasterKey: true, LookupEnv: lookup(map[string]string{}), ReadFile: noFiles})
	for _, name := range []string{EnvDatabaseURL, EnvPublicURL, EnvMasterKey} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("error = %v, want it to mention %s", err, name)
		}
	}
}

func TestMasterKeyIsOptionalWithoutRequire(t *testing.T) {
	cfg, err := Load(Options{LookupEnv: lookup(with(map[string]string{EnvMasterKey: "<unset>"})), ReadFile: noFiles})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MasterKey.IsSet() {
		t.Error("master key set without a value")
	}
}

// The master key and OpenShip API key are removed from the process environment, so child processes never
// inherit them.
func TestLoadRemovesSecretsFromProcessEnv(t *testing.T) {
	t.Setenv(EnvDatabaseURL, "postgres://quiver@localhost/quiver")
	t.Setenv(EnvPublicURL, "https://quiver.example.com")
	t.Setenv(EnvMasterKey, fakeKey)
	t.Setenv(EnvOpenShipAPIKey, "os_fake_0123456789abcdef")
	t.Setenv(EnvMailFrom, "noreply@example.com")
	if _, err := Load(Options{RequireMasterKey: true, RequireMail: true, ReadFile: noFiles}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{EnvMasterKey, EnvOpenShipAPIKey} {
		if _, ok := os.LookupEnv(name); ok {
			t.Errorf("%s is still in the process environment", name)
		}
	}
}

func TestMasterKeyFromFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(path, []byte(fakeKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(Options{RequireMasterKey: true, LookupEnv: lookup(with(map[string]string{
		EnvMasterKey: "<unset>", EnvMasterKeyFile: path,
	}))})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.MasterKey.IsSet() {
		t.Error("master key not read from the file")
	}
	if cfg.MasterKeyFile != path || cfg.MasterKeyFileWorldReadable {
		t.Errorf("file = %q worldReadable = %v", cfg.MasterKeyFile, cfg.MasterKeyFileWorldReadable)
	}
}

func TestMasterKeyFileWorldReadable(t *testing.T) {
	for _, tt := range []struct {
		name string
		mode os.FileMode
		want bool
	}{
		{"private", 0o600, false},
		{"world readable", 0o644, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "master.key")
			if err := os.WriteFile(path, []byte(fakeKey), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, tt.mode); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(Options{RequireMasterKey: true, LookupEnv: lookup(with(map[string]string{
				EnvMasterKey: "<unset>", EnvMasterKeyFile: path,
			}))})
			if err != nil {
				t.Fatal(err)
			}
			if cfg.MasterKeyFileWorldReadable != tt.want {
				t.Errorf("worldReadable = %v, want %v", cfg.MasterKeyFileWorldReadable, tt.want)
			}
		})
	}
}

// The key, or anything that can be decoded from it, never shows up in errors, formatting or logs.
func TestMasterKeyNeverLeaks(t *testing.T) {
	// Almost a key: valid base64 of 31 bytes, or 32 bytes with a stray character, so parsing fails.
	nearKeys := []string{
		base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 31)),
		fakeKey + "!",
		fakeKey + fakeKey,
	}
	for _, near := range nearKeys {
		_, err := Load(Options{LookupEnv: lookup(with(map[string]string{EnvMasterKey: near})), ReadFile: noFiles})
		assertNoKey(t, "error", fmt.Sprint(err), near)

		path := filepath.Join(t.TempDir(), "key")
		if err := os.WriteFile(path, []byte(near), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = Load(Options{LookupEnv: lookup(with(map[string]string{EnvMasterKey: "<unset>", EnvMasterKeyFile: path}))})
		assertNoKey(t, "file error", fmt.Sprint(err), near)
	}

	cfg, err := Load(Options{RequireMasterKey: true, LookupEnv: lookup(valid()), ReadFile: noFiles})
	if err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%x", "%X", "%q", "%d"} {
		assertNoKey(t, "format "+format+" of config", fmt.Sprintf(format, cfg), fakeKey)
		assertNoKey(t, "format "+format+" of key", fmt.Sprintf(format, cfg.MasterKey), fakeKey)
	}
	asJSON, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	assertNoKey(t, "JSON", string(asJSON), fakeKey)

	for _, format := range []string{"json", "text"} {
		var logs bytes.Buffer
		var h slog.Handler = slog.NewJSONHandler(&logs, nil)
		if format == "text" {
			h = slog.NewTextHandler(&logs, nil)
		}
		slog.New(h).Info("config", "key", cfg.MasterKey, "config", cfg, "any", any(cfg.MasterKey))
		assertNoKey(t, format+" log", logs.String(), fakeKey)
		if !strings.Contains(logs.String(), redacted) {
			t.Errorf("%s log doesn't say the key is redacted: %s", format, logs.String())
		}
	}
}

func assertNoKey(t *testing.T, what, output, key string) {
	t.Helper()
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimSuffix(key, "!"))
	hexKey := fmt.Sprintf("%x", raw)
	switch {
	case strings.Contains(output, key), len(key) > 8 && strings.Contains(output, key[:16]):
		t.Errorf("%s contains the key: %s", what, output)
	case len(raw) > 0 && strings.Contains(strings.ToLower(output), hexKey[:16]):
		t.Errorf("%s contains the key in hex: %s", what, output)
	case len(raw) > 0 && strings.Contains(output, string(raw[:8])):
		t.Errorf("%s contains the raw key bytes: %s", what, output)
	}
}

func TestGenerateMasterKey(t *testing.T) {
	encoded, err := NewMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseMasterKey(encoded); err != nil {
		t.Errorf("generated key doesn't parse: %v", err)
	}
	if _, err := GenerateMasterKey(bytes.NewReader(nil)); err == nil {
		t.Error("want an error when randomness runs out")
	}
}

func TestMail(t *testing.T) {
	const fakeAPIKey = "os_fake_0123456789abcdef"
	load := func(env map[string]string, requireMail bool) (*Config, error) {
		return Load(Options{RequireMasterKey: true, RequireMail: requireMail, LookupEnv: lookup(env), ReadFile: noFiles})
	}

	cfg, err := load(with(map[string]string{EnvOpenShipAPIKey: fakeAPIKey, EnvMailFrom: "noreply@example.com"}), true)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Mail.SendsEmail() || cfg.Mail.OpenShipAPIKey.Reveal() != fakeAPIKey || cfg.Mail.FromName != "Quiver" ||
		cfg.Mail.OpenShipBaseURL != DefaultOpenShipBaseURL {
		t.Errorf("mail = %+v", cfg.Mail)
	}
	// The API key never prints.
	var logs bytes.Buffer
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("cfg", "mail", cfg.Mail)
	j, _ := json.Marshal(cfg.Mail)
	for _, s := range []string{fmt.Sprintf("%v %+v %#v %s", cfg.Mail, cfg.Mail, cfg.Mail, cfg.Mail.OpenShipAPIKey), string(j), logs.String()} {
		if strings.Contains(s, fakeAPIKey) {
			t.Errorf("API key printed: %s", s)
		}
	}

	tests := map[string]struct {
		env         map[string]string
		requireMail bool
		wantErr     string
	}{
		"serving without mail outside dev": {with(nil), true, EnvOpenShipAPIKey},
		"serving without mail in dev":      {with(map[string]string{EnvDev: "1"}), true, ""},
		"dev log driver needs info logs":   {with(map[string]string{EnvDev: "1", EnvLogLevel: "warn"}), true, EnvLogLevel},
		"migrate needs no mail":            {with(nil), false, ""},
		"api key without a sender":         {with(map[string]string{EnvOpenShipAPIKey: fakeAPIKey}), true, EnvMailFrom},
		"sender with a display name":       {with(map[string]string{EnvMailFrom: "Quiver <noreply@example.com>"}), false, EnvMailFrom},
		"sender name with a line break":    {with(map[string]string{EnvMailFromName: "Qui\nver"}), false, EnvMailFromName},
		"bad OpenShip URL":                 {with(map[string]string{EnvOpenShipBaseURL: "ftp://x"}), false, EnvOpenShipBaseURL},
		"plain http OpenShip outside dev":  {with(map[string]string{EnvOpenShipBaseURL: "http://openship.example.com"}), false, EnvOpenShipBaseURL},
		"plain http OpenShip in dev":       {with(map[string]string{EnvDev: "1", EnvOpenShipBaseURL: "http://127.0.0.1:9000"}), false, ""},
		"bad trusted proxy":                {with(map[string]string{EnvTrustedProxies: "10.0.0.0/8, nope"}), false, EnvTrustedProxies},
		"trusted proxies":                  {with(map[string]string{EnvTrustedProxies: "10.0.0.0/8, 192.0.2.1"}), false, ""},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := load(tt.env, tt.requireMail)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Errorf("unexpected error: %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Errorf("err = %v, want one about %s", err, tt.wantErr)
			case err != nil && strings.Contains(err.Error(), fakeAPIKey):
				t.Errorf("error repeats the API key: %v", err)
			}
		})
	}
	cfg, _ = load(with(map[string]string{EnvTrustedProxies: "10.0.0.0/8, 192.0.2.1"}), false)
	if len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[1].String() != "192.0.2.1/32" {
		t.Errorf("proxies = %v", cfg.TrustedProxies)
	}
}
