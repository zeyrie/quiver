package doctor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/manifest"
)

// Managed findings' messages (stable; tests assert them).
const (
	MsgDrift    = "local edit kept"
	MsgMissing  = "deleted outside quiver"
	MsgConflict = "edited here and changed in the profile"
	MsgAdopt    = "exists, but quiver doesn't manage it yet"
)

// ManagedCheck builds the managed check from the engine's read-only plan (apply.Plan): drift, conflicts,
// missing items, adopts, errors, pending actions and left-alone items. home is used to shorten paths to ~/…
func ManagedCheck(home string, p *apply.Plan) Check {
	c := newCheck(CheckManaged, "")
	var match, drift, conflict, missing, adopt, errs, pending int
	for _, ch := range p.Changes {
		it := ch.Item
		path := Tilde(home, it.Path)
		keyPath := ""
		if it.Kind == apply.KindConfigEdit {
			keyPath = it.KeyPath
		}
		base := Finding{Target: ch.Target, ItemKind: string(it.Kind), Path: path, KeyPath: keyPath}
		switch ch.Action {
		case apply.ActionNone:
			match++
		case apply.ActionDrift:
			drift++
			f := base
			f.Status, f.Kind, f.Message = StatusProblem, KindDrift, MsgDrift
			f.Fix = driftFix(home, ch)
			c.add(f)
		case apply.ActionConflict:
			conflict++
			f := base
			f.Status, f.Kind, f.Message = StatusProblem, KindConflict, MsgConflict
			f.Fix = "quiver sync (your edit is backed up first)"
			c.add(f)
		case apply.ActionCreate:
			if ch.Recreated {
				missing++
				f := base
				f.Status, f.Kind, f.Message = StatusProblem, KindMissing, MsgMissing
				if ch.RecreatesAsWritten() {
					f.Fix, f.Fixable = "quiver doctor --fix", true
				} else {
					f.Fix = "quiver sync"
				}
				c.add(f)
				continue
			}
			pending++
			c.add(pendingFinding(base, ch.Action))
		case apply.ActionAdopt:
			adopt++
			f := base
			f.Status, f.Kind, f.Message = StatusProblem, KindAdopt, MsgAdopt
			f.Fix = "quiver sync --adopt (the existing file is backed up first)"
			c.add(f)
		case apply.ActionError:
			errs++
			f := base
			f.Status, f.Kind = StatusProblem, KindError
			if ch.Err != nil {
				f.Message = ch.Err.Error()
			}
			c.add(f)
		case apply.ActionUpdate, apply.ActionRecord, apply.ActionRemove, apply.ActionForget:
			pending++
			c.add(pendingFinding(base, ch.Action))
		case apply.ActionLeave:
			f := base
			f.Status, f.Kind, f.Message = StatusInfo, KindLeftAlone, ch.Note
			c.add(f)
		}
	}
	parts := []string{fmt.Sprintf("%d items match the manifest", match)}
	if drift > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", drift, pluralWord(drift, "local edit", "local edits")))
	}
	if conflict > 0 {
		parts = append(parts, plural(conflict, "conflict"))
	}
	if missing > 0 {
		parts = append(parts, fmt.Sprintf("%d missing", missing))
	}
	if adopt > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", adopt, pluralWord(adopt, "adopt", "adopts")))
	}
	if errs > 0 {
		parts = append(parts, plural(errs, "error"))
	}
	if pending > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", pending, pluralWord(pending, "pending change", "pending changes")))
	}
	c.Summary = strings.Join(parts, "; ")
	return c
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func pendingFinding(base Finding, a apply.Action) Finding {
	f := base
	f.Status, f.Kind = StatusWarn, KindPending
	f.Message = string(a) + " waits for quiver sync"
	f.Fix = "quiver sync"
	return f
}

// driftFix is the fix text for a local edit (drift), by item kind: how to discard the edit, and where to keep it.
func driftFix(home string, ch apply.Change) string {
	it := ch.Item
	path := shellPath(Tilde(home, it.Path))
	switch it.Kind {
	case apply.KindManagedBlock:
		return fmt.Sprintf("to discard your edit: delete quiver's block in %s (from %s to %s), then quiver sync; to keep it, change the profile in the console", path, it.Begin, it.End)
	case apply.KindConfigEdit:
		return fmt.Sprintf("to discard your edit: delete %s from %s, then quiver sync; to keep it, change the profile in the console", it.KeyPath, path)
	default:
		return fmt.Sprintf("to discard your edit: rm %s (or rm -r for a directory), then quiver doctor --fix; to keep it, change the profile in the console", path)
	}
}

// CodexOverrideCheck builds the codex_override check: ~/.codex/AGENTS.override.md exists (a file or link), so
// Codex ignores ~/.codex/AGENTS.md. active says whether the codex target is active here (then quiver's
// instructions block is in AGENTS.md and is being ignored too).
func CodexOverrideCheck(home string, exists bool, active bool) Check {
	c := newCheck(CheckCodexOverride, "no AGENTS.override.md shadows Codex's AGENTS.md")
	if !exists {
		return c
	}
	path := Tilde(home, filepath.Join(home, ".codex", "AGENTS.override.md"))
	msg := "Codex reads " + path + " instead of ~/.codex/AGENTS.md, so it ignores quiver's instructions block there"
	if !active {
		msg = "Codex reads " + path + " instead of ~/.codex/AGENTS.md, so Codex ignores ~/.codex/AGENTS.md while it exists"
	}
	c.add(Finding{Status: StatusWarn, Kind: KindCodexOverride, Target: manifest.TargetCodex, Path: path, Message: msg,
		Fix: "merge it into ~/.codex/AGENTS.md and delete it"})
	c.Summary = path + " shadows ~/.codex/AGENTS.md"
	return c
}

// ImportOptions is what the import check needs to know besides the files.
type ImportOptions struct {
	StaleJournal bool // import.json belongs to another enrollment
	// JournalPath and OriginalsPath are the journal's and restore record's files (tilde'd in findings).
	JournalPath    string
	OriginalsPath  string
	Pending        *importer.Takeover     // the takeover a sync hasn't switched over yet
	Kept           []importer.RetireEntry // retirements a switch-over left in place
	KeptPresent    func(path string) bool // whether a kept retirement's path still exists (nil: os.Lstat)
	Leftovers      []Leftover
	Plan           *apply.Plan // the plan made for this doctor run (retire_leftover fixable: replacing target has nothing to write)
	OriginalsCount int         // entries in originals.json
}

// ImportCheck builds the import check: a journal of another enrollment, a pending switch-over, kept retirements
// whose path still exists, retire leftovers, and the restore record.
func ImportCheck(home string, o ImportOptions) Check {
	c := newCheck(CheckImport, "no import leftovers")
	if o.StaleJournal {
		c.add(Finding{Status: StatusWarn, Kind: KindStaleJournal, Path: Tilde(home, o.JournalPath),
			Message: "import.json belongs to another enrollment", Fix: "quiver doctor --fix removes it", Fixable: true})
	}
	if o.Pending != nil {
		for _, path := range o.Pending.Adopt {
			c.add(Finding{Status: StatusProblem, Kind: KindPendingSwitchOver, Path: Tilde(home, path),
				Message: "import took this over; the switch-over hasn't replaced it yet", Fix: "quiver sync --adopt"})
		}
		for _, e := range o.Pending.Retire {
			c.add(Finding{Status: StatusProblem, Kind: KindPendingSwitchOver, Path: Tilde(home, e.Path),
				Message: "import took this over; the switch-over hasn't replaced it yet", Fix: "quiver sync --adopt"})
		}
	}
	for _, e := range o.Kept {
		present := o.KeptPresent
		if present == nil {
			present = func(p string) bool { _, err := os.Lstat(p); return err == nil || !errors.Is(err, fs.ErrNotExist) }
		}
		if !present(e.Path) {
			continue
		}
		if e.Kind == "file" {
			c.add(Finding{Status: StatusWarn, Kind: KindKeptRetirement, Path: Tilde(home, e.Path),
				Message: toolName(e.Target) + " reads these instructions twice: quiver's and " + Tilde(home, e.Path),
				Fix:     "delete " + shellPath(Tilde(home, e.Path)) + ", or run quiver import again after undoing your edit"})
			continue
		}
		c.add(Finding{Status: StatusWarn, Kind: KindKeptRetirement, Path: Tilde(home, e.Path),
			Message: "a skill copy import took over is still here",
			Fix:     "delete it, or run quiver import again"})
	}
	pendingRetire := map[string]importer.RetireEntry{}
	if o.Pending != nil {
		for _, e := range o.Pending.Retire {
			pendingRetire[filepath.Clean(e.Path)] = e
		}
	}
	for _, l := range o.Leftovers {
		f := Finding{Status: StatusProblem, Kind: KindRetireLeftover, Path: Tilde(home, l.Path),
			Message: "an interrupted switch-over left a renamed copy of " + Tilde(home, l.Original)}
		e, pending := pendingRetire[filepath.Clean(l.Original)]
		switch {
		case pending && o.Plan != nil && !planWritesTarget(o.Plan, e.ReplacedBy):
			f.Fix, f.Fixable = "quiver doctor --fix", true
		case l.OriginalFree:
			f.Fix = "mv " + shellPath(Tilde(home, l.Path)) + " " + shellPath(Tilde(home, l.Original))
		default:
			f.Fix = "check it and delete it (it's a copy of your old " + Tilde(home, l.Original) + ")"
		}
		c.add(f)
	}
	if o.OriginalsCount > 0 {
		c.add(Finding{Status: StatusInfo, Kind: KindOriginals, Path: Tilde(home, o.OriginalsPath),
			Message: fmt.Sprintf("%d files and skills quiver import replaced are kept", o.OriginalsCount),
			Fix:     "quiver unenroll --restore puts them back"})
	}
	return c
}

// planWritesTarget reports whether the plan has a change that writes (or errors) for target: for a retire, that
// target has to be applied and error-free first.
func planWritesTarget(p *apply.Plan, target string) bool {
	for _, ch := range p.Changes {
		if ch.Target == target && (ch.Action.Writes() || ch.Action == apply.ActionError) {
			return true
		}
	}
	return false
}

// toolName names an instructions target in a sentence ("Claude Code", "OpenCode", "Codex").
func toolName(target string) string {
	switch target {
	case manifest.TargetClaudeCode:
		return "Claude Code"
	case manifest.TargetOpenCode:
		return "OpenCode"
	case manifest.TargetCodex:
		return "Codex"
	}
	return target
}
