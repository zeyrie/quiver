package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zeyrie/quiver/internal/client/api"
	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/machine"
	"github.com/zeyrie/quiver/internal/client/paths"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/client/textdiff"
)

func (a *app) enrollCmd() *cobra.Command {
	var label, profile string
	var noBrowser bool
	cmd := &cobra.Command{
		Use:   "enroll <server-url>",
		Short: "Enroll this machine (approve it in the console)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := a.deps()
			if err != nil {
				return err
			}
			host, _ := a.hostname()
			opts := machine.EnrollOptions{
				ServerURL: args[0], Label: label, Profile: profile, Hostname: host,
				Platform: runtime.GOOS + "/" + runtime.GOARCH, Wait: a.wait,
				OnCode: func(er api.EnrollResponse) { a.showCode(cmd.Context(), args[0], er, noBrowser) },
			}
			cfg, err := d.Enroll(cmd.Context(), opts)
			if err != nil {
				return err
			}
			if a.jsonOut {
				a.printJSON(map[string]any{
					"enrolled": true, "machine_id": cfg.MachineID, "server_url": cfg.ServerURL, "account": cfg.Account,
					"config_file": d.Paths.ConfigFile(),
				})
				return nil
			}
			a.say("Approved. This machine is enrolled as %s on %s.", cfg.MachineID, cfg.ServerURL)
			if name := (api.Account{Username: cfg.Account, DisplayName: cfg.AccountName}).Name(); name != "" {
				a.say("Enrolled into %s's account on %s.", name, cfg.ServerURL)
			}
			a.say("Its token is stored in %s.", keychainName(d.Keychain.Kind(), apply.Tilde(d.Paths.Home, d.Paths.Keyring())))
			a.say("Wrote the server URL and machine ID to %s.", apply.Tilde(d.Paths.Home, d.Paths.ConfigFile()))
			// Enrollment step 7 (docs/05): a machine that already has skills or instructions gets import's dry run.
			if plan, err := d.ImportPlan(); err == nil && !plan.Empty() {
				a.say("")
				a.say("This machine already has skills or instructions. quiver import would adopt them:")
				a.printImportPlan(plan, nil, importer.SuggestProfile(host))
				a.say("Dry run: nothing was uploaded or changed. Run `quiver import` to adopt them, or `quiver sync --dry-run` to see what syncing your profile would change instead.")
				return nil
			}
			a.say("Next: run `quiver sync --dry-run` to see what quiver would change, then `quiver sync`.")
			return nil
		},
	}
	cmd.Flags().StringVar(&label, "label", "", "name for this machine in the console")
	cmd.Flags().StringVar(&profile, "profile", "", "profile to request (the owner confirms it when approving)")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "don't open the approval page in a browser")
	return cmd
}

// showCode prints the user code and opens the approval page when it's safe to.
func (a *app) showCode(ctx context.Context, serverURL string, er api.EnrollResponse, noBrowser bool) {
	open := er.VerificationURIComplete
	if open == "" {
		if u, err := url.Parse(er.VerificationURI); err == nil {
			q := u.Query()
			q.Set("code", er.UserCode)
			u.RawQuery = q.Encode()
			open = u.String()
		}
	}
	if a.jsonOut {
		a.printJSON(map[string]string{"user_code": er.UserCode, "verification_uri": er.VerificationURI, "open": open})
	} else {
		a.say("To approve this machine, open %s", er.VerificationURI)
		a.say("and check that it shows the code %s.", er.UserCode)
	}
	if noBrowser || !a.isTTY() || !sameOrigin(serverURL, open) {
		a.say("Waiting for approval…")
		return
	}
	if err := a.openBrowser(ctx, open); err == nil {
		a.say("Opened the page in your browser. Waiting for approval…")
	} else {
		a.say("Waiting for approval…")
	}
}

// sameOrigin reports whether u is on the server the user typed (quiver only opens pages there).
func sameOrigin(server, u string) bool {
	s, err1 := api.ParseServerURL(server)
	p, err2 := url.Parse(u)
	return err1 == nil && err2 == nil && strings.EqualFold(s.Scheme, p.Scheme) && strings.EqualFold(s.Host, p.Host)
}

func (a *app) syncCmd() *cobra.Command {
	var dryRun, yes, adopt bool
	var target string
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Fetch the manifest and apply it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			d, err := a.deps()
			if err != nil {
				return err
			}
			a.warnOpenCodeOutsideHome(d.Paths)
			unlock, err := d.Lock()
			if err != nil {
				return err
			}
			defer unlock()
			f, err := d.Fetch(ctx)
			if err != nil {
				return err
			}
			a.sayManifestSource(f)
			var only []string
			if target != "" {
				only = []string{target}
			}
			e, p, err := d.Plan(ctx, f, machine.PlanOptions{Only: only})
			if err != nil {
				return err
			}
			// An import that hasn't switched over yet: its originals are retired with the adopt confirmation.
			pending, err := a.pendingImport(d, f, target)
			if err != nil {
				return err
			}
			if dryRun {
				if a.jsonOut {
					out := map[string]any{"dry_run": true, "revision": p.Revision, "source": f.Source, "changes": planJSON(p)}
					if pending != nil {
						out["retire"] = pending.Retire
					}
					a.printJSON(out)
					return nil
				}
				a.printPlan(machine.WithoutDeferred(p, pending))
				if pending != nil {
					a.printRetire(pending)
				}
				a.say("Dry run: nothing was changed.")
				return nil
			}
			a.printPlan(machine.WithoutDeferred(p, pending))
			if pending != nil {
				a.printRetire(pending)
			}

			opts := apply.Options{AdoptConfirmed: adopt}
			writes := false
			for _, c := range p.Changes {
				needsAdopt := c.Action == apply.ActionAdopt && c.NeedsConfirm
				if c.Action.Writes() && !needsAdopt {
					writes = true
				}
			}
			if pending != nil && len(pending.Retire) > 0 {
				writes = true
			}
			if writes && !yes {
				ok, err := a.confirm("Apply these changes?")
				if err != nil {
					return err
				}
				if !ok {
					a.say("Nothing was changed.")
					return nil
				}
			}
			n := len(p.NeedsConfirmation())
			if pending != nil {
				n += len(pending.Retire)
			}
			if n > 0 && !adopt && !yes {
				if !a.isTTY() {
					return fmt.Errorf("%d existing items aren't managed by quiver yet and quiver can't ask here (not a terminal); "+
						"run again with --adopt to replace them (they're backed up first), or with --yes to leave them alone", n)
				}
				ok, err := a.confirm(fmt.Sprintf("Replace %d existing items that quiver doesn't manage yet? They're backed up first.", n))
				if err != nil {
					return err
				}
				opts.AdoptConfirmed = ok
			}

			if pending != nil && opts.AdoptConfirmed {
				sw, err := d.SwitchOver(ctx, f, e, p, pending, opts)
				if err != nil {
					return err
				}
				return a.reportSwitchOver(sw, map[string]any{"source": f.Source, "reported": sw.Sync.Reported})
			}
			sr, err := d.Apply(ctx, f, e, p, opts)
			if err != nil {
				return err
			}
			if a.jsonOut {
				out := resultJSON(sr.Result)
				out["source"] = f.Source
				out["reported"] = sr.Reported
				a.printJSON(out)
			} else {
				a.printResult(sr.Result)
				switch {
				case sr.Reported:
					a.say("Reported revision %d to the server.", sr.Result.AppliedRevision)
				case sr.ReportErr != nil:
					a.warn("Couldn't report the result to the server: %v", sr.ReportErr)
				}
			}
			if pending != nil {
				a.warn("The files quiver import took over were left in place; until they're replaced, your tools may read the same instructions twice. Run quiver sync --adopt to replace them.")
			}
			if n := len(sr.Result.Errors()); n > 0 {
				return fmt.Errorf("%d items failed; fix them and run quiver sync again", n)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show the plan without changing anything")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "apply without asking (existing unmanaged files are still left alone unless --adopt)")
	cmd.Flags().BoolVar(&adopt, "adopt", false, "replace existing files quiver doesn't manage yet (backed up first)")
	cmd.Flags().StringVar(&target, "target", "", "only sync this target (e.g. claude-code)")
	return cmd
}

func (a *app) diffCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "diff",
		Short: "Show what sync would change, as a unified diff",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			d, err := a.deps()
			if err != nil {
				return err
			}
			unlock, err := d.Lock()
			if err != nil {
				return err
			}
			defer unlock()
			f, err := d.Fetch(ctx)
			if err != nil {
				return err
			}
			e, p, err := d.Plan(ctx, f, machine.PlanOptions{})
			if err != nil {
				return err
			}
			type diffJSON struct {
				changeJSON
				Diff string `json:"diff"`
			}
			out := []diffJSON{}
			for _, c := range p.Changes {
				if !c.Action.Writes() {
					continue
				}
				before, after, err := e.Preview(c)
				if err != nil {
					return err
				}
				name := apply.Tilde(a.home(), c.Item.Path)
				// As in git's diffs: /dev/null for a path the change creates or removes (Preview's contract).
				from, to := "a/"+name, "b/"+name
				if before == nil {
					from = "/dev/null"
				}
				if after == nil {
					to = "/dev/null"
				}
				dt := textdiff.Unified(from, to, before, after)
				if a.jsonOut {
					out = append(out, diffJSON{toChangeJSON(c), dt})
					continue
				}
				a.say("# %s %s [%s]", c.Action, c.Item.Describe(a.home()), c.Target)
				if dt != "" {
					_, _ = fmt.Fprint(a.stdout, dt)
				}
			}
			if a.jsonOut {
				a.printJSON(out)
			} else if len(out) == 0 && !p.Pending() {
				a.say("Nothing to change.")
			}
			return nil
		},
	}
}

func (a *app) statusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Server, profile, revision, last sync and pending changes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d, err := a.deps()
			if err != nil {
				return err
			}
			s, err := d.Status(cmd.Context())
			if err != nil {
				return err
			}
			if a.jsonOut {
				out := map[string]any{
					"enrolled": s.Enrolled, "server_url": s.ServerURL, "machine_id": s.MachineID, "profile": s.Profile,
					"account":  s.Account.Username,
					"keychain": s.Keychain, "token_present": s.TokenPresent, "applied_revision": s.AppliedRevision,
					"last_sync": s.LastSync, "syncs": s.Syncs, "managed_items": s.ManagedItems,
					"cached_revision": s.CachedRevision, "cached_at": s.CachedAt,
					"locations": locationsJSON(d.Paths), "quiver_home": d.Paths.QuiverHome,
					"opencode_config_dir":          targetkit.For(d.Paths).OpenCodeConfigDir(),
					"opencode_config_outside_home": openCodeOutsideHome(d.Paths) != "",
				}
				if s.Plan != nil {
					out["pending"] = planJSON(s.Plan)
				}
				if s.PlanErr != nil {
					out["plan_error"] = s.PlanErr.Error()
				}
				if s.TargetsErr != nil {
					out["targets_error"] = s.TargetsErr.Error()
				}
				out["restorable_originals"] = s.Restorable
				if s.Targets != nil {
					ts := make([]map[string]any, 0, len(s.Targets))
					for _, t := range s.Targets {
						ts = append(ts, map[string]any{
							"name": t.Name, "active": t.Active, "installed": t.Installed, "in_profile": t.InProfile,
							"forced": t.Forced, "reason": t.Reason,
						})
					}
					out["targets"] = ts
				}
				a.printJSON(out)
				return nil
			}
			if !s.Enrolled {
				a.say("This machine isn't enrolled. Run quiver enroll <server-url>.")
			} else {
				a.say("Server:   %s", s.ServerURL)
				if name := s.Account.Name(); name != "" {
					a.say("Account:  %s", name)
				}
				a.say("Machine:  %s", s.MachineID)
				presence := "present"
				if !s.TokenPresent {
					presence = "MISSING (run quiver unenroll, then enroll again)"
				}
				a.say("Token:    %s (in %s)", presence, keychainName(s.Keychain, apply.Tilde(d.Paths.Home, d.Paths.Keyring())))
			}
			if s.Profile != "" {
				a.say("Profile:  %s (revision %d fetched %s)", s.Profile, s.CachedRevision, when(s.CachedAt))
			}
			a.say("Applied:  revision %d, last sync %s, %d items managed", s.AppliedRevision, when(s.LastSync), s.ManagedItems)
			switch {
			case s.TargetsErr != nil:
				a.warn("Couldn't work out which targets run: %v", s.TargetsErr)
			case s.Targets != nil:
				a.say("Targets:")
				for _, t := range s.Targets {
					state := "off "
					if t.Active {
						state = "on  "
					}
					a.say("  %s %-12s %s", state, t.Name, t.Reason)
				}
			}
			switch {
			case s.PlanErr != nil:
				a.warn("Couldn't work out pending changes: %v", s.PlanErr)
			case s.Plan != nil:
				a.say("Pending against the cached manifest: %s.", pendingSummary(s.Plan))
				for _, c := range s.Plan.Changes {
					if c.Action == apply.ActionDrift || c.Action == apply.ActionConflict || c.Action == apply.ActionError {
						a.say("  %-8s %s: %s", c.Action, c.Item.Describe(a.home()), explain(c))
					}
				}
			}
			if s.Restorable > 0 {
				if s.Restorable == 1 {
					a.say("Originals: 1 file or skill quiver import replaced is kept; quiver unenroll can put it back.")
				} else {
					a.say("Originals: %d files and skills quiver import replaced are kept; quiver unenroll can put them back.", s.Restorable)
				}
			}
			a.printLocations(d.Paths)
			return nil
		},
	}
}

func (a *app) unenrollCmd() *cobra.Command {
	var keepFiles, yes, dryRun, restore, noRestore bool
	cmd := &cobra.Command{
		Use:   "unenroll",
		Short: "Remove the machine token, the keychain items and (by default) everything quiver wrote",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d, err := a.deps()
			if err != nil {
				return err
			}
			a.warnOpenCodeOutsideHome(d.Paths)
			unlock, err := d.Lock()
			if err != nil {
				return err
			}
			defer unlock()
			if restore && noRestore {
				return errors.New("use --restore or --no-restore, not both")
			}
			originals, err := d.Originals()
			if err != nil {
				return err
			}
			if dryRun {
				st, err := apply.LoadState(d.Paths.StateFile())
				if err != nil {
					return err
				}
				// Only an enrolled machine has a token to revoke on the server.
				enrolled := d.Enrolled()
				if a.jsonOut {
					a.printJSON(map[string]any{"dry_run": true, "keep_files": keepFiles, "managed_items": len(st.Items), "revoke_on_server": enrolled})
					return nil
				}
				if !keepFiles {
					a.say("Would back up and remove the %d items quiver wrote.", len(st.Items))
				}
				a.say("Would delete quiver's keychain items, %s, config.toml and the cached manifest.", apply.Tilde(d.Paths.Home, d.Paths.Secrets()))
				if enrolled {
					a.say("Would revoke this machine's token on the server (or ask you to revoke it in the console when the server can't be reached).")
				}
				if n := len(originals.Items); n > 0 && !noRestore {
					a.say("Would offer to put back %s that quiver import replaced.", plural(n, "original"))
				}
				a.say("Dry run: nothing was changed.")
				return nil
			}
			if !yes {
				q := "Remove everything quiver wrote and this machine's credentials?"
				if keepFiles {
					q = "Remove this machine's credentials (files quiver wrote stay)?"
				}
				ok, err := a.confirm(q)
				if err != nil {
					return err
				}
				if !ok {
					a.say("Nothing was changed.")
					return nil
				}
			}
			// Asked before anything changes, so the answer can't be lost to a failed removal.
			doRestore := restore
			if n := len(originals.Items); n > 0 && !restore && !noRestore {
				if !a.isTTY() || a.jsonOut {
					return fmt.Errorf("quiver import replaced %s on this machine; run again with --restore to put them back or --no-restore to keep quiver's copies", plural(n, "original"))
				}
				a.say("quiver import replaced these with quiver's managed files:")
				for _, it := range originals.Items {
					a.say("  %s", apply.Tilde(d.Paths.Home, it.Path))
				}
				if doRestore, err = a.confirm("Put the originals back (where nothing else is there now)?"); err != nil {
					return err
				}
			}
			res, err := d.Unenroll(cmd.Context(), keepFiles)
			if res != nil && res.Removed != nil && !a.jsonOut {
				a.printResult(res.Removed)
			}
			if err != nil {
				return err
			}
			var restored []importer.Restored
			if doRestore {
				if restored, err = d.RestoreOriginals(); err != nil {
					return fmt.Errorf("unenrolled, but putting the originals back failed: %w", err)
				}
			}
			left := 0
			for _, r := range restored {
				if !r.Done {
					left++
				}
			}
			// At the very end, still under the lock, and only when the unenroll itself succeeded (every original
			// that was asked back is back): after RestoreOriginals (which needs state.json and originals) and
			// before the final lines. A tidy error is a warning; it doesn't change the exit code.
			var tidied []string
			if left == 0 {
				var tidyErr error
				if tidied, tidyErr = d.TidyAfterUnenroll(); tidyErr != nil {
					a.warn("Couldn't remove some of quiver's empty directories: %v", tidyErr)
				}
			}
			if a.jsonOut {
				out := map[string]any{"unenrolled": true, "server_revoked": res.Revoked, "server_already_revoked": res.AlreadyRevoked,
					"not_enrolled": res.NotEnrolled}
				if res.RevokeErr != nil {
					out["server_revoke_error"] = res.RevokeErr.Error()
				}
				if res.Removed != nil {
					out["removed"] = resultJSON(res.Removed)
				}
				rs := make([]map[string]any, 0, len(restored))
				for _, r := range restored {
					rs = append(rs, map[string]any{"path": r.Path, "restored": r.Done, "already": r.Already, "reason": r.Reason})
				}
				out["restored"] = rs
				out["tidied"] = nonNil(tidied)
				a.printJSON(out)
			} else {
				for _, r := range restored {
					switch {
					case r.Already:
						a.say("  restored %s (it was already there)", apply.Tilde(d.Paths.Home, r.Path))
					case r.Done:
						a.say("  restored %s", apply.Tilde(d.Paths.Home, r.Path))
					default:
						a.say("  kept     %s: %s", apply.Tilde(d.Paths.Home, r.Path), r.Reason)
					}
				}
				if left > 0 {
					a.say("The originals not put back are in %s.", apply.Tilde(d.Paths.Home, filepath.Join(d.Paths.StateDir, importer.OriginalsDir)))
				}
				switch {
				case res.NotEnrolled:
					a.say("This machine isn't enrolled; there was nothing to revoke on the server.")
				case res.RevokeErr != nil:
					a.say("This machine is no longer enrolled, but the server couldn't be told (%v). Revoke it in the console too, so its old token stops working.", res.RevokeErr)
				case res.AlreadyRevoked:
					a.say("This machine is no longer enrolled; the server had already revoked its token.")
				default:
					a.say("This machine is no longer enrolled, and the server revoked its token.")
				}
			}
			if left > 0 {
				return fmt.Errorf("%s couldn't be put back", plural(left, "original"))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&keepFiles, "keep-files", false, "leave the files quiver wrote in place")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what would be removed without changing anything")
	cmd.Flags().BoolVar(&restore, "restore", false, "put back the originals quiver import replaced (where the path is free or holds only quiver's file)")
	cmd.Flags().BoolVar(&noRestore, "no-restore", false, "don't put back the originals quiver import replaced (they stay in quiver's state directory)")
	return cmd
}

// pendingImport returns the takeover of an import that hasn't switched over yet, when this sync is for its
// profile and every target (with --target, the switch-over waits for a full sync).
func (a *app) pendingImport(d *machine.Deps, f *machine.Fetched, target string) (*importer.Takeover, error) {
	j, err := d.Journal()
	if err != nil {
		return nil, err
	}
	t := j.Pending
	switch {
	case t == nil:
		return nil, nil
	case f.Manifest == nil || f.Manifest.Profile != t.Profile:
		a.warn("An earlier quiver import is waiting to switch over to profile %s, but this machine is on another profile now; its files are left alone.", t.Profile)
		return nil, nil
	case target != "":
		return nil, nil
	}
	return t, nil
}

// keychainName describes a keychain kind in a sentence; keyring is the file fallback's directory.
func keychainName(kind, keyring string) string {
	switch kind {
	case "macos-keychain":
		return "the macOS login keychain, never in a file"
	case "file":
		return "a file readable only by you in " + keyring + " (no OS keychain available)"
	default:
		return kind
	}
}

// openCodeOutsideHome returns OpenCode's config directory when it resolves outside $HOME, and "" otherwise.
// That's legitimate with XDG_CONFIG_HOME elsewhere, but it's also what a fake HOME with the real
// XDG_CONFIG_HOME looks like, which would make quiver write the real OpenCode config; so it's pointed out.
func openCodeOutsideHome(p paths.Paths) string {
	dir := targetkit.For(p).OpenCodeConfigDir()
	if fsx.Within(p.Home, dir) || fsx.Within(fsx.ResolveExisting(p.Home), fsx.ResolveExisting(dir)) {
		return ""
	}
	return dir
}

// warnOpenCodeOutsideHome prints one line on stderr (human output only, never in --json) when OpenCode's
// config directory resolves outside $HOME, before a command that writes or removes OpenCode's files.
func (a *app) warnOpenCodeOutsideHome(p paths.Paths) {
	if dir := openCodeOutsideHome(p); dir != "" {
		a.warn("Warning: OpenCode's config directory %s is outside your home directory (XDG_CONFIG_HOME); quiver writes OpenCode's files there.", dir)
	}
}

// printLocations prints where quiver keeps its files, whether QUIVER_HOME put them all in one place, and a
// note when OpenCode's config is outside the home directory.
func (a *app) printLocations(p paths.Paths) {
	defer func() {
		if dir := openCodeOutsideHome(p); dir != "" {
			a.say("Note:     OpenCode's config directory %s is outside your home directory (XDG_CONFIG_HOME); quiver writes OpenCode's files there.", dir)
		}
	}()
	if p.QuiverHome != "" {
		a.say("Files:    all in %s (QUIVER_HOME)", apply.Tilde(p.Home, p.QuiverHome))
		return
	}
	a.say("Files:")
	for _, l := range p.Locations() {
		a.say("  %-6s %s", l.Kind, apply.Tilde(p.Home, l.Dir))
	}
}

// locationsJSON is the four directories by kind, as absolute paths.
func locationsJSON(p paths.Paths) map[string]string {
	out := map[string]string{}
	for _, l := range p.Locations() {
		out[string(l.Kind)] = l.Dir
	}
	return out
}
