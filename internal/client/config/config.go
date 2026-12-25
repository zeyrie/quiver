// Package config reads and writes config.toml (~/.config/quiver/config.toml): the server URL, the machine ID and
// preferences. It never holds tokens or keys; those live in the Keychain.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"

	"github.com/BurntSushi/toml"

	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/tomlguard"
)

// Config is config.toml.
type Config struct {
	ServerURL string `toml:"server_url"`
	MachineID string `toml:"machine_id,omitempty"`
	Label     string `toml:"label,omitempty"`
	Profile   string `toml:"profile,omitempty"` // profile requested at enrollment; the server decides
	// Account is the username of the account the machine was enrolled into, AccountName its display name.
	Account     string  `toml:"account,omitempty"`
	AccountName string  `toml:"account_name,omitempty"`
	Targets     Targets `toml:"targets,omitempty"`
}

// Targets is the [targets] table: an override for which agent targets run on this machine (docs/05).
// Without an override, a target runs when the profile lists it and the tool is installed here.
type Targets struct {
	// Enable runs these targets even when they aren't detected as installed on this machine. They still have
	// to be in the profile's targets (agents also runs when OpenCode or Codex does; see targets.Resolve).
	// Names: opencode, claude-code, codex, agents.
	Enable []string `toml:"enable,omitempty"`
	// Disable never runs these targets on this machine, even when installed and in the profile.
	Disable []string `toml:"disable,omitempty"`
}

// Enrolled reports whether the machine has finished enrollment.
func (c Config) Enrolled() bool { return c.ServerURL != "" && c.MachineID != "" }

// ErrNotFound is returned by Load when there's no config file.
var ErrNotFound = errors.New("not enrolled: no config.toml")

// maxConfigSize caps config.toml at 1 MiB. Quiver writes the file itself and it's a few hundred bytes; a
// bigger cap only lets a hostile file cost more (16 MiB of keys with 99 dots each takes the parser ~30 s).
const maxConfigSize = 1 << 20

// Load reads path through fsx.ReadRegular: a FIFO or device where config.toml should be is refused without
// reading, and anything over 1 MiB is refused too. A file that is both too large and too deeply nested in its
// first MiB is reported as too deeply nested (the more specific reason); neither error quotes the file.
func Load(path string) (Config, error) {
	data, err := fsx.ReadRegular(path, maxConfigSize)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Config{}, ErrNotFound
	case errors.Is(err, fsx.ErrNotRegular):
		return Config{}, fmt.Errorf("reading %s: isn't a regular file", path)
	case errors.Is(err, fsx.ErrTooLarge):
		if tomlguard.TooDeep(data) { // the first maxConfigSize bytes
			return Config{}, fmt.Errorf("reading %s: isn't valid TOML (too deeply nested)", path)
		}
		return Config{}, fmt.Errorf("reading %s: is too large", path)
	case err != nil:
		return Config{}, fmt.Errorf("reading %s: %w", path, err)
	}
	if tomlguard.TooDeep(data) {
		return Config{}, fmt.Errorf("reading %s: isn't valid TOML (too deeply nested)", path)
	}
	var c Config
	if _, err := toml.Decode(string(data), &c); err != nil {
		// config.toml is user-editable (dotfiles), so its parser error text (which can quote the offending
		// line, a secret pasted in the wrong place say) never reaches an error message: position only.
		var pe toml.ParseError
		if errors.As(err, &pe) && pe.Position.Line > 0 {
			return Config{}, fmt.Errorf("reading %s: isn't valid TOML (line %d)", path, pe.Position.Line)
		}
		return Config{}, fmt.Errorf("reading %s: isn't valid TOML", path)
	}
	return c, nil
}

// Save writes path atomically.
func Save(path string, c Config) error {
	var buf bytes.Buffer
	buf.WriteString("# Written by quiver. Tokens and keys are in the Keychain, never here.\n")
	if err := toml.NewEncoder(&buf).Encode(c); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, buf.Bytes(), 0o644, true)
}
