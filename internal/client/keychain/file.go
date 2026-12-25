package keychain

import (
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/zeyrie/quiver/internal/client/fsx"
)

// File is the fallback Store for machines without a usable keychain: one file per account (600) in a
// directory with 700 permissions. Account names are hex-encoded into file names, so "secret/x" can't escape.
//
// Phase 1 keeps values in plain files protected only by permissions. docs/08 asks for a key derived from the
// machine key on headless Linux; that arrives with Linux support.
type File struct {
	Dir string
}

// NewFile returns a File store in dir.
func NewFile(dir string) *File { return &File{Dir: dir} }

func (f *File) path(account string) string {
	return filepath.Join(f.Dir, hex.EncodeToString([]byte(account)))
}

func (f *File) ensure() error {
	if err := fsx.MkdirAll(f.Dir, 0o700); err != nil {
		return err
	}
	return fsx.Chmod(f.Dir, 0o700)
}

// Get implements Store.
func (f *File) Get(account string) ([]byte, error) {
	if err := validAccount(account); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(f.path(account))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, errors.New("reading keychain file failed")
	}
	return data, nil
}

// Set implements Store.
func (f *File) Set(account string, value []byte) error {
	if err := validAccount(account); err != nil {
		return err
	}
	if err := f.ensure(); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(f.path(account), value, 0o600, true)
}

// Delete implements Store.
func (f *File) Delete(account string) error {
	if err := validAccount(account); err != nil {
		return err
	}
	err := fsx.Remove(f.path(account))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// List implements Store.
func (f *File) List() ([]string, error) {
	entries, err := os.ReadDir(f.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		b, err := hex.DecodeString(e.Name())
		if err != nil || e.IsDir() {
			continue
		}
		out = append(out, string(b))
	}
	sort.Strings(out)
	return out, nil
}

// Kind implements Store.
func (f *File) Kind() string { return "file" }
