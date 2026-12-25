package importer

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/zeyrie/quiver/internal/client/fsx"
)

// The restore record (docs/05, "Import"): every original that import's switch-over retired or replaced with a
// managed file is copied to originals/ in quiver's state directory and listed in originals.json, for good: unlike
// the sync backups it is never pruned, and it outlives the journal. `quiver unenroll` offers to put the originals
// back.

// OriginalsFile and OriginalsDir are the record's index and its copies, in the state directory.
const (
	OriginalsFile = "originals.json"
	OriginalsDir  = "originals"
)

// Original is one original import took over.
type Original struct {
	Path   string    `json:"path"`   // where it was
	Kind   string    `json:"kind"`   // file, skill (a directory) or link
	Action string    `json:"action"` // retire or adopt
	Target string    `json:"target"`
	Stored string    `json:"stored"` // its copy, relative to the originals directory
	Hash   string    `json:"hash"`   // what it held (as in RetireEntry.Hash), when known
	Time   time.Time `json:"time"`
}

// Originals is the restore record.
type Originals struct {
	Version int        `json:"version"`
	Items   []Original `json:"items"`
	dir     string
}

// LoadOriginals reads the record in stateDir; a missing one is empty.
func LoadOriginals(stateDir string) (*Originals, error) {
	o := &Originals{Version: 1, dir: stateDir}
	data, err := os.ReadFile(filepath.Join(stateDir, OriginalsFile)) // #nosec G304 -- quiver's own file
	if errors.Is(err, fs.ErrNotExist) {
		return o, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, o); err != nil {
		return nil, fmt.Errorf("%s is damaged (%w); the originals are still in %s", OriginalsFile, err, filepath.Join(stateDir, OriginalsDir))
	}
	if o.Version > 1 {
		return nil, fmt.Errorf("%s was written by a newer quiver; update the CLI", OriginalsFile)
	}
	o.Version = 1
	return o, nil
}

// Save writes the index atomically (600).
func (o *Originals) Save() error {
	if o.Items == nil {
		o.Items = []Original{}
	}
	data, err := json.MarshalIndent(o, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(filepath.Join(o.dir, OriginalsFile), append(data, '\n'), 0o600, true)
}

// Keep copies src (the original, or where the switch-over renamed it) into the record as the original of e.Path,
// and saves the index. A path kept again replaces its earlier entry's place in the list but keeps both copies'
// order: the newest is restored.
func (o *Originals) Keep(e Original, src string) error {
	if err := fsx.MkdirAll(filepath.Join(o.dir, OriginalsDir), 0o700); err != nil {
		return err
	}
	name := time.Now().UTC().Format("20060102T150405Z") + "-" + rand.Text()[:8]
	stored := filepath.Join(name, filepath.Base(e.Path))
	dst := filepath.Join(o.dir, OriginalsDir, stored)
	if err := fsx.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := fsx.CopyTree(src, dst); err != nil {
		return fmt.Errorf("keeping the original of %s: %w", e.Path, err)
	}
	e.Stored = stored
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	o.Items = append(o.Items, e)
	return o.Save()
}

// KeepBytes is Keep for an original given by its content (a file).
func (o *Originals) KeepBytes(e Original, data []byte, mode fs.FileMode) error {
	tmp, err := os.MkdirTemp(o.dir, ".original-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	src := filepath.Join(tmp, filepath.Base(e.Path))
	if err := os.WriteFile(src, data, mode.Perm()); err != nil {
		return err
	}
	return o.Keep(e, src)
}

// Restored is what Restore did with one original.
type Restored struct {
	Original
	Done   bool
	Reason string // why it wasn't put back
}

// Restore puts every original back where it was, newest first per path, when the path is free (nothing there,
// or an empty file) or occupied only by what quiver wrote (occupied reports that; it's then replaced). Restored
// ones leave the record; the others stay in it with the reason.
func (o *Originals) Restore(occupiedByQuiver func(path string) bool) ([]Restored, error) {
	var out []Restored
	var keep []Original
	done := map[string]bool{}
	for i := len(o.Items) - 1; i >= 0; i-- {
		it := o.Items[i]
		if done[it.Path] {
			// An older original of a path already restored: what was there before an earlier import.
			out = append(out, Restored{Original: it, Reason: "a newer original was restored there"})
			keep = append(keep, it)
			continue
		}
		r := Restored{Original: it}
		if err := o.restoreOne(it, occupiedByQuiver); err != nil {
			r.Reason = err.Error()
			keep = append(keep, it)
		} else {
			r.Done, done[it.Path] = true, true
			_ = fsx.RemoveAll(filepath.Join(o.dir, OriginalsDir, filepath.Dir(it.Stored)))
		}
		out = append(out, r)
	}
	slices.Reverse(out)
	slices.Reverse(keep)
	o.Items = keep
	return out, o.Save()
}

func (o *Originals) restoreOne(it Original, occupiedByQuiver func(string) bool) error {
	src := filepath.Join(o.dir, OriginalsDir, it.Stored)
	if !fsx.Within(filepath.Join(o.dir, OriginalsDir), src) {
		return errors.New("its copy isn't inside the originals directory")
	}
	if _, err := os.Lstat(src); err != nil {
		return fmt.Errorf("its copy is missing: %w", err)
	}
	fi, err := os.Lstat(it.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case fi.Mode().IsRegular() && fi.Size() == 0, occupiedByQuiver != nil && occupiedByQuiver(it.Path):
		if err := fsx.RemoveAll(it.Path); err != nil {
			return err
		}
	default:
		return errors.New("something else is there now; left alone")
	}
	if err := fsx.MkdirAll(filepath.Dir(it.Path), 0o755); err != nil {
		return err
	}
	return fsx.CopyTree(src, it.Path)
}
