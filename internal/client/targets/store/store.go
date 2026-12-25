// Package store is the built-in target that materialises skill trees into quiver's skill store,
// ~/.quiver/skills/<id>/ (docs/05, "Skills on disk"). Agent targets then symlink to these directories.
//
// The store copy is read-only by default (files 0444 or 0555, directories 0555) so agents and editors fail
// loudly instead of drifting quietly; the profile setting `editable: true` makes it writable (0644/0755), and
// the engine then reports edits as local drift.
package store

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"sort"

	"github.com/zeyrie/quiver/internal/client/apply"
)

// Name is the target name. It's always enabled.
const Name = "store"

// Target is the skill store target.
type Target struct{}

// New returns the store target.
func New() Target { return Target{} }

// Name implements apply.Target.
func (Target) Name() string { return Name }

// Roots implements apply.Target.
func (Target) Roots(env apply.Env) []string { return []string{filepath.Join(env.QuiverHome, "skills")} }

// Desired implements apply.Target: a Dir for each skill and each subdirectory, a File for each tree entry.
func (Target) Desired(_ context.Context, env apply.Env) ([]apply.Item, error) {
	if env.Manifest == nil {
		return nil, nil
	}
	fileMode, execMode, dirMode := fs.FileMode(0o444), fs.FileMode(0o555), fs.FileMode(0o555)
	if env.Manifest.Editable {
		fileMode, execMode, dirMode = 0o644, 0o755, 0o755
	}
	var items []apply.Item
	for _, s := range env.Manifest.Skills {
		if s.Tree == "" {
			continue // installer and local skills live elsewhere
		}
		entries, err := env.Blobs.Tree(s.Tree)
		if err != nil {
			return nil, fmt.Errorf("skill %s: %w", s.ID, err)
		}
		root := env.SkillDir(s.ID)
		label := "skill " + s.ID
		items = append(items, apply.Item{Kind: apply.KindDir, Path: root, Mode: dirMode, Label: label})
		dirs := map[string]bool{}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
		for _, e := range entries {
			for d := path.Dir(e.Path); d != "."; d = path.Dir(d) {
				if !dirs[d] {
					dirs[d] = true
					items = append(items, apply.Item{
						Kind: apply.KindDir, Path: filepath.Join(root, filepath.FromSlash(d)), Mode: dirMode, Label: label,
					})
				}
			}
			mode := fileMode
			if e.Executable() {
				mode = execMode
			}
			// The content stays in the blob cache until the engine writes the file.
			it := apply.FileFromBlob(filepath.Join(root, filepath.FromSlash(e.Path)), "sha256:"+e.Blob, mode)
			it.Label = label
			items = append(items, it)
		}
	}
	return items, nil
}
