// Package config loads and validates the server configuration from QUIVER_* environment variables
// (docs/10-self-hosting.md#configuration).
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// EnvPrefix starts every environment variable name.
const EnvPrefix = "QUIVER_"

// Environment variable names.
const (
	EnvDatabaseURL   = EnvPrefix + "DATABASE_URL"
	EnvPublicURL     = EnvPrefix + "PUBLIC_URL"
	EnvListen        = EnvPrefix + "LISTEN"
	EnvLogLevel      = EnvPrefix + "LOG_LEVEL"
	EnvLogFormat     = EnvPrefix + "LOG_FORMAT"
	EnvDev           = EnvPrefix + "DEV"
	EnvMasterKey     = EnvPrefix + "MASTER_KEY"
	EnvMasterKeyFile = EnvPrefix + "MASTER_KEY_FILE"
)

// Log formats.
const (
	LogFormatJSON = "json"
	LogFormatText = "text"
)

// Config is the validated server configuration.
type Config struct {
	DatabaseURL string
	// PublicURL is where users and machines reach the server, without a trailing slash.
	PublicURL *url.URL
	Listen    string
	LogLevel  slog.Level
	LogFormat string
	// Dev enables developer conveniences. Never set it in production.
	Dev bool
	// MasterKey wraps the per-user server-side auth keys (internal/authkeys), never vault secrets. It is set whenever Load succeeds with RequireMasterKey.
	MasterKey MasterKey
	// MasterKeyFile is the path in QUIVER_MASTER_KEY_FILE, when that is where the key came from.
	MasterKeyFile string
	// MasterKeyFileWorldReadable is true when MasterKeyFile is readable by other users (mode & 0o004).
	MasterKeyFileWorldReadable bool
	// Mail sends magic links.
	Mail Mail
	// TrustedProxies are the reverse proxies whose X-Forwarded-For is believed (QUIVER_TRUSTED_PROXIES).
	TrustedProxies []netip.Prefix
}

// Options change how Load reads the configuration.
type Options struct {
	// RequireMasterKey fails Load without a master key. `serve` needs it; `migrate` doesn't.
	RequireMasterKey bool
	// RequireMail fails Load without a way to send magic links: an OpenShip API key, or development mode (where
	// links go to the server log). `serve` needs it.
	RequireMail bool
	// LookupEnv reads a variable. Nil reads the process environment, and then Load also removes
	// QUIVER_MASTER_KEY and QUIVER_OPENSHIP_API_KEY from it, so child processes never inherit them.
	LookupEnv func(string) (string, bool)
	// ReadFile reads QUIVER_MASTER_KEY_FILE. Nil uses os.ReadFile.
	ReadFile func(string) ([]byte, error)
	// StatFile checks QUIVER_MASTER_KEY_FILE's permissions (to warn when it is world-readable). Nil uses os.Stat.
	StatFile func(string) (fs.FileInfo, error)
}

// Load reads and validates the configuration, reporting every problem at once.
func Load(opts Options) (*Config, error) {
	fromProcess := opts.LookupEnv == nil
	if fromProcess {
		opts.LookupEnv = os.LookupEnv
	}
	if opts.ReadFile == nil {
		opts.ReadFile = os.ReadFile
	}
	if opts.StatFile == nil {
		opts.StatFile = os.Stat
	}
	cfg, errs := parse(opts)
	if fromProcess {
		_ = os.Unsetenv(EnvMasterKey)
		_ = os.Unsetenv(EnvOpenShipAPIKey)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid configuration:\n%w", errors.Join(errs...))
	}
	return cfg, nil
}

func parse(opts Options) (*Config, []error) {
	get := func(name, fallback string) string {
		if v, ok := opts.LookupEnv(name); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return fallback
	}
	var errs []error
	cfg := &Config{
		DatabaseURL: get(EnvDatabaseURL, ""),
		Listen:      get(EnvListen, ":8080"),
		LogFormat:   get(EnvLogFormat, LogFormatJSON),
	}

	if cfg.DatabaseURL == "" {
		errs = append(errs, fmt.Errorf("%s: is required", EnvDatabaseURL))
	}

	publicURL, err := parsePublicURL(get(EnvPublicURL, ""))
	if err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", EnvPublicURL, err))
	}
	cfg.PublicURL = publicURL

	if cfg.LogLevel, err = ParseLogLevel(get(EnvLogLevel, "info")); err != nil {
		errs = append(errs, err)
	}
	if cfg.LogFormat != LogFormatJSON && cfg.LogFormat != LogFormatText {
		errs = append(errs, fmt.Errorf("%s: must be json or text", EnvLogFormat))
	}
	if dev := get(EnvDev, ""); dev != "" {
		if cfg.Dev, err = strconv.ParseBool(dev); err != nil {
			errs = append(errs, fmt.Errorf("%s: must be true or false (or 1 or 0)", EnvDev))
		}
	}

	key, err := loadMasterKey(opts, get(EnvMasterKey, ""), get(EnvMasterKeyFile, ""))
	if err != nil {
		errs = append(errs, err)
	}
	cfg.MasterKey = key.key
	cfg.MasterKeyFile = key.file
	cfg.MasterKeyFileWorldReadable = key.worldReadable

	mail, mailErrs := parseMail(get, cfg.Dev)
	cfg.Mail = mail
	errs = append(errs, mailErrs...)
	if opts.RequireMail {
		errs = append(errs, validateMailForServing(cfg)...)
	}
	if cfg.TrustedProxies, err = parseProxies(get(EnvTrustedProxies, "")); err != nil {
		errs = append(errs, err)
	}
	return cfg, errs
}

func parsePublicURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("is required, e.g. https://quiver.example.com")
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return nil, errors.New("must be an absolute http(s) URL")
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, errors.New("must be an absolute http(s) URL")
	case u.Host == "":
		return nil, errors.New("must have a host")
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return nil, errors.New("must not contain credentials, a query or a fragment")
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

type loadedMasterKey struct {
	key           MasterKey
	file          string
	worldReadable bool
}

// loadMasterKey reads the key from exactly one of QUIVER_MASTER_KEY and QUIVER_MASTER_KEY_FILE. Its errors name
// the variable, never the value.
func loadMasterKey(opts Options, value, file string) (loadedMasterKey, error) {
	const hint = " (generate one with `quiver-server admin gen-master-key`)"
	switch {
	case value != "" && file != "":
		return loadedMasterKey{}, fmt.Errorf("%s and %s: set only one of them", EnvMasterKey, EnvMasterKeyFile)
	case value != "":
		key, err := ParseMasterKey(value)
		if err != nil {
			return loadedMasterKey{}, fmt.Errorf("%s: %w%s", EnvMasterKey, err, hint)
		}
		return loadedMasterKey{key: key}, nil
	case file != "":
		b, err := opts.ReadFile(file)
		if err != nil {
			return loadedMasterKey{}, fmt.Errorf("%s: can't read %s", EnvMasterKeyFile, file)
		}
		key, err := ParseMasterKey(strings.TrimSpace(string(b)))
		clear(b)
		if err != nil {
			return loadedMasterKey{}, fmt.Errorf("%s: the file's content %w%s", EnvMasterKeyFile, err, hint)
		}
		loaded := loadedMasterKey{key: key, file: file}
		if info, err := opts.StatFile(file); err == nil && info.Mode()&0o004 != 0 {
			loaded.worldReadable = true
		}
		return loaded, nil
	case opts.RequireMasterKey:
		return loadedMasterKey{}, fmt.Errorf("%s or %s: one is required%s", EnvMasterKey, EnvMasterKeyFile, hint)
	default:
		return loadedMasterKey{}, nil
	}
}

// ParseLogLevel parses debug, info, warn or error.
func ParseLogLevel(s string) (slog.Level, error) {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("%s: must be debug, info, warn or error", EnvLogLevel)
}
