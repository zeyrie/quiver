// Package config reads and writes ~/.quiver/config.toml: the server URL, the machine ID and preferences.
// It never holds tokens or keys; those live in the Keychain.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/BurntSushi/toml"

	"github.com/zeyrie/quiver/internal/client/fsx"
)

// Config is config.toml.
type Config struct {
	ServerURL string `toml:"server_url"`
	MachineID string `toml:"machine_id,omitempty"`
	Label     string `toml:"label,omitempty"`
	Profile   string `toml:"profile,omitempty"` // profile requested at enrollment; the server decides
	// Account is the username of the account the machine was enrolled into, AccountName its display name.
	Account     string `toml:"account,omitempty"`
	AccountName string `toml:"account_name,omitempty"`
}

// Enrolled reports whether the machine has finished enrollment.
func (c Config) Enrolled() bool { return c.ServerURL != "" && c.MachineID != "" }

// ErrNotFound is returned by Load when there's no config file.
var ErrNotFound = errors.New("not enrolled: no config.toml")

// Load reads path.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- quiver's own config path
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, ErrNotFound
	}
	if err != nil {
		return Config{}, err
	}
	var c Config
	if _, err := toml.Decode(string(data), &c); err != nil {
		return Config{}, fmt.Errorf("reading %s: %w", path, err)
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
