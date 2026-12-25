package apply

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zeyrie/quiver/internal/client/fsx"
)

// Backup retention (docs/05): 30 days or the last 20 syncs, whichever keeps more.
const (
	BackupKeepDays  = 30
	BackupKeepCount = 20
)

const backupTimeFormat = "20060102T150405Z"

// BackupEntry is one backed-up path, listed in backups/<timestamp>/index.json.
type BackupEntry struct {
	Path   string    `json:"path"`   // original absolute path
	Stored string    `json:"stored"` // path inside the backup directory
	Reason Action    `json:"reason"` // conflict, adopt, update, remove
	Target string    `json:"target"`
	Time   time.Time `json:"time"`
	// Perms are the original's permissions: the copy is stored 0600 (directories 0700) whatever they were, and
	// RestoreBackup gives them back.
	Perms fsx.Perms `json:"perms,omitempty"`
}

// backupSet is the backup directory of one apply, created on first use.
type backupSet struct {
	e       *Engine
	dir     string
	entries []BackupEntry
}

func (b *backupSet) ensure() error {
	if b.dir != "" {
		return nil
	}
	if err := fsx.MkdirAll(b.e.BackupDir, 0o700); err != nil {
		return err
	}
	base := b.e.Clock.Now().UTC().Format(backupTimeFormat)
	for i := 0; i < 100; i++ {
		// Fixed-width names sort in time order: 20261225T120000Z, 20261225T120000Z-002, …
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s-%03d", base, i+1)
		}
		dir := filepath.Join(b.e.BackupDir, name)
		err := fsx.Mkdir(dir, 0o700)
		if err == nil {
			b.dir = dir
			fsx.SyncDir(b.e.BackupDir)
			return nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	return errors.New("couldn't create a backup directory")
}

// save copies path (file, symlink or directory tree) into the backup directory, keeping its path relative to
// home (or the absolute path under "root/" for paths outside home).
func (b *backupSet) save(path string, reason Action, target string) error {
	return b.saveAs(path, path, reason, target)
}

// saveAs backs up src as if it were at path (a retirement backs up the file it renamed aside).
func (b *backupSet) saveAs(src, path string, reason Action, target string) error {
	if _, err := os.Lstat(src); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := b.ensure(); err != nil {
		return err
	}
	rel := "root" + path
	if r, err := filepath.Rel(b.e.Paths.Home, path); err == nil && !strings.HasPrefix(r, "..") {
		rel = filepath.Join("home", r)
	}
	dst := filepath.Join(b.dir, rel)
	// A path backed up twice in one sync (two config keys in one file) keeps the first, original copy.
	if _, err := os.Lstat(dst); err == nil {
		return nil
	}
	if err := fsx.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	perms, err := fsx.CopyTreePrivate(src, dst)
	if err != nil {
		return fmt.Errorf("backing up %s: %w", path, err)
	}
	// Make the new directory entries durable up to the backup directory before the original is touched.
	for d := filepath.Dir(dst); fsx.Within(b.dir, d); d = filepath.Dir(d) {
		fsx.SyncDir(d)
		if d == b.dir {
			break
		}
	}
	b.entries = append(b.entries, BackupEntry{Path: path, Stored: rel, Reason: reason, Target: target, Time: b.e.Clock.Now(), Perms: perms})
	data, err := json.MarshalIndent(b.entries, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(filepath.Join(b.dir, "index.json"), append(data, '\n'), 0o600, true)
}

// RestoreBackup copies a backed-up entry of the backup directory dir to its original path, which must be free, with
// the original's permissions.
func RestoreBackup(dir string, e BackupEntry) error {
	src := filepath.Join(dir, e.Stored)
	if !fsx.Within(dir, src) {
		return errors.New("the backup's copy isn't inside its backup directory")
	}
	if _, err := os.Lstat(e.Path); err == nil {
		return fmt.Errorf("%s exists; left alone", e.Path)
	}
	if err := fsx.MkdirAll(filepath.Dir(e.Path), 0o755); err != nil {
		return err
	}
	if err := fsx.CopyTree(src, e.Path); err != nil {
		return err
	}
	return fsx.SetPerms(e.Path, e.Perms)
}

// PruneBackups removes backup directories that are both older than 30 days and not among the newest 20.
func PruneBackups(dir string, now time.Time) (removed []string, err error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	type bk struct {
		name string
		t    time.Time
	}
	var all []bk
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		ts := e.Name()
		if i := strings.IndexByte(ts, '-'); i > 0 {
			ts = ts[:i]
		}
		t, err := time.Parse(backupTimeFormat, ts)
		if err != nil {
			continue // not ours
		}
		all = append(all, bk{e.Name(), t})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].name > all[j].name })
	cutoff := now.Add(-BackupKeepDays * 24 * time.Hour)
	for i, b := range all {
		if i < BackupKeepCount || b.t.After(cutoff) {
			continue
		}
		if err := fsx.RemoveAll(filepath.Join(dir, b.name)); err != nil {
			return removed, err
		}
		removed = append(removed, b.name)
	}
	return removed, nil
}
