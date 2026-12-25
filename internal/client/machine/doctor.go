package machine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zeyrie/quiver/internal/client/api"
	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/config"
	"github.com/zeyrie/quiver/internal/client/doctor"
	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/version"
)

// DoctorOptions control `quiver doctor`.
type DoctorOptions struct {
	Fix      bool // run the fixes, then check again
	NoReport bool // don't send the report
}

// DoctorResult is what `quiver doctor` found.
type DoctorResult struct {
	Source          ManifestSource
	FetchedAt       time.Time
	OfflineErr      error
	Offline         bool
	Profile         string
	Revision        int64 // the manifest checked against
	AppliedRevision int64 // from state.json
	Checks          []doctor.Check
	Fixed           []doctor.Fixed
	FixErrors       []string
	Reported        bool
	ReportErr       error
	LocalSkills     []string // unmanaged skill IDs, for the report
}

// Problems counts findings with status problem.
func (r *DoctorResult) Problems() int { return r.count(doctor.StatusProblem) }

// Warnings counts findings with status warn.
func (r *DoctorResult) Warnings() int { return r.count(doctor.StatusWarn) }

func (r *DoctorResult) count(st doctor.Status) int {
	n := 0
	for _, c := range r.Checks {
		for _, f := range c.Findings {
			if f.Status == st {
				n++
			}
		}
	}
	return n
}

// Status is the worst status of all checks: ok, warn or problem (info never raises it).
func (r *DoctorResult) Status() doctor.Status { return doctor.Worst(r.Checks) }

// ExitCode is 1 when there is at least one problem finding, 0 otherwise (errors are returned, exit 2).
func (r *DoctorResult) ExitCode() int {
	if r.Problems() > 0 {
		return 1
	}
	return 0
}

// msgSyncRunning goes into fix_errors when the lock is held for --fix.
const msgSyncRunning = "a sync is running; run quiver doctor --fix again when it's done"

// Doctor checks the machine: the server and manifest (read-only fetch), the engine's plan, skills, Codex's
// override, import leftovers, permissions, plain-text secrets and the sync lock. With Fix it runs the fixes
// first (under the lock), then checks again and reports what it did. Without Fix it writes nothing of the
// user's and changes no permission: the only writes are the fetch's own cache files (manifest.json and the
// blob cache). It reports the result to the server unless offline or NoReport.
func (d *Deps) Doctor(ctx context.Context, o DoctorOptions) (*DoctorResult, error) {
	// Load the enrollment first: not enrolled or a missing token is an error.
	if _, _, err := d.loadEnrollment(); err != nil {
		return nil, err
	}
	f, err := d.fetch(ctx, false)
	if err != nil {
		return nil, err
	}
	res := &DoctorResult{
		Source: f.Source, FetchedAt: f.FetchedAt, OfflineErr: f.OfflineErr,
		Offline: f.Source == SourceCache,
		Profile: f.Manifest.Profile, Revision: f.Manifest.Revision,
		Fixed: []doctor.Fixed{}, FixErrors: []string{}, LocalSkills: []string{},
	}
	if o.Fix {
		unlock, err := d.lockOnly()
		switch {
		case errors.Is(err, fsx.ErrLocked):
			// No fixes; check anyway: a sync is running, results may change.
			res.FixErrors = append(res.FixErrors, msgSyncRunning)
			res.Checks, res.LocalSkills, err = d.checks(ctx, f)
		case err != nil:
			return nil, err
		default:
			defer unlock()
			res.Checks, res.LocalSkills, res.Fixed, res.FixErrors, err = d.fixAndCheck(ctx, f)
		}
		if err != nil {
			return nil, err
		}
	} else {
		res.Checks, res.LocalSkills, err = d.checks(ctx, f)
		if err != nil {
			return nil, err
		}
	}
	if st, err := apply.LoadState(d.Paths.StateFile()); err == nil {
		res.AppliedRevision = st.AppliedRevision
	}
	if !res.Offline && !o.NoReport {
		rep := doctorReport(res, res.LocalSkills)
		shortenHome(&rep, d.Paths.Home)
		boundReport(&rep)
		if err := f.client.SendReport(ctx, rep); err != nil {
			if errors.Is(err, api.ErrMachineRevoked) {
				return nil, d.revoked(ctx, err)
			}
			res.ReportErr = err
		} else {
			res.Reported = true
		}
	}
	return res, nil
}

// checks plans for f (read-only) and runs every check, returning them with the unmanaged skill IDs.
func (d *Deps) checks(ctx context.Context, f *Fetched) ([]doctor.Check, []string, error) {
	_, plan, err := d.Plan(ctx, f, PlanOptions{})
	if err != nil {
		return nil, nil, err
	}
	return d.checksWith(ctx, f, plan)
}

// checksWith builds every check from the plan (made with e) and what is on disk, in order. It also returns
// the unmanaged skill IDs (valid, sorted, unique) from the skill scan it already ran, for the report.
func (d *Deps) checksWith(_ context.Context, f *Fetched, plan *apply.Plan) ([]doctor.Check, []string, error) {
	home := d.Paths.Home
	tp := targetkit.For(d.Paths)
	decisions, err := d.Decisions(f.Manifest)
	if err != nil {
		return nil, nil, err
	}
	installed := map[string]bool{}
	active := map[string]bool{}
	for _, dec := range decisions {
		installed[dec.Name] = dec.Installed
		active[dec.Name] = dec.Active
	}

	var checks []doctor.Check
	// server: reachable, or offline against the cached manifest.
	if f.Source == SourceCache {
		msg := fmt.Sprintf("can't reach the server: %v; checked against the manifest cached at %s, revision %d; nothing reported",
			f.OfflineErr, when(f.FetchedAt), f.Manifest.Revision)
		checks = append(checks, doctor.ServerCheck(false, msg))
	} else {
		checks = append(checks, doctor.ServerCheck(true, ""))
	}

	// managed: from the read-only plan.
	checks = append(checks, doctor.ManagedCheck(home, plan))

	// duplicate_skills and unmanaged_skills. The same scan gives the report's local_skills IDs (valid, sorted,
	// unique: Skills lists Local sorted by ID).
	sr, err := doctor.Skills(tp, d.Paths, installed)
	if err != nil {
		return nil, nil, err
	}
	checks = append(checks, doctor.DuplicateSkillsCheck(home, sr.Duplicates))
	checks = append(checks, doctor.UnmanagedSkillsCheck(sr.Local))
	localSkills := make([]string, 0, len(sr.Local))
	for _, l := range sr.Local {
		localSkills = append(localSkills, l.ID)
	}

	// codex_override.
	_, overrideErr := os.Lstat(filepath.Join(tp.CodexDir(), "AGENTS.override.md"))
	checks = append(checks, doctor.CodexOverrideCheck(home, overrideErr == nil, active[manifest.TargetCodex]))

	// import.
	checks = append(checks, d.importCheck(home, plan))

	// permissions: check quiver's own files and directories.
	permIssues, err := doctor.CheckPerms(d.Paths)
	if err != nil {
		return nil, nil, err
	}
	checks = append(checks, doctor.PermissionsCheck(home, permIssues))

	// secrets: scan the agent config files.
	found, problems := doctor.ScanSecrets(doctor.ConfigFiles(tp))
	checks = append(checks, doctor.SecretsCheck(home, found, problems))

	// lock: is a sync running now? Never creates sync.lock.
	held, err := d.lockHeld()
	if err != nil {
		return nil, nil, err
	}
	checks = append(checks, doctor.LockCheck(held))
	return checks, localSkills, nil
}

// importCheck builds the import check from import.json (read without clearing a foreign journal), the
// restore record, the pending takeover, the retire leftovers and the plan.
func (d *Deps) importCheck(home string, plan *apply.Plan) doctor.Check {
	opts := doctor.ImportOptions{
		JournalPath:   filepath.Join(d.Paths.StateDir, importer.JournalFile),
		OriginalsPath: filepath.Join(d.Paths.StateDir, importer.OriginalsFile),
		Plan:          plan,
	}
	cfg, err := config.Load(d.Paths.ConfigFile())
	if err != nil && !errors.Is(err, config.ErrNotFound) {
		return doctor.ImportCheck(home, opts)
	}
	j, cleared, err := importer.LoadJournal(d.Paths.StateDir, importer.Binding{Server: cfg.ServerURL, Account: cfg.Account, MachineID: cfg.MachineID})
	if err != nil {
		return doctor.ImportCheck(home, opts) // a damaged journal: not readable here
	}
	opts.StaleJournal = cleared
	if !cleared {
		opts.Pending = j.Pending
		opts.Kept = j.Kept
	}
	if orig, err := importer.LoadOriginals(d.Paths.StateDir); err == nil {
		opts.OriginalsCount = len(orig.Items)
	}
	dirs := doctor.LeftoverDirs(targetkit.For(d.Paths))
	if opts.Pending != nil {
		dirs = doctor.AddLeftoverParents(dirs, opts.Pending.Retire)
	}
	if leftovers, err := doctor.Leftovers(dirs); err == nil {
		opts.Leftovers = leftovers
	}
	return doctor.ImportCheck(home, opts)
}

// fixAndCheck runs the checks, the fixes under the lock, then the checks again; it returns the final checks
// (with their unmanaged skill IDs) and what the fixes did.
func (d *Deps) fixAndCheck(ctx context.Context, f *Fetched) (checks []doctor.Check, localSkills []string, fixed []doctor.Fixed, fixErrs []string, err error) {
	checks, _, err = d.checks(ctx, f)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	fixed, fixErrs, err = d.doctorFix(ctx, f, checks)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	checks, localSkills, err = d.checks(ctx, f)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return checks, localSkills, fixed, fixErrs, nil
}

// doctorFix repairs what doctor can, under the sync lock (the caller holds it): missing items deleted outside
// quiver that quiver wrote as they are now, loose permissions on quiver's own files, interrupted retires of a
// pending import, and journal tidy-up. It never touches drift, conflicts, adopts, user files, keys and blocks
// in user files, duplicate skills, unmanaged skills, AGENTS.override.md or config files with secrets.
// checks are the first check's (for the permission findings); the plan is made again under the lock.
func (d *Deps) doctorFix(ctx context.Context, f *Fetched, checks []doctor.Check) ([]doctor.Fixed, []string, error) {
	home := d.Paths.Home
	fixed := []doctor.Fixed{}
	var fixErrs []string

	// 1. Plan again, with a fresh engine and the same Fetched. Repair and RecoverRetires use this engine, whose
	//    Plan just set its roots and editors.
	e := d.engine()
	plan, err := d.planWith(ctx, e, f, PlanOptions{})
	if err != nil {
		return nil, nil, err
	}

	// 2. Missing items: put back exactly what quiver wrote (Action create, Recreated, RecreatesAsWritten).
	res, err := e.Repair(ctx, plan, apply.Change.RecreatesAsWritten)
	if err != nil {
		return nil, nil, err
	}
	for _, o := range res.Outcomes {
		switch {
		case o.Err != nil:
			fixErrs = append(fixErrs, fmt.Sprintf("couldn't recreate %s: %v", apply.Tilde(home, o.Change.Item.Path), o.Err))
		case o.Done:
			fixed = append(fixed, doctor.Fixed{Path: apply.Tilde(home, o.Change.Item.Path), Message: "recreated"})
		}
	}

	// 3. Permissions: the first check's list (tilde'd back to absolute paths). Each path is re-stat'ed: one
	// that is fine already (Repair's state.json save tightened state.json) counts as fixed; FixPerms skips
	// symlinks and fixes the rest.
	var perms []doctor.PermIssue
	for _, c := range checks {
		if c.Name != doctor.CheckPermissions {
			continue
		}
		for _, fn := range c.Findings {
			if fn.Kind != doctor.KindPermissions || fn.Path == "" {
				continue
			}
			abs := untild(home, fn.Path)
			fi, lerr := os.Lstat(abs)
			if lerr != nil || fi.Mode()&os.ModeSymlink != 0 {
				continue
			}
			isDir := fi.IsDir()
			want := os.FileMode(0o600)
			if isDir {
				want = 0o700
			}
			perms = append(perms, doctor.PermIssue{Path: abs, Mode: fi.Mode().Perm(), Want: want, Dir: isDir})
		}
	}
	_, permErrs := doctor.FixPerms(perms)
	for _, pe := range permErrs {
		fixErrs = append(fixErrs, fmt.Sprintf("couldn't tighten permissions: %v", pe))
	}
	// What is fine now was loosened at check time and is fixed (by FixPerms, or by Repair's own state save).
	fixedPerm := map[string]bool{}
	for _, is := range perms {
		fi, lerr := os.Lstat(is.Path)
		if lerr != nil || fi.Mode()&os.ModeSymlink != 0 || fi.Mode().Perm()&0o077 != 0 {
			continue
		}
		if fixedPerm[is.Path] {
			continue
		}
		fixedPerm[is.Path] = true
		fixed = append(fixed, doctor.Fixed{Path: apply.Tilde(home, is.Path), Message: "tightened to " + fmt.Sprintf("%04o", is.Want.Perm())})
	}

	// 4. Import leftovers: finish interrupted retires of the pending takeover whose replacing target has nothing
	// left to write in the plan; drop kept entries whose path is gone; remove a journal of another enrollment.
	fixErrs = append(fixErrs, d.fixJournal(ctx, f, e, plan, &fixed)...)
	return fixed, fixErrs, nil
}

// fixJournal does step 4: finishes an interrupted retire of a pending takeover (when the plan has nothing to
// write or error for its replacing target), then drops kept retirements whose path is gone and removes a
// journal belonging to another enrollment.
func (d *Deps) fixJournal(ctx context.Context, f *Fetched, e *apply.Engine, plan *apply.Plan, fixed *[]doctor.Fixed) []string {
	home := d.Paths.Home
	var fixErrs []string
	cfg, err := config.Load(d.Paths.ConfigFile())
	if err != nil && !errors.Is(err, config.ErrNotFound) {
		return fixErrs
	}
	j, cleared, err := importer.LoadJournal(d.Paths.StateDir, importer.Binding{Server: cfg.ServerURL, Account: cfg.Account, MachineID: cfg.MachineID})
	if err != nil {
		return fixErrs
	}
	if cleared {
		if err := importer.RemoveJournal(d.Paths.StateDir); err != nil {
			fixErrs = append(fixErrs, fmt.Sprintf("couldn't remove import.json of another enrollment: %v", err))
		} else {
			*fixed = append(*fixed, doctor.Fixed{Path: apply.Tilde(home, filepath.Join(d.Paths.StateDir, importer.JournalFile)), Message: "removed import.json of another enrollment"})
		}
		return fixErrs
	}
	changed := false
	// Interrupted retires of the pending takeover.
	if j.Pending != nil && len(j.Pending.Retire) > 0 {
		originals, err := d.Originals()
		if err != nil {
			return append(fixErrs, fmt.Sprintf("couldn't read originals.json: %v", err))
		}
		env := apply.Env{Paths: d.Paths, Manifest: f.Manifest, Blobs: d.blobs()}
		var todo []importer.RetireEntry
		for _, re := range j.Pending.Retire {
			if planWritesTarget(plan, re.ReplacedBy) {
				continue
			}
			todo = append(todo, re)
		}
		if len(todo) > 0 {
			sub := &importer.Takeover{Profile: j.Pending.Profile, Retire: todo}
			rs := sub.Retirements(d.retirementFuncs(env, originals))
			out, err := e.RecoverRetires(ctx, rs)
			if err != nil {
				return append(fixErrs, fmt.Sprintf("finishing an interrupted retire: %v", err))
			}
			recovered := map[string]bool{}
			for _, o := range out {
				p := apply.Tilde(home, o.Change.Item.Path)
				switch {
				case o.Err != nil:
					fixErrs = append(fixErrs, fmt.Sprintf("couldn't finish the interrupted retire of %s: %v", p, o.Err))
				case o.Done:
					recovered[filepath.Clean(o.Change.Item.Path)] = true
					msg := "finished an interrupted retire"
					if o.Note != "" {
						msg = o.Note
					}
					*fixed = append(*fixed, doctor.Fixed{Path: p, Message: msg})
				}
			}
			if len(recovered) > 0 {
				var left []importer.RetireEntry
				for _, re := range j.Pending.Retire {
					if !recovered[filepath.Clean(re.Path)] {
						left = append(left, re)
					}
				}
				j.Pending.Retire = left
				if len(j.Pending.Adopt) == 0 && len(j.Pending.Retire) == 0 {
					j.Pending = nil
				}
				changed = true
			}
		}
	}
	// Drop kept retirements whose path is gone.
	if len(j.Kept) > 0 {
		var left []importer.RetireEntry
		dropped := 0
		for _, e := range j.Kept {
			if _, err := os.Lstat(e.Path); errors.Is(err, os.ErrNotExist) {
				dropped++
				continue
			}
			left = append(left, e)
		}
		if dropped > 0 {
			j.Kept = left
			changed = true
			word := "entries"
			if dropped == 1 {
				word = "entry"
			}
			*fixed = append(*fixed, doctor.Fixed{Path: apply.Tilde(home, filepath.Join(d.Paths.StateDir, importer.JournalFile)),
				Message: fmt.Sprintf("dropped %d kept retirement %s that's gone from import.json", dropped, word)})
		}
	}
	if changed {
		if err := j.Save(d.Paths.StateDir); err != nil {
			fixErrs = append(fixErrs, fmt.Sprintf("couldn't save import.json: %v", err))
		}
	}
	return fixErrs
}

// planWritesTarget reports whether the plan has a change that writes (or errors) for target.
func planWritesTarget(plan *apply.Plan, target string) bool {
	for _, c := range plan.Changes {
		if c.Target == target && (c.Action.Writes() || c.Action == apply.ActionError) {
			return true
		}
	}
	return false
}

// when formats a time for sentences, as the CLI does.
func when(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Local().Format("2006-01-02 15:04")
}

// untild turns a ~/… path back into an absolute path under home.
func untild(home, p string) string {
	if p == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return p
}

// doctorReport maps the result to the report body (the plain-text secret count is the number only; no paths, no
// key paths of secrets). localSkills are the unmanaged skill IDs.
func doctorReport(res *DoctorResult, localSkills []string) api.Report {
	rep := api.Report{
		AppliedRevision: res.AppliedRevision,
		CLIVersion:      version.Version,
		LocalSkills:     localSkills,
		Doctor: api.ReportDoctor{
			Drift: []api.ReportItem{}, Conflicts: []api.ReportItem{}, Skipped: []api.ReportItem{}, Errors: []api.ReportItem{},
		},
	}
	secrets := 0
	for _, c := range res.Checks {
		for _, f := range c.Findings {
			item := api.ReportItem{Target: f.Target, Kind: f.Kind, Path: f.Path, KeyPath: f.KeyPath, Message: f.Message}
			if f.ItemKind != "" {
				item.Kind = f.ItemKind // plan items report the item kind (as sync's buildReport does)
			}
			switch {
			case c.Name == doctor.CheckManaged && f.Kind == doctor.KindDrift:
				rep.Doctor.Drift = append(rep.Doctor.Drift, item)
			case c.Name == doctor.CheckManaged && f.Kind == doctor.KindConflict:
				rep.Doctor.Conflicts = append(rep.Doctor.Conflicts, item)
			case c.Name == doctor.CheckManaged && f.Kind == doctor.KindAdopt:
				rep.Doctor.Skipped = append(rep.Doctor.Skipped, item)
			case f.Kind == doctor.KindPlainTextSecret:
				secrets++
			case f.Status == doctor.StatusProblem:
				rep.Doctor.Errors = append(rep.Doctor.Errors, item)
			}
		}
	}
	rep.Doctor.PlainTextSecrets = &secrets
	return rep
}

// Report limits: the server's (docs/04, "POST /api/v1/machines/me/report", and
// internal/domain/machines/report.go: at most 200 items per list and 500 local skills; the byte limits of
// ReportItem). The CLI keeps its own copy so it never imports the server's domain package.
const (
	maxReportItems     = 200
	maxLocalSkills     = 500
	maxItemTarget      = 64
	maxItemKind        = 64
	maxItemPath        = 1024
	maxItemKeyPath     = 512
	maxItemMessage     = 1024
	maxLocalSkillBytes = 64
)

// boundReport caps a report to what the server accepts: at most 200 items per list (keeps the first 200 in
// order), byte limits on a rune boundary, control and format characters replaced with "?" in the single-line
// fields (target, kind, path, key_path, local_skills; also the replacement character there), and at most 500
// local skills. Messages may hold line breaks and tabs; other control and format characters become "?".
func boundReport(r *api.Report) {
	bounded := func(items []api.ReportItem) []api.ReportItem {
		if len(items) > maxReportItems {
			items = items[:maxReportItems]
		}
		for i := range items {
			items[i].Target = singleLine(items[i].Target, maxItemTarget)
			items[i].Kind = singleLine(items[i].Kind, maxItemKind)
			items[i].Path = singleLine(items[i].Path, maxItemPath)
			items[i].KeyPath = singleLine(items[i].KeyPath, maxItemKeyPath)
			items[i].Message = multiLine(items[i].Message, maxItemMessage)
		}
		return items
	}
	r.Doctor.Drift = bounded(r.Doctor.Drift)
	r.Doctor.Conflicts = bounded(r.Doctor.Conflicts)
	r.Doctor.Skipped = bounded(r.Doctor.Skipped)
	r.Doctor.Errors = bounded(r.Doctor.Errors)
	if len(r.LocalSkills) > maxLocalSkills {
		r.LocalSkills = r.LocalSkills[:maxLocalSkills]
	}
	for i, s := range r.LocalSkills {
		r.LocalSkills[i] = singleLine(s, maxLocalSkillBytes)
	}
	r.CLIVersion = singleLine(r.CLIVersion, 64)
}

// shortenHome replaces the home directory prefix (d.Paths.Home and its real path, when home is a symlink)
// with ~ in every report item's message, path and key path: a report never carries the user's home path.
// It runs before boundReport, so the byte limits cover the shortened text.
func shortenHome(r *api.Report, home string) {
	if home == "" {
		return
	}
	prefixes := []string{strings.TrimRight(home, string(filepath.Separator))}
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		resolved = strings.TrimRight(resolved, string(filepath.Separator))
		if resolved != "" && resolved != prefixes[0] {
			prefixes = append([]string{resolved}, prefixes...)
		}
	}
	shorten := func(s string) string {
		for _, p := range prefixes {
			if p == "" {
				continue
			}
			s = strings.ReplaceAll(s, p+string(filepath.Separator), "~/")
			if s == p {
				s = "~"
			}
		}
		return s
	}
	for _, list := range [][]api.ReportItem{r.Doctor.Drift, r.Doctor.Conflicts, r.Doctor.Skipped, r.Doctor.Errors} {
		for i := range list {
			list[i].Path = shorten(list[i].Path)
			list[i].KeyPath = shorten(list[i].KeyPath)
			list[i].Message = shorten(list[i].Message)
		}
	}
}

// singleLine truncates s to at most n bytes and replaces control and format characters (and the replacement
// character U+FFFD, which the server's validText also refuses) with "?".
func singleLine(s string, n int) string {
	s = truncateRunes(strings.ToValidUTF8(s, "?"), n)
	return strings.Map(func(r rune) rune {
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return '?'
		}
		return r
	}, s)
}

// multiLine truncates s to at most n bytes and replaces control and format characters other than line breaks
// and tabs with "?".
func multiLine(s string, n int) string {
	s = truncateRunes(strings.ToValidUTF8(s, ""), n)
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return '?'
		}
		return r
	}, s)
}

// truncateRunes cuts s to at most n bytes without splitting a multi-byte rune.
func truncateRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
