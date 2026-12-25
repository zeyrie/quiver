package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zeyrie/quiver/internal/client/doctor"
	"github.com/zeyrie/quiver/internal/client/machine"
)

func (a *app) doctorCmd() *cobra.Command {
	var fix, noReport bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Find drift and problems on this machine, and with --fix repair what quiver safely can",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Every error of doctor, even before the checks start (paths, keychain), prints in the app.execute
			// shape and exits 2.
			d, err := a.deps()
			if err != nil {
				return a.doctorError(err)
			}
			a.warnOpenCodeOutsideHome(d.Paths)
			res, err := d.Doctor(cmd.Context(), machine.DoctorOptions{Fix: fix, NoReport: noReport})
			if err != nil {
				return a.doctorError(err)
			}
			if a.jsonOut {
				a.printJSON(doctorJSON(res))
			} else {
				a.printDoctor(res, fix)
			}
			if code := res.ExitCode(); code != 0 {
				return &exitError{code}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&fix, "fix", false, "repair what quiver safely can, then check again")
	cmd.Flags().BoolVar(&noReport, "no-report", false, "don't send the result to the server")
	return cmd
}

// doctorError prints an error in the shape app.execute uses ({"error": …} in JSON, "Error: …" on stderr) and
// returns exit code 2: doctor's errors are "couldn't check", never "problems found".
func (a *app) doctorError(err error) error {
	if a.jsonOut {
		a.printJSON(map[string]string{"error": err.Error()})
	} else {
		a.warn("Error: %v", err)
	}
	return &exitError{2}
}

// doctorJSON is the stable JSON document `quiver doctor --json` prints (docs/05, "Doctor").
type doctorJSONDoc struct {
	Version         int                    `json:"version"`
	Status          doctor.Status          `json:"status"`
	ExitCode        int                    `json:"exit_code"`
	Source          machine.ManifestSource `json:"source"`
	Profile         string                 `json:"profile"`
	Revision        int64                  `json:"revision"`
	AppliedRevision int64                  `json:"applied_revision"`
	Checks          []doctor.Check         `json:"checks"`
	Fixed           []doctor.Fixed         `json:"fixed"`
	FixErrors       []string               `json:"fix_errors"`
	Reported        bool                   `json:"reported"`
	ReportError     string                 `json:"report_error,omitempty"`
}

func doctorJSON(res *machine.DoctorResult) doctorJSONDoc {
	doc := doctorJSONDoc{
		Version: 1, Status: res.Status(), ExitCode: res.ExitCode(), Source: res.Source, Profile: res.Profile,
		Revision: res.Revision, AppliedRevision: res.AppliedRevision, Checks: res.Checks,
		Fixed: res.Fixed, FixErrors: res.FixErrors, Reported: res.Reported,
	}
	if doc.Fixed == nil {
		doc.Fixed = []doctor.Fixed{}
	}
	if doc.FixErrors == nil {
		doc.FixErrors = []string{}
	}
	for i := range doc.Checks {
		if doc.Checks[i].Findings == nil {
			doc.Checks[i].Findings = []doctor.Finding{}
		}
	}
	if res.ReportErr != nil {
		doc.ReportError = res.ReportErr.Error()
	}
	return doc
}

// printDoctor prints the human report: a header, one block per check, a summary line and whether it was
// reported.
func (a *app) printDoctor(res *machine.DoctorResult, fix bool) {
	switch res.Source {
	case machine.SourceServer:
		a.say("Doctor: profile %s, revision %d from the server (applied: %d).", res.Profile, res.Revision, res.AppliedRevision)
	case machine.SourceNotModified:
		a.say("Doctor: profile %s, revision %d unchanged from the server (applied: %d).", res.Profile, res.Revision, res.AppliedRevision)
	default:
		a.say("Doctor: profile %s, revision %d from the cache (applied: %d).", res.Profile, res.Revision, res.AppliedRevision)
	}
	if fix {
		if len(res.Fixed) > 0 {
			a.say("")
			a.say("Fixed:")
			for _, f := range res.Fixed {
				a.say("  %s: %s", f.Path, f.Message)
			}
		}
		for _, e := range res.FixErrors {
			a.say("")
			a.say("Couldn't fix: %s", e)
		}
	}
	a.say("")
	for _, c := range res.Checks {
		a.say("%-18s %-8s %s", c.Name, c.Status, c.Summary)
		for _, f := range c.Findings {
			name := string(f.Status)
			if f.Kind != "" {
				name = f.Kind // the finding kind, as in docs/05's example: drift, missing, plain_text_secret …
			}
			a.say("  %-17s %-18s %s", f.Status, name, findingWhat(f)+findingMessage(f))
			if f.Fix != "" {
				a.say("  %-17s %-18s fix: %s", "", "", f.Fix)
			}
		}
	}
	a.say("")
	parts := []string{pluralCount(res.Problems(), "problem"), pluralCount(res.Warnings(), "warning")}
	line := strings.Join(parts, ", ") + "."
	if n := fixableCount(res); n > 0 && !fix {
		line += fmt.Sprintf(" Run quiver doctor --fix to repair what quiver can (%s).", pluralCount(n, "item"))
	}
	a.say("%s", line)
	switch {
	case res.Offline:
		a.say("Not reported: offline.")
	case res.Reported:
		a.say("Reported to the server.")
	case res.ReportErr != nil:
		a.say("Not reported: %v.", res.ReportErr)
	default:
		a.say("Not reported (--no-report).")
	}
}

// findingWhat is the path text after the kind: e.g. "~/.claude/rules/quiver.md [claude-code]" (or the key
// path for config edits). Empty when the finding has no path, target or key path.
func findingWhat(f doctor.Finding) string {
	var parts []string
	if f.Path != "" {
		parts = append(parts, f.Path)
	}
	if f.KeyPath != "" {
		parts = append(parts, f.KeyPath)
	}
	what := strings.Join(parts, " ")
	if f.Target != "" {
		if what != "" {
			what += " "
		}
		what += "[" + f.Target + "]"
	}
	return what
}

// findingMessage is ": <message>" after the kind and path, or the message alone for findings without either.
func findingMessage(f doctor.Finding) string {
	if f.Message == "" {
		return ""
	}
	if w := findingWhat(f); w != "" {
		return ": " + f.Message
	}
	return f.Message
}

func fixableCount(res *machine.DoctorResult) int {
	n := 0
	for _, c := range res.Checks {
		for _, f := range c.Findings {
			if f.Fixable {
				n++
			}
		}
	}
	return n
}

func pluralCount(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
