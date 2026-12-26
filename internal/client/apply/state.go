package apply

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/zeyrie/quiver/internal/client/fsx"
)

// StateVersion is the state.json format version.
const StateVersion = 1

// State is state.json in quiver's state directory (~/.local/state/quiver): everything quiver wrote, so it can
// detect drift, remove cleanly and re-run safely.
type State struct {
	Version         int         `json:"version"`
	AppliedRevision int64       `json:"applied_revision"`
	LastSync        time.Time   `json:"last_sync,omitzero"`
	Syncs           int         `json:"syncs"`
	AdoptAllowed    bool        `json:"adopt_allowed,omitempty"` // set by `quiver import`: the next sync may adopt
	Items           []StateItem `json:"items"`
}

// StateItem is one thing quiver wrote.
type StateItem struct {
	Target  string      `json:"target"`
	Kind    Kind        `json:"kind"`
	Path    string      `json:"path"`
	KeyPath string      `json:"key_path,omitempty"` // config edits: the key; managed blocks: the begin marker
	End     string      `json:"end,omitempty"`      // managed blocks: the end marker
	Editor  string      `json:"editor,omitempty"`   // config edits: the editor name
	Hash    string      `json:"hash"`               // hash of what quiver wrote (see Engine.desiredHash)
	Mode    fs.FileMode `json:"mode,omitempty"`
	Created bool        `json:"created_file,omitempty"` // blocks and config edits: quiver created the file
	// Entries: config edits of an array shared with the user (Item.Entries): the exact entries quiver added.
	// State written before QVR-32 lacks it; the target's current entries are still recognised then.
	Entries  []string  `json:"entries,omitempty"`
	Revision int64     `json:"revision"`
	Applied  time.Time `json:"applied_at"`
}

func (s StateItem) key() string { return itemKey(s.Kind, s.Path, s.KeyPath) }

// LoadState reads path; a missing file is an empty state.
func LoadState(path string) (*State, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- quiver's own file
	if errors.Is(err, fs.ErrNotExist) {
		return &State{Version: StateVersion}, nil
	}
	if err != nil {
		return nil, err
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		// Quiver's own file (not user-editable by another tool): encoding/json's error quotes at most one
		// character, never a value from a user's config.
		return nil, fmt.Errorf("state.json is damaged (%w); move it aside to start over (quiver then treats existing files as unmanaged)", err)
	}
	if s.Version > StateVersion {
		return nil, fmt.Errorf("state.json was written by a newer quiver (format %d); update the CLI", s.Version)
	}
	s.Version = StateVersion
	return &s, nil
}

// Save writes the state atomically. sync flushes it to disk (done at the end of a sync; per-item saves only
// rename, which is enough to survive an interrupted process).
func (s *State) Save(path string, sync bool) error {
	sort.SliceStable(s.Items, func(i, j int) bool {
		if s.Items[i].Path != s.Items[j].Path {
			return s.Items[i].Path < s.Items[j].Path
		}
		return s.Items[i].KeyPath < s.Items[j].KeyPath
	})
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, append(data, '\n'), 0o600, sync)
}

func (s *State) find(key string) (int, *StateItem) {
	for i := range s.Items {
		if s.Items[i].key() == key {
			return i, &s.Items[i]
		}
	}
	return -1, nil
}

func (s *State) put(it StateItem) {
	if i, _ := s.find(it.key()); i >= 0 {
		s.Items[i] = it
		return
	}
	s.Items = append(s.Items, it)
}

func (s *State) drop(key string) {
	if i, _ := s.find(key); i >= 0 {
		s.Items = append(s.Items[:i], s.Items[i+1:]...)
	}
}

// WroteExactly reports whether path holds exactly a file or symlink quiver wrote there: recorded in the state and
// unchanged since. Restoring an original over it loses nothing.
func (s *State) WroteExactly(path string) bool {
	path = filepath.Clean(path)
	for _, it := range s.Items {
		if filepath.Clean(it.Path) != path || it.KeyPath != "" {
			continue
		}
		fi, err := os.Lstat(path)
		if err != nil {
			return false
		}
		switch {
		case it.Kind == KindSymlink && fi.Mode()&fs.ModeSymlink != 0:
			t, err := os.Readlink(path)
			return err == nil && hashBytes([]byte("link:"+t)) == it.Hash
		case it.Kind == KindFile && fi.Mode().IsRegular():
			data, err := os.ReadFile(path) // #nosec G304 -- a path quiver recorded writing
			return err == nil && fileHash(data, fi.Mode().Perm()) == it.Hash
		}
		return false
	}
	return false
}
