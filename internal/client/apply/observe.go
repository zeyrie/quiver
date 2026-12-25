package apply

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/zeyrie/quiver/internal/client/fsx"
)

// observation is what's on disk for one item, in the same terms as desiredHash.
type observation struct {
	exists     bool   // the item itself exists (file, link, directory, block or key)
	hash       string // its hash; "other:…" when something of a different kind is at the path
	fileExists bool   // blocks and config edits: the containing file exists
	fileHash   string // blocks and config edits: hash of the whole file, for re-read-before-write
	doc        []byte // blocks and config edits: the whole file
	isDir      bool   // a real directory is at the path
	fileMode   fs.FileMode
}

func (e *Engine) observe(kind Kind, path, sub, editor string, end string) (observation, error) {
	var o observation
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		o.fileHash = hashBytes(nil) + ":absent"
		return o, nil
	}
	if err != nil {
		return o, err
	}
	o.fileMode = fi.Mode().Perm()
	o.isDir = fi.IsDir()
	isLink := fi.Mode()&fs.ModeSymlink != 0

	switch kind {
	case KindFile, KindSymlink, KindDir:
		o.exists = true
		switch {
		case isLink:
			t, err := os.Readlink(path)
			if err != nil {
				return o, err
			}
			o.hash = hashBytes([]byte("link:" + t))
			if kind != KindSymlink {
				o.hash = "other:" + o.hash
			}
		case fi.IsDir():
			o.hash = "dir"
			if kind != KindDir {
				o.hash = "other:dir"
			}
		case fi.Mode().IsRegular():
			data, err := os.ReadFile(path) // #nosec G304 -- a path the target owns
			if err != nil {
				return o, err
			}
			o.hash = fileHash(data, fi.Mode().Perm())
			if kind != KindFile {
				o.hash = "other:" + o.hash
			}
		default:
			o.hash = "other:special"
		}
		return o, nil

	case KindManagedBlock, KindConfigEdit:
		if isLink {
			return o, fmt.Errorf("%s is a symlink; quiver doesn't edit files through symlinks", path)
		}
		if !fi.Mode().IsRegular() {
			return o, fmt.Errorf("%s isn't a regular file", path)
		}
		data, err := os.ReadFile(path) // #nosec G304 -- a path the target owns
		if err != nil {
			return o, err
		}
		o.fileExists, o.doc, o.fileHash = true, data, hashBytes(data)
		if kind == KindManagedBlock {
			body, ok, err := blockBody(data, sub, end)
			if err != nil {
				return o, fmt.Errorf("%s: %w", path, err)
			}
			if ok {
				o.exists, o.hash = true, hashBytes(normalizeBody(body))
			}
			return o, nil
		}
		ed, err := e.editor(editor)
		if err != nil {
			return o, err
		}
		v, ok, err := ed.Get(data, sub)
		if err != nil {
			return o, fmt.Errorf("%s: reading %s: %w", path, sub, err)
		}
		if ok {
			o.exists, o.hash = true, hashBytes(v)
		}
		return o, nil
	}
	return o, fmt.Errorf("unknown item kind %q", kind)
}

// currentFileHash re-reads a file for re-read-before-write, in the same terms as observation.fileHash.
func currentFileHash(path string) (string, []byte, bool, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return hashBytes(nil) + ":absent", nil, false, nil
	}
	if err != nil {
		return "", nil, false, err
	}
	if !fi.Mode().IsRegular() {
		return "", nil, false, fmt.Errorf("%s isn't a regular file", path)
	}
	data, err := os.ReadFile(path) // #nosec G304 -- a path the target owns
	if err != nil {
		return "", nil, false, err
	}
	return hashBytes(data), data, true, nil
}

// checkSafe enforces that path is inside one of roots and that no existing directory between the root and
// path is a symlink leading outside the root. The final component is never followed by the engine's writes
// (they replace it), so it isn't checked here.
func checkSafe(path string, roots []string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("%q isn't a clean absolute path", path)
	}
	var root string
	for _, r := range roots {
		if fsx.Within(r, path) && len(r) > len(root) {
			root = r
		}
	}
	if root == "" {
		return fmt.Errorf("%s is outside the directories this target may write (%s)", path, strings.Join(roots, ", "))
	}
	realRoot := root
	if r, err := filepath.EvalSymlinks(root); err == nil {
		realRoot = r
	}
	rel, _ := filepath.Rel(root, filepath.Dir(path))
	if rel == "." || strings.HasPrefix(rel, "..") {
		return nil
	}
	cur := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return fmt.Errorf("%s is a broken symlink", cur)
			}
			if !fsx.Within(realRoot, resolved) {
				return fmt.Errorf("%s is a symlink to %s, outside %s; quiver won't write through it", cur, resolved, root)
			}
			continue
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s isn't a directory", cur)
		}
	}
	return nil
}
