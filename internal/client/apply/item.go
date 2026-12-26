// Package apply is the CLI's diff-and-apply engine (docs/05-cli-and-sync.md, "Applying: how sync works").
//
// Target adapters (internal/client/targets, QVR-9) turn the manifest into desired Items. The engine compares
// each item with state.json (what quiver wrote last time) and the disk, plans an Action per the table in
// docs/05, and applies it: atomic writes, backups of anything replaced or removed, and state.json updated
// after every item so an interrupted sync can run again safely.
package apply

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/paths"
)

// Kind is the kind of a desired item.
type Kind string

// Item kinds.
const (
	KindFile         Kind = "file"          // a whole file quiver owns
	KindSymlink      Kind = "symlink"       // a symlink quiver owns (the link, never its target)
	KindDir          Kind = "dir"           // a directory quiver owns (removed only when empty)
	KindManagedBlock Kind = "managed-block" // a marked block inside a file; the rest of the file is the user's
	KindConfigEdit   Kind = "config-edit"   // one key in a config file, edited by a ConfigEditor
)

// Item is one thing a target wants on disk. Build items with the constructors (File, Symlink, Dir, Block,
// ConfigKey); only the fields for the item's kind are used.
type Item struct {
	Kind  Kind
	Path  string // absolute path; for blocks and config edits, the file that contains them
	Label string // optional human description ("skill swiftui-specialist"), shown in plans

	Content []byte // KindFile: the file content. KindManagedBlock: the block body (between the markers)
	Source  string // KindFile, instead of Content: a blob in the local cache ("sha256:<hex>" or hex),
	// read only when the file is written, so big skill trees aren't held in memory
	Mode fs.FileMode // KindFile and KindDir: permissions. KindManagedBlock, KindConfigEdit: permissions
	// used only when quiver has to create the file. Zero means 0644 for files, 0755 for directories.

	LinkTarget string // KindSymlink: where the link points

	Begin, End string // KindManagedBlock: the marker lines, e.g. "<!-- quiver:begin -->"

	Editor  string // KindConfigEdit: name of the ConfigEditor that edits this file format
	KeyPath string // KindConfigEdit: the key, in the editor's syntax (e.g. "mcp.servers.hub")
	Value   []byte // KindConfigEdit: the desired value, in the editor's encoding (e.g. JSON)
	// Entries, for a KindConfigEdit of an array whose other entries are the user's: the exact entries quiver
	// adds. They are recorded in state.json, so the target's editor keeps treating them as quiver's after the
	// path that produced them changes (Env.RecordedEntries), and the next sync replaces them (QVR-32).
	Entries []string

	// Err, when set by the adapter, means the item can't be applied as desired (the result would break a
	// tool's limit, say): it is planned as an error with this message and nothing is written for it.
	Err error
}

// File is a whole file with content and permissions.
func File(path string, content []byte, mode fs.FileMode) Item {
	return Item{Kind: KindFile, Path: path, Content: content, Mode: mode}
}

// FileFromBlob is a whole file whose content is the cached blob source ("sha256:<hex>"); the engine reads it
// from the blob cache only when it writes the file.
func FileFromBlob(path, source string, mode fs.FileMode) Item {
	return Item{Kind: KindFile, Path: path, Source: source, Mode: mode}
}

// Symlink is a link at path pointing to target.
func Symlink(path, target string) Item {
	return Item{Kind: KindSymlink, Path: path, LinkTarget: target}
}

// Dir is a directory with permissions. Permissions without owner write (e.g. 0555) are set after everything
// inside it has been written. A directory that already exists outside quiver's own areas is used as it is
// (never chmodded, never removed).
//
// Parent directories the engine creates implicitly for other items (without a Dir item) are never recorded
// in state.json and are left behind when those items are removed. Adapters that want a directory cleaned
// up must emit a Dir item for it.
func Dir(path string, mode fs.FileMode) Item { return Item{Kind: KindDir, Path: path, Mode: mode} }

// Block is a managed block in the file at path: the lines between begin and end are quiver's, everything else
// stays as it is. A missing block is appended to the end of the file; a missing file is created.
func Block(path, begin, end string, body []byte) Item {
	return Item{Kind: KindManagedBlock, Path: path, Begin: begin, End: end, Content: body}
}

// ConfigKey is one key in a config file, edited by the named editor.
func ConfigKey(path, editor, keyPath string, value []byte) Item {
	return Item{Kind: KindConfigEdit, Path: path, Editor: editor, KeyPath: keyPath, Value: value}
}

// key identifies the thing an item manages: two items with the same key are the same thing.
func (it Item) key() string { return itemKey(it.Kind, it.Path, it.subKey()) }

func (it Item) subKey() string {
	switch it.Kind {
	case KindManagedBlock:
		return it.Begin
	case KindConfigEdit:
		return it.KeyPath
	}
	return ""
}

func itemKey(k Kind, path, sub string) string {
	switch k {
	case KindManagedBlock:
		return path + "\x00block\x00" + sub
	case KindConfigEdit:
		return path + "\x00key\x00" + sub
	}
	// Whole-path kinds share a key, so changing a file into a symlink is an update of the same thing.
	return path
}

func (it Item) fileMode() fs.FileMode {
	if it.Mode != 0 {
		return it.Mode.Perm()
	}
	if it.Kind == KindDir {
		return 0o755
	}
	return 0o644
}

// Describe is a short human description: the label, or the path plus the key for config edits.
func (it Item) Describe(home string) string {
	p := Tilde(home, it.Path)
	switch it.Kind {
	case KindConfigEdit:
		p += " → " + it.KeyPath
	case KindManagedBlock:
		p += " (managed block)"
	}
	if it.Label != "" {
		return it.Label + " (" + p + ")"
	}
	return p
}

// Tilde shortens a path under home to ~/… for display.
func Tilde(home, p string) string {
	if home != "" {
		if rel, err := filepath.Rel(home, p); err == nil && !strings.HasPrefix(rel, "..") {
			if rel == "." {
				return "~"
			}
			return "~/" + rel
		}
	}
	return p
}

// ConfigEditor edits keys in one config file format (QVR-9 implements JSONC with hujson and a
// format-preserving TOML editor). Implementations must keep everything they don't own byte-for-byte.
type ConfigEditor interface {
	// Name identifies the editor; items and state.json refer to it by name.
	Name() string
	// Get returns the value at keyPath in doc, in canonical form, and whether the key exists.
	// doc may be empty (the file doesn't exist yet).
	Get(doc []byte, keyPath string) (value []byte, ok bool, err error)
	// Set returns doc with keyPath set to value, keeping everything else (comments, order, formatting).
	Set(doc []byte, keyPath string, value []byte) ([]byte, error)
	// Delete returns doc without keyPath. Deleting a missing key returns doc unchanged. Deleting the last key
	// returns the format's empty document (e.g. "{}"), never zero bytes: the engine removes the file when
	// quiver created it and Empty reports it empty, and otherwise writes the empty document.
	Delete(doc []byte, keyPath string) ([]byte, error)
	// Empty reports whether doc holds nothing at all: no keys and no comments. Zero bytes count as empty.
	Empty(doc []byte) bool
	// Canonical returns value in the canonical form Get returns, so equal values hash equally.
	Canonical(value []byte) ([]byte, error)
}

// BlobSource reads verified blobs from the local cache.
type BlobSource interface {
	Get(hash string) ([]byte, error)
	Tree(hash string) ([]manifest.TreeEntry, error)
}

// Env is what a target gets to compute its desired items.
type Env struct {
	Paths    paths.Paths // Paths.Home is where agent tool paths resolve from; the rest is quiver's own layout
	Manifest *manifest.Manifest
	Blobs    BlobSource

	state *State // set by Engine.Plan, for Recorded
}

// Recorded reports whether state.json records something quiver wrote at path (of any kind). It's only known
// during Engine.Plan; elsewhere it reports false.
func (e Env) Recorded(path string) bool {
	if e.state == nil {
		return false
	}
	path = filepath.Clean(path)
	for _, s := range e.state.Items {
		if s.Path == path {
			return true
		}
	}
	return false
}

// RecordedEntries returns the array entries state.json records target adding at keyPath (Item.Entries), in any
// file. They stay quiver's even when they no longer match what the target would add now (QUIVER_HOME moved, say),
// so an editor told about them replaces or removes them. Only known during Engine.Plan; elsewhere it's empty.
func (e Env) RecordedEntries(target, keyPath string) []string {
	if e.state == nil {
		return nil
	}
	var out []string
	for _, s := range e.state.Items {
		if s.Target == target && s.Kind == KindConfigEdit && s.KeyPath == keyPath {
			out = append(out, s.Entries...)
		}
	}
	return out
}

// RecordedFiles returns the paths of the whole files state.json records target writing. Only known during
// Engine.Plan; elsewhere it's empty.
func (e Env) RecordedFiles(target string) []string {
	if e.state == nil {
		return nil
	}
	var out []string
	for _, s := range e.state.Items {
		if s.Target == target && s.Kind == KindFile {
			out = append(out, s.Path)
		}
	}
	return out
}

// SkillDir is the store directory of a skill: the target of the symlinks adapters create.
func (e Env) SkillDir(id string) string { return e.Paths.SkillDir(id) }

// Target is one agent tool's adapter (docs/06-agent-targets.md).
type Target interface {
	// Name is the target's name as the manifest lists it ("opencode", "claude-code", "codex", "agents").
	Name() string
	// Roots are the directories the target may write under. The engine refuses items outside them, and
	// refuses to follow symlinks inside them that lead outside.
	Roots(env Env) []string
	// Desired returns the items the target wants for the manifest in env.
	Desired(ctx context.Context, env Env) ([]Item, error)
}

// EditorProvider is implemented by targets that use ConfigEdit items. The engine collects editors from every
// registered target, enabled or not, so it can still remove keys of a target that was disabled. env lets an
// editor know which values are quiver's (e.g. entries under the rendered-instructions directory).
type EditorProvider interface {
	Editors(env Env) []ConfigEditor
}

// hashBytes is the content hash recorded in state.json.
func hashBytes(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// fileHash covers content and permissions, so a permission change (editable store copies) is an update.
func fileHash(content []byte, mode fs.FileMode) string {
	return fmt.Sprintf("%s:%04o", hashBytes(content), mode.Perm())
}

// desiredHash is the hash of what the item wants on disk, in the same terms as observe() reports.
func (e *Engine) desiredHash(it Item) (string, error) {
	switch it.Kind {
	case KindFile:
		if it.Source != "" {
			h, err := manifest.ParseHash(it.Source)
			if err != nil {
				return "", err
			}
			// A blob's name is the SHA-256 of its content, so the hash needs no read.
			return fmt.Sprintf("sha256:%s:%04o", h, it.fileMode()), nil
		}
		return fileHash(it.Content, it.fileMode()), nil
	case KindSymlink:
		return hashBytes([]byte("link:" + it.LinkTarget)), nil
	case KindDir:
		return "dir", nil
	case KindManagedBlock:
		if err := checkBlockBody(it); err != nil {
			return "", err
		}
		return hashBytes(normalizeBody(it.Content)), nil
	case KindConfigEdit:
		ed, err := e.editor(it.Editor)
		if err != nil {
			return "", err
		}
		v, err := ed.Canonical(it.Value)
		if err != nil {
			return "", fmt.Errorf("%s: %w", it.KeyPath, err)
		}
		return hashBytes(v), nil
	}
	return "", fmt.Errorf("unknown item kind %q", it.Kind)
}

// content returns a File item's content, reading it from the blob cache when the item names a source.
func (e *Engine) content(it Item) ([]byte, error) {
	if it.Source == "" {
		return it.Content, nil
	}
	if e.blobs == nil {
		return nil, fmt.Errorf("%s: no blob cache to read %s from", it.Path, it.Source)
	}
	return e.blobs.Get(it.Source)
}
