package apply

import (
	"fmt"
	"os"
)

// Preview returns the content before and after a change, for `quiver diff`. Blocks and config edits show the
// whole file; symlinks and directories are described in one line. Changes that don't write return equal
// before and after.
func (e *Engine) Preview(c Change) (before, after []byte, err error) {
	it := c.Item
	switch it.Kind {
	case KindManagedBlock, KindConfigEdit:
		before = c.obs.doc
		if !c.Action.Writes() {
			return before, before, nil
		}
		switch {
		case c.Action == ActionRemove && it.Kind == KindManagedBlock:
			after, err = removeBlock(before, it.Begin, it.End)
		case c.Action == ActionRemove:
			ed, eerr := e.editor(it.Editor)
			if eerr != nil {
				return nil, nil, eerr
			}
			after, err = ed.Delete(before, it.KeyPath)
		case it.Kind == KindManagedBlock:
			after, err = SetBlock(before, it.Begin, it.End, it.Content)
		default:
			ed, eerr := e.editor(it.Editor)
			if eerr != nil {
				return nil, nil, eerr
			}
			after, err = ed.Set(before, it.KeyPath, it.Value)
		}
		return before, after, err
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
		return b
	}
	return []byte("(special file)\n")
}
