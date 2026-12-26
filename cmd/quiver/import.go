package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zeyrie/quiver/internal/client/api"
	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/machine"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/textdiff"
)

type importFlags struct {
	dryRun, yes, noSync, noBrowser bool
	profile                        string
	prefer                         []string
}

func (a *app) importCmd() *cobra.Command {
	var fl importFlags
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Adopt the skills and instructions already on this machine",
		Long: "Finds the skills in every agent tool's skill directory and the global instructions files, uploads them to " +
			"your library (after you approve the upload in the console), puts them in a new profile, moves this " +
			"machine to it and then lets sync replace the originals with quiver's managed files (backed up first).",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return a.runImport(cmd.Context(), fl) },
	}
	cmd.Flags().BoolVar(&fl.dryRun, "dry-run", false, "show what would be imported without uploading or changing anything")
	cmd.Flags().BoolVarP(&fl.yes, "yes", "y", false, "don't ask: use --profile and --prefer, upload, and switch over to the managed files")
	cmd.Flags().BoolVar(&fl.noSync, "no-sync", false, "upload only; leave the local files until the next quiver sync")
	cmd.Flags().BoolVar(&fl.noBrowser, "no-browser", false, "don't open the approval page in a browser")
	cmd.Flags().StringVar(&fl.profile, "profile", "", "name of the new profile import creates (default: asked, suggesting this machine's hostname; not main, which every account has already)")
	cmd.Flags().StringSliceVar(&fl.prefer, "prefer", nil, "for a skill whose copies differ, keep the one in the first of these that has one: "+
		strings.Join(importer.PreferValues, ", ")+" (repeat or comma-separate)")
	return cmd
}

func (a *app) runImport(ctx context.Context, fl importFlags) error {
	for _, p := range fl.prefer {
		if !importer.ValidPrefer(p) {
			return fmt.Errorf("--prefer %q: use %s", p, strings.Join(importer.PreferValues, ", "))
		}
	}
	if fl.profile != "" && !manifest.ValidSkillID(fl.profile) {
		return fmt.Errorf("--profile %q: a profile name is lowercase letters, digits and single hyphens", fl.profile)
	}
	d, err := a.deps()
	if err != nil {
		return err
	}
	a.warnOpenCodeOutsideHome(d.Paths)
	plan, err := d.ImportPlan()
	if err != nil {
		return err
	}
	host, _ := a.hostname()
	suggested := fl.profile
	if suggested == "" {
		suggested = importer.SuggestProfile(host)
	}
	journal, err := d.Journal()
	if err != nil {
		return err
	}

	if fl.dryRun {
		if a.jsonOut {
			a.printJSON(map[string]any{"dry_run": true, "import": importJSON(plan, nil, suggested)})
			return nil
		}
		a.printImportPlan(plan, nil, suggested)
		if journal.Pending != nil {
			a.say("An earlier import is waiting to switch over to profile %s; run quiver sync to finish it.", journal.Pending.Profile)
		}
		a.say("Dry run: nothing was uploaded or changed.")
		return nil
	}

	if plan.Empty() {
		if a.jsonOut {
			a.printJSON(map[string]any{"import": importJSON(plan, nil, suggested), "uploaded": false})
			return nil
		}
		a.printImportPlan(plan, nil, "")
		a.say("Nothing to import.")
		return nil
	}
	interactive := a.isTTY() && !fl.yes && !a.jsonOut
	if !interactive && !fl.yes {
		return errors.New("quiver import asks questions, and can't here (not a terminal, or --json); run it with --yes, --profile and, if copies of a skill differ, --prefer")
	}
	unlock, err := d.Lock()
	if err != nil {
		return err
	}
	defer unlock()

	// Answers that need no server first: the profile name, and (without a terminal) that --prefer settles every
	// conflict, so nothing is asked of the console in vain.
	profile := fl.profile
	if !a.jsonOut {
		a.printImportPlan(plan, nil, "")
	}
	if profile == "" {
		if !interactive {
			profile = suggested
		} else if profile, err = a.askProfile(suggested); err != nil {
			return err
		}
	}
	if !interactive {
		if bad := unresolved(plan, nil, fl.prefer); len(bad) > 0 {
			return fmt.Errorf("copies of these skills differ: %s; choose with --prefer (%s), or run quiver import in a terminal", strings.Join(bad, ", "), strings.Join(importer.PreferValues, ", "))
		}
	}

	g, err := d.RequestGrant(ctx, machine.GrantOptions{
		Profile: profile, Wait: a.wait,
		OnCode: func(gs api.GrantStarted) { a.showGrantCode(ctx, gs, fl.noBrowser) },
	})
	if err != nil {
		return fmt.Errorf("getting approval to upload: %w", err)
	}
	defer func() {
		if err := g.Revoke(context.WithoutCancel(ctx)); err != nil {
			a.warn("Couldn't end the upload approval (it expires within an hour anyway): %v", err)
		}
	}()
	a.say("Approved.")

	lib, err := plan.FetchLibrary(ctx, g.Library)
	if err != nil {
		return err
	}
	decisions := map[string]importer.Decision{}
	var bad []string
	for _, grp := range plan.Skills.Groups {
		cands := plan.Candidates(grp, lib[grp.ID])
		if len(cands) < 2 {
			continue
		}
		if i, ok := importer.Prefer(cands, fl.prefer); ok {
			decisions[grp.ID] = importer.Decision{Candidate: i}
			continue
		}
		if !interactive {
			bad = append(bad, grp.ID)
			continue
		}
		dec, err := a.askConflict(grp.ID, cands)
		if err != nil {
			return err
		}
		decisions[grp.ID] = dec
	}
	if len(bad) > 0 {
		return fmt.Errorf("these skills differ from your library's versions: %s; choose with --prefer (library, or a tool), nothing was uploaded", strings.Join(bad, ", "))
	}

	up, err := plan.Upload(ctx, g.Library, importer.UploadInput{
		Library: lib, Decisions: decisions, Profile: profile, MachineID: g.MachineID,
		Message: "Imported from " + host, Journal: journal, SaveJournal: d.SaveJournal,
	})
	if err != nil {
		return fmt.Errorf("%w; nothing on this machine was changed, and running quiver import again continues where this stopped", err)
	}
	takeover := plan.Takeover(profile, up)
	journal.Pending = takeover
	// A re-import takes over again what an earlier switch-over kept in place.
	retiring := make([]string, 0, len(takeover.Retire))
	for _, re := range takeover.Retire {
		retiring = append(retiring, re.Path)
	}
	journal.DropKept(retiring)
	if err := d.SaveJournal(journal); err != nil {
		return err
	}
	a.printUploaded(up)

	out := map[string]any{"import": importJSON(plan, lib, profile), "uploaded": uploadedJSON(up)}
	if fl.noSync {
		if a.jsonOut {
			a.printJSON(out)
		}
		a.say("Local files are unchanged. Run quiver sync to replace them with quiver's managed files (it asks first).")
		return nil
	}
	return a.importSwitchOver(ctx, d, takeover, fl.yes, out)
}

// importSwitchOver shows the sync plan with what import retires and, once confirmed, switches over.
func (a *app) importSwitchOver(ctx context.Context, d *machine.Deps, t *importer.Takeover, yes bool, out map[string]any) error {
	f, err := d.Fetch(ctx)
	if err != nil {
		return err
	}
	e, p, err := d.Plan(ctx, f, machine.PlanOptions{})
	if err != nil {
		return err
	}
	if !a.jsonOut {
		a.say("")
		a.say("Next, sync switches this machine over to profile %s:", t.Profile)
		a.printPlan(machine.WithoutDeferred(p, t))
		a.printRetire(t)
		a.say("Originals are backed up in %s first.", apply.Tilde(d.Paths.Home, d.Paths.Backups()))
	}
	if !yes {
		ok, err := a.confirm("Switch over now?")
		if err != nil {
			return err
		}
		if !ok {
			a.say("Nothing on this machine was changed. Run quiver sync when you're ready; it asks before replacing anything.")
			return nil
		}
	}
	sw, err := d.SwitchOver(ctx, f, e, p, t, apply.Options{AdoptConfirmed: true, AdoptOnly: t.AdoptOnly()})
	if err != nil {
		return err
	}
	return a.reportSwitchOver(sw, out)
}

// reportSwitchOver prints what the switch-over did. Retirements left in place are reported here once (they've
// left the pending takeover) with the duplicates warning; only failures make it an error.
func (a *app) reportSwitchOver(sw *machine.SwitchResult, out map[string]any) error {
	failed := len(sw.Sync.Result.Errors())
	for _, o := range sw.Retired {
		if o.Err != nil {
			failed++
		}
	}
	if a.jsonOut {
		if out == nil {
			out = map[string]any{}
		}
		out["retired"] = outcomesJSON(sw.Retired)
		out["sync"] = resultJSON(sw.Sync.Result)
		out["duplicates"] = nonNil(sw.Duplicates)
		out["pending"] = sw.Pending
		a.printJSON(out)
	} else {
		for _, o := range sw.Retired {
			switch {
			case o.Err != nil:
				a.say("  error    %v", o.Err)
			case !o.Done:
				a.say("  kept     %s: %s", o.Change.Item.Describe(a.home()), o.Note)
			default:
				a.say("  retired  %s", o.Change.Item.Describe(a.home()))
			}
		}
		a.printResult(sw.Sync.Result)
		if sw.Sync.Reported {
			a.say("Reported revision %d to the server.", sw.Sync.Result.AppliedRevision)
		}
	}
	for _, path := range sw.Duplicates {
		a.warn("%s now reads these instructions twice: quiver's and %s. Delete %s, or run quiver import again after undoing your edit.",
			toolForInstructions(path), apply.Tilde(a.home(), path), apply.Tilde(a.home(), path))
	}
	if failed > 0 {
		return fmt.Errorf("%d items didn't switch over; fix them and run quiver sync again", failed)
	}
	return nil
}

// toolForInstructions names the tool that reads an instructions file import kept.
func toolForInstructions(path string) string {
	switch {
	case strings.Contains(path, "/.claude/"):
		return "Claude Code"
	case strings.Contains(path, "/.codex/"):
		return "Codex"
	case strings.Contains(path, "opencode"):
		return "OpenCode"
	}
	return "Your tool"
}

// printRetire lists the paths import retires.
func (a *app) printRetire(t *importer.Takeover) {
	if len(t.Retire) == 0 {
		return
	}
	a.say("  retire (now managed by quiver):")
	for _, r := range t.Retire {
		a.say("    %s (%s)", apply.Tilde(a.home(), r.Path), r.Label)
	}
}

// unresolved lists the skill IDs whose copies differ and that prefer doesn't settle.
func unresolved(plan *importer.Plan, lib map[string]*importer.LibrarySkill, prefer []string) []string {
	var out []string
	for _, g := range plan.Skills.Groups {
		var l *importer.LibrarySkill
		if lib != nil {
			l = lib[g.ID]
		}
		cands := plan.Candidates(g, l)
		if len(cands) < 2 {
			continue
		}
		if _, ok := importer.Prefer(cands, prefer); !ok {
			out = append(out, g.ID)
		}
	}
	return out
}

// askProfile asks for the new profile's name.
func (a *app) askProfile(suggested string) (string, error) {
	for {
		ans, err := a.ask(fmt.Sprintf("Name of the new profile for this machine (import creates it; main exists already) [%s]: ", suggested))
		if err != nil {
			return "", err
		}
		if ans == "" {
			return suggested, nil
		}
		if manifest.ValidSkillID(ans) {
			return ans, nil
		}
		a.say("Use lowercase letters, digits and single hyphens, e.g. %s.", suggested)
	}
}

// askConflict shows a skill's differing versions with a diff and asks which to keep.
func (a *app) askConflict(id string, cands []importer.Candidate) (importer.Decision, error) {
	a.say("")
	a.say("Skill %s has %d different versions:", id, len(cands))
	for i, c := range cands {
		detail := ""
		if c.Variant >= 0 {
			detail = fmt.Sprintf(": %d files, %s", c.Files, size(c.Size))
		}
		a.say("  %d) %s%s", i+1, c.Label, detail)
	}
	for i := 1; i < len(cands); i++ {
		dt := textdiff.Unified(fmt.Sprintf("1/%s/SKILL.md", id), fmt.Sprintf("%d/%s/SKILL.md", i+1, id), cands[0].SkillMD, cands[i].SkillMD)
		if dt == "" {
			a.say("SKILL.md is the same in 1 and %d; other files differ.", i+1)
			continue
		}
		a.say("SKILL.md, 1 → %d:", i+1)
		_, _ = fmt.Fprint(a.stdout, dt)
	}
	for {
		ans, err := a.ask(fmt.Sprintf("Keep which one? [1-%d, s to skip this skill]: ", len(cands)))
		if err != nil {
			return importer.Decision{}, err
		}
		if ans == "s" || ans == "skip" {
			return importer.Decision{Skip: true}, nil
		}
		if n, err := strconv.Atoi(ans); err == nil && n >= 1 && n <= len(cands) {
			return importer.Decision{Candidate: n - 1}, nil
		}
	}
}

// ask reads one line from the terminal.
func (a *app) ask(question string) (string, error) {
	if !a.isTTY() {
		return "", errors.New("not running in a terminal, so quiver can't ask")
	}
	if a.in == nil {
		a.in = bufio.NewReader(a.stdin)
	}
	_, _ = fmt.Fprint(a.stdout, question)
	line, err := a.in.ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("no answer (end of input)")
	}
	return strings.TrimSpace(line), nil
}

// showGrantCode prints the grant's code and opens the approval page when it's safe to.
func (a *app) showGrantCode(ctx context.Context, gs api.GrantStarted, noBrowser bool) {
	open := gs.VerificationURIComplete
	if open == "" {
		if u, err := url.Parse(gs.VerificationURI); err == nil {
			q := u.Query()
			q.Set("code", gs.UserCode)
			u.RawQuery = q.Encode()
			open = u.String()
		}
	}
	if a.jsonOut {
		a.printJSON(map[string]string{"user_code": gs.UserCode, "verification_uri": gs.VerificationURI, "open": open})
	} else {
		a.say("")
		a.say("To let this machine upload to your library, approve it in the console: open %s", gs.VerificationURI)
		a.say("and check that it shows the code %s (profile %s).", gs.UserCode, gs.Grant.Profile)
	}
	server := ""
	if u, err := url.Parse(gs.VerificationURI); err == nil {
		server = u.Scheme + "://" + u.Host
	}
	if noBrowser || !a.isTTY() || !sameOrigin(server, open) {
		a.say("Waiting for approval…")
		return
	}
	if err := a.openBrowser(ctx, open); err == nil {
		a.say("Opened the page in your browser. Waiting for approval…")
	} else {
		a.say("Waiting for approval…")
	}
}

// printImportPlan prints what import found. lib adds what the library already has (nil in a dry run).
func (a *app) printImportPlan(plan *importer.Plan, lib map[string]*importer.LibrarySkill, profile string) {
	s := plan.Skills
	if len(s.Groups) == 0 {
		a.say("Skills: none to import.")
	} else {
		a.say("Skills:")
		for _, g := range s.Groups {
			var l *importer.LibrarySkill
			if lib != nil {
				l = lib[g.ID]
			}
			cands := plan.Candidates(g, l)
			switch {
			case len(cands) > 1:
				a.say("  conflict  %-28s %d different versions:", g.ID, len(cands))
				for i, c := range cands {
					a.say("              %d) %s", i+1, c.Label)
				}
			case len(g.Variants[0].Copies) > 1:
				a.say("  merged    %-28s %d identical copies: %s", g.ID, len(g.Variants[0].Copies), cands[0].Label)
			default:
				a.say("  new       %-28s %s", g.ID, cands[0].Label)
			}
		}
	}
	if len(s.External) > 0 {
		a.say("Linked by another tool or app (left where they are, not uploaded):")
		for _, e := range s.External {
			a.say("  %-6s %-28s %s → %s", e.Origin, e.ID, plan.Tilde(e.Path), plan.Tilde(e.Target))
		}
	}
	if len(s.Local) > 0 {
		a.say("Kept where they are (not uploaded, adopted or removed):")
		for _, l := range s.Local {
			a.say("  %-28s %s: %s", l.ID, plan.Tilde(l.Path), l.Reason)
		}
	}
	if len(s.Managed) > 0 {
		a.say("Already quiver's: %s.", plural(len(s.Managed), "skill link"))
	}
	if len(s.Ignored) > 0 {
		a.say("Left out of skills: %s.", strings.Join(s.Ignored, ", "))
	}

	if len(plan.Instructions) == 0 {
		a.say("Instructions: none to import.")
	} else {
		a.say("Instructions:")
		for _, f := range plan.Instructions {
			n := 0
			for _, fr := range plan.Fragments {
				for _, t := range fr.Tools {
					if t == f.Tool {
						n++
					}
				}
			}
			line := fmt.Sprintf("  %-12s %s: %s", f.Tool, plan.Tilde(f.Path), plural(n, "fragment"))
			if f.Note != "" {
				line += " (" + f.Note + ")"
			}
			a.say("%s", line)
		}
		a.say("  Fragments, in order:")
		for _, fr := range plan.Fragments {
			who := "all tools"
			if fr.Targets != nil {
				who = "only " + strings.Join(fr.Targets, ", ")
			}
			a.say("    %-36s %-40s %s", fr.Slug, quoteTitle(fr.Title), who)
		}
		for _, n := range plan.FragmentNotes {
			a.say("  Note: %s.", n)
		}
	}
	m := plan.MCP
	if m.Servers > 0 || len(m.Files) > 0 {
		a.say("MCP: found %s, %d with plain-text secrets (by quiver doctor's rule); they'll be imported once the vault exists. Their config stays as it is.", plural(m.Servers, "MCP server"), m.WithSecrets)
		for _, f := range m.Files {
			if f.Problem != "" {
				a.say("  %s %s; not counted.", plan.Tilde(f.Path), f.Problem)
			}
		}
	}
	skipped := append(append([]importer.Skipped(nil), s.Skipped...), plan.InstructionSkipped...)
	if len(skipped) > 0 {
		a.say("Skipped:")
		for _, k := range skipped {
			a.say("  %s: %s", plan.Tilde(k.Path), k.Reason)
		}
	}
	if profile != "" && !plan.Empty() {
		a.say("Profile: %s (new; everything above goes in it, and this machine moves to it)", profile)
		t := plan.Takeover(profile, assumeAll(plan))
		if len(t.Adopt)+len(t.Retire) > 0 {
			a.say("Then sync replaces these with quiver's managed files (originals backed up first):")
			for _, p := range t.Adopt {
				a.say("  link     %s", plan.Tilde(p))
			}
			for _, r := range t.Retire {
				a.say("  retire   %s (%s)", plan.Tilde(r.Path), r.Label)
			}
		}
	}
}

// assumeAll is an upload result with every skill included, for the dry run's switch-over preview.
func assumeAll(plan *importer.Plan) *importer.Uploaded {
	up := &importer.Uploaded{}
	for _, g := range plan.Skills.Groups {
		up.Skills = append(up.Skills, importer.SkillResult{ID: g.ID, Action: "created"})
	}
	for _, f := range plan.Fragments {
		up.Fragments = append(up.Fragments, importer.FragmentResult{Slug: f.Slug, Action: "created"})
	}
	return up
}

func quoteTitle(t string) string {
	if len(t) > 38 {
		t = t[:35] + "…"
	}
	return strconv.Quote(t)
}

func (a *app) printUploaded(up *importer.Uploaded) {
	counts := map[string]int{}
	for _, s := range up.Skills {
		counts[s.Action]++
		switch s.Action {
		case "skipped":
			a.say("  skipped skill %s: %s", s.ID, s.Reason)
		case importer.ActionInUse:
			a.say("  not imported: skill %s %s; the local copy stays where it is", s.ID, s.Reason)
		}
	}
	fc := map[string]int{}
	for _, f := range up.Fragments {
		fc[f.Action]++
	}
	a.say("Uploaded: %s, %s, %d already in your library; %s, %d already there.",
		plural(counts["created"], "new skill"), plural(counts["new-version"], "new version"), counts["unchanged"],
		plural(fc["created"], "new fragment"), fc["unchanged"])
	if up.Replaced > 0 {
		a.say("Replaced %s an earlier import put in the profile (they stay in your library)%s.", plural(up.Replaced, "fragment"),
			map[bool]string{true: fmt.Sprintf("; %s kept for tools not imported again", plural(fc["split"], "copy")), false: ""}[fc["split"] > 0])
	}
	created := "existing"
	if up.ProfileCreated {
		created = "new"
	}
	a.say("Profile %s (%s) is at revision %d, and this machine is on it now.", up.Profile, created, up.Revision)
}

func size(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

// --- JSON ---

func importJSON(plan *importer.Plan, lib map[string]*importer.LibrarySkill, profile string) map[string]any {
	skills := []map[string]any{}
	for _, g := range plan.Skills.Groups {
		var l *importer.LibrarySkill
		if lib != nil {
			l = lib[g.ID]
		}
		cands := plan.Candidates(g, l)
		status := "new"
		switch {
		case len(cands) > 1:
			status = "conflict"
		case len(g.Variants[0].Copies) > 1:
			status = "merged"
		}
		versions := []map[string]any{}
		for _, c := range cands {
			versions = append(versions, map[string]any{"paths": nonNil(c.Paths), "tools": c.Tools, "tree": c.Tree.Prefixed(), "files": c.Files, "bytes": c.Size, "in_library": c.InLib})
		}
		skills = append(skills, map[string]any{"id": g.ID, "status": status, "versions": versions})
	}
	external := []map[string]any{}
	for _, e := range plan.Skills.External {
		external = append(external, map[string]any{"id": e.ID, "path": e.Path, "target": e.Target, "origin": e.Origin})
	}
	local := []map[string]any{}
	for _, l := range plan.Skills.Local {
		local = append(local, map[string]any{"id": l.ID, "path": l.Path, "reason": l.Reason})
	}
	files := []map[string]any{}
	for _, f := range plan.Instructions {
		files = append(files, map[string]any{"tool": f.Tool, "path": f.Path, "bytes": len(f.Content), "retire": f.Retire, "note": f.Note})
	}
	frags := []map[string]any{}
	for _, f := range plan.Fragments {
		frags = append(frags, map[string]any{"slug": f.Slug, "title": f.Title, "targets": f.Targets, "position": f.Position, "bytes": len(f.Body), "tools": f.Tools})
	}
	skipped := []map[string]any{}
	for _, k := range append(append([]importer.Skipped(nil), plan.Skills.Skipped...), plan.InstructionSkipped...) {
		skipped = append(skipped, map[string]any{"path": k.Path, "id": k.ID, "reason": k.Reason})
	}
	mcpFiles := []map[string]any{}
	for _, f := range plan.MCP.Files {
		mcpFiles = append(mcpFiles, map[string]any{"tool": f.Tool, "path": f.Path, "servers": f.Servers, "with_plain_text_secrets": f.WithSecrets, "problem": f.Problem})
	}
	out := map[string]any{
		"skills": skills, "external_skills": external, "local_skills": local, "managed_skill_links": len(plan.Skills.Managed),
		"ignored_files": nonNil(plan.Skills.Ignored),
		"instructions":  map[string]any{"files": files, "fragments": frags, "notes": nonNil(plan.FragmentNotes)},
		"mcp":           map[string]any{"servers": plan.MCP.Servers, "with_plain_text_secrets": plan.MCP.WithSecrets, "files": mcpFiles},
		"skipped":       skipped, "profile": profile,
	}
	if profile != "" && !plan.Empty() {
		t := plan.Takeover(profile, assumeAll(plan))
		out["switch_over"] = map[string]any{"adopt": t.Adopt, "retire": t.Retire}
	}
	return out
}

func uploadedJSON(up *importer.Uploaded) map[string]any {
	skills := []map[string]any{}
	for _, s := range up.Skills {
		skills = append(skills, map[string]any{"id": s.ID, "action": s.Action, "reason": s.Reason})
	}
	frags := []map[string]any{}
	for _, f := range up.Fragments {
		frags = append(frags, map[string]any{"slug": f.Slug, "action": f.Action})
	}
	return map[string]any{"skills": skills, "fragments": frags, "profile": up.Profile, "profile_created": up.ProfileCreated, "revision": up.Revision}
}

func outcomesJSON(os []apply.Outcome) []map[string]any {
	out := []map[string]any{}
	for _, o := range os {
		m := map[string]any{"path": o.Change.Item.Path, "target": o.Change.Target, "done": o.Done, "note": o.Note}
		if o.Err != nil {
			m["error"] = o.Err.Error()
		}
		out = append(out, m)
	}
	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// plural is "1 fragment", "2 fragments".
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	if strings.HasSuffix(noun, "y") {
		return fmt.Sprintf("%d %sies", n, strings.TrimSuffix(noun, "y"))
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
