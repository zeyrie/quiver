package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/machine"
)

// changeJSON is one planned change in --json output.
type changeJSON struct {
	Action            apply.Action `json:"action"`
	Target            string       `json:"target"`
	Kind              apply.Kind   `json:"kind"`
	Path              string       `json:"path"`
	KeyPath           string       `json:"key_path,omitempty"`
	Label             string       `json:"label,omitempty"`
	Recreated         bool         `json:"recreated,omitempty"`
	NeedsConfirmation bool         `json:"needs_confirmation,omitempty"`
	Error             string       `json:"error,omitempty"`
	Note              string       `json:"note,omitempty"`
}

func toChangeJSON(c apply.Change) changeJSON {
	j := changeJSON{
		Action: c.Action, Target: c.Target, Kind: c.Item.Kind, Path: c.Item.Path, KeyPath: c.Item.KeyPath,
		Label: c.Item.Label, Recreated: c.Recreated, NeedsConfirmation: c.NeedsConfirm,
	}
	if c.Err != nil {
		j.Error = c.Err.Error()
	}
	return j
}

func planJSON(p *apply.Plan) []changeJSON {
	out := []changeJSON{}
	for _, c := range p.Changes {
		if c.Action == apply.ActionNone {
			continue
		}
		out = append(out, toChangeJSON(c))
	}
	return out
}

// explain is the plain-sentence suffix for an action in a plan.
func explain(c apply.Change) string {
	switch c.Action {
	case apply.ActionCreate:
		if c.Recreated {
			return "it was deleted outside quiver; recreating it"
		}
	case apply.ActionDrift:
		return "edited locally; your edit is kept (quiver doctor can push or discard it)"
	case apply.ActionConflict:
		return "edited locally and changed on the server; your version will be backed up and replaced"
	case apply.ActionAdopt:
		if c.NeedsConfirm {
			return "already exists and isn't managed by quiver; it will be backed up and replaced only if you confirm"
		}
		return "already exists; it will be backed up and replaced"
	case apply.ActionRemove:
		return "no longer in your profile; it will be backed up and removed"
	case apply.ActionRecord:
		return "already up to date; recording it"
	case apply.ActionForget:
		if c.Note != "" {
			return "no longer in your profile; " + c.Note
		}
		return "no longer in your profile and already gone"
	case apply.ActionLeave:
		return c.Note
	case apply.ActionError:
		return c.Err.Error()
	}
	return ""
}

// printPlan prints the plan as sentences, grouping items with the same label (a skill's files) into one line.
func (a *app) printPlan(p *apply.Plan) {
	type group struct {
		action apply.Action
		target string
		label  string
		first  apply.Change
		n      int
	}
	var groups []*group
	byKey := map[string]*group{}
	for _, c := range p.Changes {
		if c.Action == apply.ActionNone || c.Action == apply.ActionRecord || c.Action == apply.ActionForget {
			continue
		}
		if c.Item.Label != "" && c.Action != apply.ActionError && c.Action != apply.ActionDrift && c.Action != apply.ActionConflict {
			k := string(c.Action) + "\x00" + c.Target + "\x00" + c.Item.Label
			if g, ok := byKey[k]; ok {
				g.n++
				continue
			}
			g := &group{action: c.Action, target: c.Target, label: c.Item.Label, first: c, n: 1}
			byKey[k] = g
			groups = append(groups, g)
			continue
		}
		groups = append(groups, &group{action: c.Action, target: c.Target, first: c, n: 1})
	}
	counts := p.Count()
	if len(groups) == 0 {
		a.say("Nothing to change (revision %d).", p.Revision)
		if counts[apply.ActionRecord]+counts[apply.ActionForget] > 0 {
			a.say("%d items already match and will just be recorded.", counts[apply.ActionRecord]+counts[apply.ActionForget])
		}
		return
	}
	a.say("Plan for revision %d:", p.Revision)
	for _, g := range groups {
		what := g.first.Item.Describe(a.home())
		if g.label != "" {
			what = g.label
			if g.n > 1 {
				what += fmt.Sprintf(" (%d items)", g.n)
			}
		}
		line := fmt.Sprintf("  %-8s %s [%s]", g.action, what, g.target)
		if e := explain(g.first); e != "" {
			line += ": " + e
		}
		a.say("%s", line)
	}
	if n := counts[apply.ActionRecord] + counts[apply.ActionForget]; n > 0 {
		a.say("%d more items already match and will just be recorded.", n)
	}
}

// printResult summarises an apply in sentences.
func (a *app) printResult(res *apply.Result) {
	home := a.home()
	applied := res.Applied()
	if len(applied) == 0 {
		a.say("No files changed.")
	} else {
		a.say("Applied %d changes.", len(applied))
	}
	if d := res.Drift(); len(d) > 0 {
		a.say("Kept %d local edits that differ from your profile (local drift):", len(d))
		for _, o := range d {
			a.say("  %s", o.Change.Item.Describe(home))
		}
	}
	if c := res.Conflicts(); len(c) > 0 {
		a.say("Replaced %d locally edited items with the new version from the server (conflicts):", len(c))
		for _, o := range c {
			a.say("  %s", o.Change.Item.Describe(home))
		}
	}
	if s := res.Skipped(); len(s) > 0 {
		a.say("Left %d existing items alone because they aren't managed by quiver yet (run sync again without --yes, or with --adopt, to replace them):", len(s))
		for _, o := range s {
			a.say("  %s", o.Change.Item.Describe(home))
		}
	}
	for _, o := range res.Outcomes {
		if o.Note != "" && o.Done && o.Change.Action == apply.ActionRemove {
			a.say("  %s: %s", o.Change.Item.Describe(home), o.Note)
		}
	}
	if res.BackupDir != "" {
		a.say("Backed up the files it replaced or removed to %s.", apply.Tilde(home, res.BackupDir))
	}
	if errs := res.Errors(); len(errs) > 0 {
		a.warn("%d items failed:", len(errs))
		for _, o := range errs {
			a.warn("  %v", o.Err)
		}
	}
}

func resultJSON(res *apply.Result) map[string]any {
	conv := func(os []apply.Outcome) []changeJSON {
		out := []changeJSON{}
		for _, o := range os {
			j := toChangeJSON(o.Change)
			j.Note = o.Note
			if o.Err != nil {
				j.Error = o.Err.Error()
			}
			out = append(out, j)
		}
		return out
	}
	return map[string]any{
		"applied_revision": res.AppliedRevision,
		"applied":          conv(res.Applied()),
		"drift":            conv(res.Drift()),
		"conflicts":        conv(res.Conflicts()),
		"skipped":          conv(res.Skipped()),
		"errors":           conv(res.Errors()),
		"backup_dir":       res.BackupDir,
	}
}

func (a *app) sayManifestSource(f *machine.Fetched) {
	switch f.Source {
	case machine.SourceServer:
		a.say("Fetched revision %d of profile %q from the server.", f.Manifest.Revision, f.Manifest.Profile)
	case machine.SourceNotModified:
		a.say("Profile %q is at revision %d, same as last time.", f.Manifest.Profile, f.Manifest.Revision)
	case machine.SourceCache:
		a.warn("The server can't be reached (%v).", f.OfflineErr)
		a.say("Using the manifest cached at %s (revision %d); nothing will be reported to the server.", when(f.FetchedAt), f.Manifest.Revision)
	}
	if f.Downloaded > 0 {
		a.say("Downloaded %d new blobs.", f.Downloaded)
	}
}

func when(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Local().Format("2006-01-02 15:04")
}

func sortedKeys(m map[apply.Action]int) []string {
	var out []string
	for k := range m {
		out = append(out, string(k))
	}
	sort.Strings(out)
	return out
}

func pendingSummary(p *apply.Plan) string {
	counts := p.Count()
	var parts []string
	for _, k := range sortedKeys(counts) {
		a := apply.Action(k)
		if a == apply.ActionNone {
			continue
		}
		parts = append(parts, fmt.Sprintf("%d %s", counts[a], a))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}
