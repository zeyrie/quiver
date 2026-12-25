//go:build darwin && cgo

package keychain

import (
	"errors"
	"sort"

	gokeychain "github.com/keybase/go-keychain"
)

// MacOS stores items in the login keychain as generic passwords under service "quiver", accessible after first
// unlock on this device only and never synchronised to iCloud Keychain.
type MacOS struct{ service string }

// macOSAvailable reports whether this build can use the Security framework.
const (
	macOSAvailable   = true
	darwinWithoutCgo = false
)

func newMacOS() Store { return MacOS{service: Service} }

func newMacOSService(service string) Store { return MacOS{service: service} }

func (m MacOS) query(account string) gokeychain.Item {
	q := gokeychain.NewItem()
	q.SetSecClass(gokeychain.SecClassGenericPassword)
	q.SetService(m.service)
	q.SetAccount(account)
	return q
}

// Get implements Store.
func (m MacOS) Get(account string) ([]byte, error) {
	q := m.query(account)
	q.SetMatchLimit(gokeychain.MatchLimitOne)
	q.SetReturnData(true)
	res, err := gokeychain.QueryItem(q)
	if errors.Is(err, gokeychain.ErrorItemNotFound) || (err == nil && len(res) == 0) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, errors.New("reading the keychain failed (is it locked?)")
	}
	return res[0].Data, nil
}

// Set implements Store.
func (m MacOS) Set(account string, value []byte) error {
	if err := validAccount(account); err != nil {
		return err
	}
	item := m.query(account)
	item.SetLabel("quiver: " + account)
	item.SetData(value)
	item.SetAccessible(gokeychain.AccessibleAfterFirstUnlockThisDeviceOnly)
	item.SetSynchronizable(gokeychain.SynchronizableNo)
	err := gokeychain.AddItem(item)
	if errors.Is(err, gokeychain.ErrorDuplicateItem) {
		// Replace rather than update, so the item's attributes (accessibility, not synchronisable, label)
		// are always ours, even if something else created an item with this name.
		if derr := gokeychain.DeleteItem(m.query(account)); derr != nil && !errors.Is(derr, gokeychain.ErrorItemNotFound) {
			return errors.New("replacing the keychain item failed")
		}
		err = gokeychain.AddItem(item)
	}
	if err != nil {
		return errors.New("writing to the keychain failed (is it locked?)")
	}
	return nil
}

// Delete implements Store.
func (m MacOS) Delete(account string) error {
	err := gokeychain.DeleteItem(m.query(account))
	if err == nil || errors.Is(err, gokeychain.ErrorItemNotFound) {
		return nil
	}
	return errors.New("deleting from the keychain failed")
}

// List implements Store.
func (m MacOS) List() ([]string, error) {
	accounts, err := gokeychain.GetGenericPasswordAccounts(m.service)
	if errors.Is(err, gokeychain.ErrorItemNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("listing the keychain failed")
	}
	sort.Strings(accounts)
	return accounts, nil
}

// Kind implements Store.
func (MacOS) Kind() string { return "macos-keychain" }
