// Package keychain stores quiver's machine key, tokens and secrets in the OS keychain under service "quiver".
//
// macOS (with cgo): the login keychain through the Security framework, accessible after first unlock, this device
// only, never synchronised to iCloud. Elsewhere (phase 1 is macOS first): files with 600 permissions in a 700
// directory in quiver's state directory (paths.Keyring). Tests use Memory and must never touch the real keychain.
package keychain

import (
	"errors"
	"sort"
	"strings"
	"sync"
)

// Service is the keychain service name for every quiver item.
const Service = "quiver"

// Accounts quiver uses (docs/05-cli-and-sync.md, "Files on the machine"). There's no gateway token: the MCP
// gateway was removed from the design (ADR-015).
const (
	AccountMachineKey   = "machine-key"   // X25519 private key (raw 32 bytes)
	AccountMachineToken = "machine-token" // qv_dev_… API token
	SecretPrefix        = "secret/"       // secret/<name>: secret values
)

// ErrNotFound is returned by Get when the item doesn't exist.
var ErrNotFound = errors.New("keychain item not found")

// Store is the keychain. Values are secret: implementations never log them or put them in errors.
type Store interface {
	Get(account string) ([]byte, error)
	Set(account string, value []byte) error
	Delete(account string) error // deleting a missing item isn't an error
	List() ([]string, error)     // accounts under the quiver service
	Kind() string                // "macos-keychain", "file" or "memory", for status output
}

// SecretAccount is the account for a secret's value.
func SecretAccount(name string) string { return SecretPrefix + name }

// Wipe deletes every quiver item: the machine key, the machine token and all secrets.
func Wipe(s Store) error {
	accounts, err := s.List()
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, a := range append([]string{AccountMachineKey, AccountMachineToken}, accounts...) {
		if seen[a] {
			continue
		}
		seen[a] = true
		if err := s.Delete(a); err != nil {
			return err
		}
	}
	return nil
}

// Memory is an in-memory Store for tests.
type Memory struct {
	mu    sync.Mutex
	items map[string][]byte
}

// NewMemory returns an empty Memory store.
func NewMemory() *Memory { return &Memory{items: map[string][]byte{}} }

// Get implements Store.
func (m *Memory) Get(account string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.items[account]
	if !ok {
		return nil, ErrNotFound
	}
	return append([]byte(nil), v...), nil
}

// Set implements Store.
func (m *Memory) Set(account string, value []byte) error {
	if err := validAccount(account); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items[account] = append([]byte(nil), value...)
	return nil
}

// Delete implements Store.
func (m *Memory) Delete(account string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, account)
	return nil
}

// List implements Store.
func (m *Memory) List() ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.items))
	for k := range m.items {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}

// Kind implements Store.
func (m *Memory) Kind() string { return "memory" }

func validAccount(account string) error {
	if account == "" || strings.Contains(account, "..") || strings.HasPrefix(account, "/") ||
		strings.ContainsAny(account, "\\\x00") {
		return errors.New("invalid keychain account name")
	}
	return nil
}
