package apply

import (
	"fmt"
	"os"
)

// Preview returns the content before and after a change, for `quiver diff`. Blocks and config edits show the
// whole file; symlinks and directories are described in one line. Changes that don't write return equal
// before and after. after is nil exactly when the change removes the path: a file, symlink or directory
// quiver removes, or a file quiver created that its block or config edit leaves empty (apply deletes it then,
// by the same rule, ownFileGoes); a change that leaves an empty file returns an empty, non-nil after.
// Likewise before is nil exactly when the path doesn't exist yet (the change creates it).
func (e *Engine) Preview(c Change) (before, after []byte, err error) {
	it := c.Item
	switch it.Kind {
	case KindManagedBlock, KindConfigEdit:
		before = c.obs.doc
		if !c.obs.fileExists {
			before = nil
		} else if before == nil {
			before = []byte{}
		}
		if !c.Action.Writes() {
			return before, before, nil
		}
		var ed ConfigEditor
		if it.Kind == KindConfigEdit {
			if ed, err = e.editor(it.Editor); err != nil {
				return nil, nil, err
			}
		}
		switch {
		case c.Action == ActionRemove && it.Kind == KindManagedBlock:
			after, err = removeBlock(before, it.Begin, it.End)
		case c.Action == ActionRemove:
			after, err = ed.Delete(before, it.KeyPath)
		case it.Kind == KindManagedBlock:
			after, err = SetBlock(before, it.Begin, it.End, it.Content)
		default:
			after, err = ed.Set(before, it.KeyPath, it.Value)
		}
		if err != nil {
			return nil, nil, err
		}
		if ownFileGoes(c, ed, after) {
			return before, nil, nil
		}
		if after == nil {
			after = []byte{}
		}
		return before, after, nil
	}

	before = describeDisk(it.Path)
	if !c.Action.Writes() {
		return before, before, nil
	}
	switch {
	case c.Action == ActionRemove:
		after = nil
	case it.Kind == KindFile:
		if after, err = e.content(it); err != nil {
			return nil, nil, err
		}
		if after == nil {
			after = []byte{} // an empty file is written, not removed
		}
	case it.Kind == KindSymlink:
		after = []byte("symlink → " + it.LinkTarget + "\n")
	default:
		after = []byte("directory\n")
	}
	return before, after, nil
}

func describeDisk(path string) []byte {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil
	}
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		t, _ := os.Readlink(path)
		return []byte("symlink → " + t + "\n")
	case fi.IsDir():
		return []byte("directory\n")
	case fi.Mode().IsRegular():
		b, err := os.ReadFile(path) // #nosec G304 -- a path the target owns
		if err != nil {
			return []byte(fmt.Sprintf("(unreadable: %v)\n", err))
		}
		if b == nil {
			b = []byte{} // an empty file exists: before is nil only for a missing path
		}
		return b
	}
	return []byte("(special file)\n")
}
