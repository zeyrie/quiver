package importer

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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
	Path   string `json:"path"`   // where it was
	Kind   string `json:"kind"`   // file, skill (a directory) or link
	Action string `json:"action"` // retire or adopt
	Target string `json:"target"`
	Stored string `json:"stored"` // its copy, relative to the originals directory
	Hash   string `json:"hash"`   // what it held (as in RetireEntry.Hash), when known
	// Digest is of the stored copy's content with the original's permissions (digestOf), checked before it's
	// put back.
	Digest string `json:"digest"`
	// Perms are the original's permissions: the copy is stored 0600 (directories 0700), and restored with these.
	Perms fsx.Perms `json:"perms,omitempty"`
	Time  time.Time `json:"time"`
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
		// Quiver's own record: encoding/json's error quotes at most one character.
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
// privately (0600, directories 0700, the original's permissions recorded), checks src against e.Hash (a file or
// skill) and the copy against src (same content, same permissions as recorded), and saves the index. Keeping the same original again (same
// path, action and hash, its copy intact) does nothing, so a retire finished after a crash records it once.
// Otherwise a path kept again gets a second entry: the newest is restored.
func (o *Originals) Keep(e Original, src string) error {
	if e.Hash != "" {
		for _, it := range o.Items {
			if it.Path == e.Path && it.Action == e.Action && it.Hash == e.Hash && o.intact(it) == nil {
				return nil
			}
		}
	}
	if err := matchesHash(e, src); err != nil {
		return fmt.Errorf("keeping the original of %s: %w", e.Path, err)
	}
	want, err := digestOf(src, onDisk)
	if err != nil {
		return fmt.Errorf("keeping the original of %s: %w", e.Path, err)
	}
	if err := fsx.MkdirAll(filepath.Join(o.dir, OriginalsDir), 0o700); err != nil {
		return err
	}
	name := time.Now().UTC().Format("20060102T150405Z") + "-" + rand.Text()[:8]
	stored := filepath.Join(name, filepath.Base(e.Path))
	dst := filepath.Join(o.dir, OriginalsDir, stored)
	if err := fsx.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	perms, err := fsx.CopyTreePrivate(src, dst)
	if err != nil {
		return fmt.Errorf("keeping the original of %s: %w", e.Path, err)
	}
	digest, err := digestOf(dst, recordedPerms(perms))
	if err == nil && digest != want {
		err = errors.New("its copy doesn't match it (it changed while being copied)")
	}
	if err != nil {
		_ = fsx.RemoveAll(filepath.Dir(dst))
		return fmt.Errorf("keeping the original of %s: %w", e.Path, err)
	}
	e.Stored, e.Digest, e.Perms = stored, digest, perms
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
	if err := os.WriteFile(src, data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(src, mode.Perm()); err != nil { // #nosec G302 -- recorded as the original's, never stored so
		return err
	}
	return o.Keep(e, src)
}

// Restored is what Restore did with one original.
type Restored struct {
	Original
	Done bool
	// Already: the path held exactly the original's content (a restore that had already happened); left as it is.
	Already bool
	Reason  string // why it wasn't put back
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
		already, err := o.restoreOne(it, occupiedByQuiver)
		r.Already = already // with no error, so Done too
		if err != nil {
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

// restoreOne puts one original back; already reports that the path held exactly its content.
func (o *Originals) restoreOne(it Original, occupiedByQuiver func(string) bool) (already bool, err error) {
	src := filepath.Join(o.dir, OriginalsDir, it.Stored)
	if err := o.intact(it); err != nil {
		return false, err
	}
	fi, err := os.Lstat(it.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return false, err
	case fi.Mode().IsRegular() && fi.Size() == 0, occupiedByQuiver != nil && occupiedByQuiver(it.Path):
		if err := fsx.RemoveAll(it.Path); err != nil {
			return false, err
		}
	default:
		if same, err := sameContent(src, it.Path); err == nil && same {
			return true, nil
		}
		return false, errors.New("something else is there now; left alone")
	}
	if err := fsx.MkdirAll(filepath.Dir(it.Path), 0o755); err != nil {
		return false, err
	}
	if err := fsx.CopyTree(src, it.Path); err != nil {
		return false, err
	}
	return false, fsx.SetPerms(it.Path, it.Perms)
}

// sameContent reports whether two trees hold the same entries and content, whatever their permissions.
func sameContent(a, b string) (bool, error) {
	da, err := digestOf(a, contentOnly)
	if err != nil {
		return false, err
	}
	db, err := digestOf(b, contentOnly)
	if err != nil {
		return false, err
	}
	return da == db, nil
}

// intact checks an entry's stored copy: it exists, still has the digest taken when it was kept (content and the
// recorded permissions; Keep checked the original against the imported hash and the copy against the original),
// and a file still has the imported hash. (A skill's tree hash counts executable bits, which the private copy
// doesn't keep: the digest covers it.)
func (o *Originals) intact(it Original) error {
	src := filepath.Join(o.dir, OriginalsDir, it.Stored)
	if !fsx.Within(filepath.Join(o.dir, OriginalsDir), src) {
		return errors.New("its copy isn't inside the originals directory")
	}
	if _, err := os.Lstat(src); err != nil {
		return fmt.Errorf("its copy is missing: %w", err)
	}
	if it.Digest == "" {
		return fmt.Errorf("its copy %s can't be checked (no digest recorded); left alone", src)
	}
	if len(it.Perms) == 0 && it.Kind != "link" {
		return fmt.Errorf("its copy %s can't be checked (no permissions recorded); left alone", src)
	}
	got, err := digestOf(src, recordedPerms(it.Perms))
	if err != nil {
		return fmt.Errorf("checking its copy %s: %w", src, err)
	}
	if got != it.Digest {
		return fmt.Errorf("its copy %s changed since it was kept; left alone", src)
	}
	if it.Kind == "file" {
		if err := matchesHash(it, src); err != nil {
			return fmt.Errorf("its copy %s: %w; left alone", src, err)
		}
	}
	return nil
}

// matchesHash checks a copy of a file or skill against the hash import recorded for it (links and entries without
// a hash have only the digest).
func matchesHash(it Original, path string) error {
	if it.Hash == "" || (it.Kind != "file" && it.Kind != "skill") {
		return nil
	}
	ok, _, err := RetireEntry{Kind: it.Kind, Hash: it.Hash}.unchangedAt(path)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("it doesn't hold what was imported")
	}
	return nil
}

// permOf says which permission a digest counts for an entry (rel, slash-separated, "." for the root).
type permOf func(rel string, mode fs.FileMode) (fs.FileMode, error)

// recordedPerms counts the original's recorded permissions, not the private copy's own: a file or directory
// without a record is an error.
func recordedPerms(perms fsx.Perms) permOf {
	return func(rel string, mode fs.FileMode) (fs.FileMode, error) {
		if mode&fs.ModeSymlink != 0 {
			return 0, nil
		}
		p, ok := perms[rel]
		if !ok {
			return 0, fmt.Errorf("no permission recorded for %s", rel)
		}
		return fs.FileMode(p).Perm(), nil
	}
}

// onDisk counts each entry's own permissions.
func onDisk(_ string, mode fs.FileMode) (fs.FileMode, error) { return mode.Perm(), nil }

// contentOnly ignores permissions.
func contentOnly(string, fs.FileMode) (fs.FileMode, error) { return 0, nil }

// digestOf is a SHA-256 over a file, symlink or directory tree: every entry's relative path, type and permissions
// (as perm says), and its content (a file's bytes, a link's target), in lexical order, without following links. A
// directory is read through a root opened on it, so nothing swapped in during the walk leads outside it.
func digestOf(path string, perm permOf) (string, error) {
	h := sha256.New()
	entry := func(rel string, mode fs.FileMode, readlink func() (string, error), read func() ([]byte, error)) error {
		p, err := perm(rel, mode)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(h, "%q %v\n", rel, mode.Type()|p) // a hash never fails to write
		switch {
		case mode&fs.ModeSymlink != 0:
			t, err := readlink()
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(h, "-> %q\n", t)
		case mode.IsRegular():
			b, err := read()
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(h, "%d %x\n", len(b), sha256.Sum256(b))
		}
		return nil
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		err = entry(".", fi.Mode(), func() (string, error) { return os.Readlink(path) },
			func() ([]byte, error) { return os.ReadFile(path) }) // #nosec G304 -- quiver's own copy
	} else {
		root, rerr := os.OpenRoot(path)
		if rerr != nil {
			return "", rerr
		}
		defer func() { _ = root.Close() }()
		err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			return entry(rel, info.Mode(), func() (string, error) { return root.Readlink(rel) },
				func() ([]byte, error) { return root.ReadFile(rel) })
		})
	}
	if err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}
