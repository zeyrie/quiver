package config

import (
	"fmt"
	"io"
	"log/slog"
	netmail "net/mail"
	"net/netip"
	"net/url"
	"strings"
	"unicode"
)

// Mail and proxy environment variables.
const (
	EnvOpenShipAPIKey  = EnvPrefix + "OPENSHIP_API_KEY"
	EnvOpenShipBaseURL = EnvPrefix + "OPENSHIP_BASE_URL"
	EnvMailFrom        = EnvPrefix + "MAIL_FROM"
	EnvMailFromName    = EnvPrefix + "MAIL_FROM_NAME"
	EnvTrustedProxies  = EnvPrefix + "TRUSTED_PROXIES"
)

// DefaultOpenShipBaseURL is the OpenShip API used unless QUIVER_OPENSHIP_BASE_URL says otherwise.
const DefaultOpenShipBaseURL = "https://api.openship.io"

// Mail says how magic-link emails are sent: through OpenShip when an API key is set, or else to the server log,
// which only development allows (ADR-007: no SMTP).
type Mail struct {
	OpenShipAPIKey  Secret
	OpenShipBaseURL string
	// From is the bare sender address, e.g. noreply@example.com. Required with an API key.
	From     string
	FromName string
}

// SendsEmail reports whether emails are sent, as opposed to written to the server log.
func (m Mail) SendsEmail() bool { return m.OpenShipAPIKey.IsSet() }

func parseMail(get func(name, fallback string) string, dev bool) (Mail, []error) {
	m := Mail{
		OpenShipAPIKey:  NewSecret(get(EnvOpenShipAPIKey, "")),
		OpenShipBaseURL: get(EnvOpenShipBaseURL, DefaultOpenShipBaseURL),
		From:            get(EnvMailFrom, ""),
		FromName:        get(EnvMailFromName, "Quiver"),
	}
	var errs []error
	if m.From != "" && !isBareAddress(m.From) {
		errs = append(errs, fmt.Errorf("%s: must be a bare email address such as noreply@example.com", EnvMailFrom))
	}
	if strings.ContainsFunc(m.FromName, unicode.IsControl) {
		errs = append(errs, fmt.Errorf("%s: must not contain line breaks or control characters", EnvMailFromName))
	}
	// The API key and every link go to this URL: plain http only for a local test server in development.
	u, err := url.Parse(m.OpenShipBaseURL)
	switch {
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "":
		errs = append(errs, fmt.Errorf("%s: must be an https URL", EnvOpenShipBaseURL))
	case u.Scheme == "http" && !dev:
		errs = append(errs, fmt.Errorf("%s: must be https (http only with %s=1)", EnvOpenShipBaseURL, EnvDev))
	}
	if m.SendsEmail() && m.From == "" {
		errs = append(errs, fmt.Errorf("%s: is required with %s", EnvMailFrom, EnvOpenShipAPIKey))
	}
	return m, errs
}

// validateMailForServing refuses to serve without a way to send magic links, except in development, where they
// go to the server log at info level.
func validateMailForServing(cfg *Config) []error {
	if cfg.Mail.SendsEmail() {
		return nil
	}
	if !cfg.Dev {
		return []error{fmt.Errorf("%s: is required outside development (%s=1): without it, sign-in links would "+
			"only be written to the server log", EnvOpenShipAPIKey, EnvDev)}
	}
	if cfg.LogLevel > slog.LevelInfo {
		return []error{fmt.Errorf("%s: must be info or debug while magic links are written to the log "+
			"(no %s)", EnvLogLevel, EnvOpenShipAPIKey)}
	}
	return nil
}

// isBareAddress reports whether s is an email address without a display name.
func isBareAddress(s string) bool {
	parsed, err := netmail.ParseAddress(s)
	return err == nil && parsed.Address == s
}

// parseProxies reads a comma-separated list of networks such as "10.0.0.0/8, 192.0.2.1". A bare address is a
// network of its own.
func parseProxies(list string) ([]netip.Prefix, error) {
	var networks []netip.Prefix
	for item := range strings.SplitSeq(list, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		network, err := parseNetwork(item)
		if err != nil {
			return nil, fmt.Errorf("%s: %q isn't an IP address or a network such as 10.0.0.0/8", EnvTrustedProxies, item)
		}
		networks = append(networks, network)
	}
	return networks, nil
}

func parseNetwork(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		return p.Masked(), err
	}
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	ip = ip.Unmap()
	return ip.Prefix(ip.BitLen())
}

// Secret is a configuration value that must never be printed, such as an API key. Every way of printing it shows
// "[redacted]"; only Reveal returns the value.
type Secret struct {
	value *string
}

// NewSecret wraps s; an empty s is an unset Secret.
func NewSecret(s string) Secret {
	if s == "" {
		return Secret{}
	}
	return Secret{value: &s}
}

// IsSet reports whether the secret holds a value.
func (s Secret) IsSet() bool { return s.value != nil }

// Reveal returns the value, or "" if it isn't set.
func (s Secret) Reveal() string {
	if s.value == nil {
		return ""
	}
	return *s.value
}

// String implements fmt.Stringer.
func (Secret) String() string { return redacted }

// GoString implements fmt.GoStringer (%#v).
func (Secret) GoString() string { return redacted }

// Format implements fmt.Formatter, so no verb prints the value.
func (Secret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted) }

// MarshalJSON implements json.Marshaler.
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

// MarshalText implements encoding.TextMarshaler.
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// LogValue implements slog.LogValuer.
func (Secret) LogValue() slog.Value { return slog.StringValue(redacted) }
