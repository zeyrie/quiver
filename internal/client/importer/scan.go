// Package importer is `quiver import` (docs/05-cli-and-sync.md#import): it finds the skills, global instructions
// and MCP servers already on this machine, groups and splits them into what the library holds, uploads them
// through the public API with a machine grant's short-lived token, and hands the machine over to quiver's managed
// files.
//
// It never keeps a secret value: the MCP config files' values are looked at in memory only, by the same rule
// as `quiver doctor`'s secret scan (a SecretRule), and only counts are kept (mcp.go). Everything it touches on
// disk is backed up by the apply engine before it is replaced or removed.
package importer

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/paths"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/content"
)

// SkillDir is one directory agent tools read skills from.
type SkillDir struct {
	Tool string // the target that reads it: agents, claude-code, opencode or codex
	Path string
	// Linked: quiver links skills here (the agents and claude-code targets), so an imported copy is replaced by
	// quiver's link (an adopt). Elsewhere (OpenCode's and Codex's own directories) the copy is retired: backed up
	// and removed, since the tool reads the skill from ~/.agents/skills after the switch-over.
	Linked bool
}

// SkillDirs are the skill directories import scans, in the order their copies are listed (docs/06): the shared
// ~/.agents/skills, Claude Code's, OpenCode's (under its XDG config directory) and Codex's legacy one.
func SkillDirs(p targetkit.Paths) []SkillDir {
	return []SkillDir{
		{Tool: manifest.TargetAgents, Path: p.AgentsSkills(), Linked: true},
		{Tool: manifest.TargetClaudeCode, Path: p.ClaudeSkills(), Linked: true},
		{Tool: manifest.TargetOpenCode, Path: filepath.Join(p.OpenCodeConfigDir(), "skills")},
		{Tool: manifest.TargetCodex, Path: filepath.Join(p.CodexDir(), "skills")},
	}
}

// Copy is one place a skill was found.
type Copy struct {
	Dir  SkillDir
	Path string // Dir.Path/<id>
	Link string // when Path is a symlink to another scanned directory: where it points
}

// Variant is one distinct content of a skill ID: every copy with the same tree.
type Variant struct {
	Tree   content.Hash
	Files  []content.File // from the first copy
	Size   int64
	Copies []Copy
}

// SkillMD returns the variant's SKILL.md.
func (v Variant) SkillMD() []byte {
	b, _ := content.SkillMD(v.Files)
	return b
}

// SkillGroup is every copy of one skill ID. One variant: identical copies (one skill). More: a conflict.
type SkillGroup struct {
	ID       string
	Variants []Variant
}

// Conflict reports whether the copies differ.
func (g SkillGroup) Conflict() bool { return len(g.Variants) > 1 }

// External is a skill that another tool or app installed: a symlink to a directory outside the scanned skill
// directories. Import never copies it; it is reported and left in place.
type External struct {
	ID     string
	Path   string
	Target string
	Origin string // installer (inside another tool's or app's own directory) or local (anywhere else)
}

// Skipped is something import found and won't import, with the reason.
type Skipped struct {
	Path   string
	ID     string
	Reason string
}

// SkillScan is what the skill directories hold.
type SkillScan struct {
	Groups   []SkillGroup // sorted by ID
	External []External
	// Local are skills kept where they are like local external ones: a skill with a .git directory is the
	// user's own checkout, so import never uploads, adopts or retires it, nor any other copy of its ID.
	Local   []Skipped
	Managed []string // paths that are already quiver's links into its store
	Skipped []Skipped
	Ignored []string // files left out of skills (.DS_Store): never uploaded
}

// SkillTree hashes the skill directory dir the way ScanSkills does (its files with the server's limits, .DS_Store
// left out). reason is set when it can't be read or isn't a skill, e.g. "kept: has a .git directory".
func SkillTree(dir string) (content.Hash, string) {
	var ignored []string
	files, _, reason := readSkill(dir, &ignored)
	if reason != "" {
		return content.Hash{}, reason
	}
	tree, err := content.BuildTree(files)
	if err != nil {
		return content.Hash{}, reasonOf(err)
	}
	h, err := tree.Hash()
	if err != nil {
		return content.Hash{}, reasonOf(err)
	}
	return h, ""
}

// ignoredNames are left out of an imported skill: Finder metadata.
var ignoredNames = map[string]bool{".DS_Store": true}

// reasonGit is readSkill's reason for a skill with a .git directory (or file, for a worktree) anywhere in it.
const reasonGit = "kept: has a .git directory"

// ScanSkills reads every skill directory. Unreadable or invalid skills are skipped with a reason; only an error
// that stops the whole scan is returned.
func ScanSkills(p targetkit.Paths, own paths.Paths) (*SkillScan, error) {
	dirs := SkillDirs(p)
	out := &SkillScan{}
	byID := map[string]*SkillGroup{}
	var order []string
	for _, d := range dirs {
		entries, err := os.ReadDir(d.Path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			out.Skipped = append(out.Skipped, Skipped{Path: d.Path, Reason: "can't read the directory: " + plainErr(err)})
			continue
		}
		for _, e := range entries {
			id := e.Name()
			path := filepath.Join(d.Path, id)
			if strings.HasPrefix(id, ".") && !targetkit.ReservedSkillID(id) {
				continue // hidden files and directories (.DS_Store, …) aren't skills
			}
			if targetkit.ReservedSkillID(id) || targetkit.ReservedPath(p.Home, path) {
				out.Skipped = append(out.Skipped, Skipped{Path: path, ID: id, Reason: "reserved: quiver never touches it"})
				continue
			}
			c, v, skip, ext, managed := scanOne(p.Home, d, dirs, own, id, path, &out.Ignored)
			switch {
			case managed:
				out.Managed = append(out.Managed, path)
				continue
			case ext != nil:
				out.External = append(out.External, *ext)
				continue
			case skip == reasonGit:
				out.Local = append(out.Local, Skipped{Path: path, ID: id, Reason: skip})
				continue
			case skip != "":
				out.Skipped = append(out.Skipped, Skipped{Path: path, ID: id, Reason: skip})
				continue
			case v == nil:
				continue
			}
			g, ok := byID[id]
			if !ok {
				g = &SkillGroup{ID: id}
				byID[id] = g
				order = append(order, id)
			}
			added := false
			for i := range g.Variants {
				if g.Variants[i].Tree == v.Tree {
					g.Variants[i].Copies = append(g.Variants[i].Copies, c)
					added = true
					break
				}
			}
			if !added {
				v.Copies = []Copy{c}
				g.Variants = append(g.Variants, *v)
			}
		}
	}
	// Every other copy of a skill kept for its .git directory stays too: replacing one would put another
	// version next to the user's checkout.
	kept := map[string]string{}
	for _, l := range out.Local {
		if _, ok := kept[l.ID]; !ok {
			kept[l.ID] = l.Path
		}
	}
	sort.Strings(order)
	for _, id := range order {
		if gitPath, ok := kept[id]; ok {
			for _, v := range byID[id].Variants {
				for _, c := range v.Copies {
					out.Local = append(out.Local, Skipped{Path: c.Path, ID: id,
						Reason: "kept: another copy (" + apply.Tilde(p.Home, gitPath) + ") has a .git directory"})
				}
			}
			continue
		}
		out.Groups = append(out.Groups, *byID[id])
	}
	sort.Strings(out.Ignored)
	out.Ignored = dedupe(out.Ignored)
	return out, nil
}

// scanOne looks at one entry of a skill directory. It returns the copy and its content, or why it was skipped,
// or that it's an external skill, or that it's already quiver's.
func scanOne(home string, d SkillDir, dirs []SkillDir, own paths.Paths, id, path string, ignored *[]string) (c Copy, v *Variant, skip string, ext *External, managed bool) {
	c = Copy{Dir: d, Path: path}
	fi, err := os.Lstat(path)
	if err != nil {
		return c, nil, "can't read it: " + plainErr(err), nil, false
	}
	read := path
	if fi.Mode()&fs.ModeSymlink != 0 {
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			return c, nil, "a symlink that leads nowhere", nil, false
		}
		if within(own.Skills(), target) {
			return c, nil, "", nil, true
		}
		inScanned := false
		for _, sd := range dirs {
			if within(sd.Path, target) {
				inScanned = true
			}
		}
		if !inScanned {
			return c, nil, "", &External{ID: id, Path: path, Target: target, Origin: originOf(home, target)}, false
		}
		ti, err := os.Stat(target)
		if err != nil || !ti.IsDir() {
			return c, nil, "a symlink to something that isn't a directory", nil, false
		}
		c.Link, read = target, target
	} else if !fi.IsDir() {
		return c, nil, "", nil, false // a plain file in a skill directory isn't a skill
	}
	if !manifest.ValidSkillID(id) {
		return c, nil, "not a valid skill ID (lowercase letters, digits and single hyphens, at most 64 characters)", nil, false
	}
	files, size, reason := readSkill(read, ignored)
	if reason != "" {
		return c, nil, reason, nil, false
	}
	tree, err := content.BuildTree(files)
	if err != nil {
		return c, nil, reasonOf(err), nil, false
	}
	h, err := tree.Hash()
	if err != nil {
		return c, nil, reasonOf(err), nil, false
	}
	return c, &Variant{Tree: h, Files: files, Size: size}, "", nil, false
}

// readSkill reads a skill directory's files with the server's limits. Symlinks and special files inside a skill
// can't be stored, so they make the skill unimportable.
func readSkill(dir string, ignored *[]string) (files []content.File, size int64, reason string) {
	// Files are read through a root opened on the skill directory, so a file swapped for a symlink during the
	// walk can't lead outside it, and through the opened file, so what's checked is what's read.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, 0, "can't read it: " + plainErr(err)
	}
	defer func() { _ = root.Close() }()
	errStop := errors.New("stop")
	err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			reason = "can't read " + p + ": " + plainErr(err)
			return errStop
		}
		if p == dir {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		if e.Name() == ".git" {
			reason = reasonGit
			return errStop
		}
		if ignoredNames[e.Name()] {
			*ignored = append(*ignored, e.Name())
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		t := e.Type()
		switch {
		case t&fs.ModeSymlink != 0:
			reason = "contains a symlink (" + filepath.ToSlash(rel) + "); quiver stores only regular files"
			return errStop
		case e.IsDir():
			return nil
		case !t.IsRegular():
			reason = "contains a special file (" + filepath.ToSlash(rel) + ")"
			return errStop
		}
		data, info, err := readRegular(root, rel)
		if err != nil {
			reason = filepath.ToSlash(rel) + ": " + plainErr(err)
			return errStop
		}
		if info.Size() > content.MaxFileSize || int64(len(data)) > content.MaxFileSize {
			reason = fmt.Sprintf("%s is larger than %d MiB, the most quiver stores for one file", filepath.ToSlash(rel), content.MaxFileSize>>20)
			return errStop
		}
		size += int64(len(data))
		if size > content.MaxSkillSize {
			reason = fmt.Sprintf("larger than %d MiB, the most quiver stores for one skill", content.MaxSkillSize>>20)
			return errStop
		}
		if len(files) >= content.MaxFiles {
			reason = fmt.Sprintf("more than %d files, the most quiver stores for one skill", content.MaxFiles)
			return errStop
		}
		mode := content.ModeRegular
		if info.Mode().Perm()&0o111 != 0 {
			mode = content.ModeExecutable
		}
		files = append(files, content.File{Path: filepath.ToSlash(rel), Data: data, Mode: mode})
		return nil
	})
	if err != nil && !errors.Is(err, errStop) {
		return nil, 0, plainErr(err)
	}
	if reason != "" {
		return nil, 0, reason
	}
	if _, ok := content.SkillMD(files); !ok {
		return nil, 0, "no SKILL.md at its root"
	}
	return files, size, ""
}

// readRegular reads one regular file under root, at most one byte more than a file may hold.
func readRegular(root *os.Root, rel string) ([]byte, fs.FileInfo, error) {
	f, err := root.Open(rel)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("isn't a regular file; quiver stores only regular files")
	}
	data, err := io.ReadAll(io.LimitReader(f, content.MaxFileSize+1))
	if err != nil {
		return nil, nil, err
	}
	return data, info, nil
}

// originOf names where an external skill comes from, generically: installer when the link leads into another
// tool's or app's own directory (a hidden directory in the home, an app bundle or a system location), local for
// anything else (the user's own checkout, say).
func originOf(home, target string) string {
	t := filepath.ToSlash(target)
	if strings.Contains(t, ".app/") || strings.HasPrefix(t, "/Applications/") || strings.HasPrefix(t, "/opt/") ||
		strings.HasPrefix(t, "/usr/") || strings.HasPrefix(t, "/Library/") {
		return "installer"
	}
	if r, err := filepath.EvalSymlinks(home); err == nil {
		home = r // target is a real path
	}
	rel, err := filepath.Rel(home, target)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "local"
	}
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if strings.HasPrefix(seg, ".") {
			return "installer"
		}
	}
	return "local"
}

// within reports whether path is dir or inside it, comparing real paths.
func within(dir, path string) bool {
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		dir = r
	}
	return fsx.Within(dir, path)
}

// reasonOf turns a content validation error into a sentence.
func reasonOf(err error) string {
	if e, ok := apperr.As(err); ok && e.Message != "" {
		return e.Message
	}
	return plainErr(err)
}

// plainErr drops the path an *fs.PathError repeats.
func plainErr(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

func dedupe(in []string) []string {
	var out []string
	for i, s := range in {
		if i == 0 || s != in[i-1] {
			out = append(out, s)
		}
	}
	return out
}
