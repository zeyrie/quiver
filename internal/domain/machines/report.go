package machines

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// Report limits: a report is a summary, and it's stored on the machine row.
const (
	MaxReportItems      = 200 // per list
	MaxLocalSkills      = 500
	MaxPlainTextSecrets = 1_000_000
	maxItemTarget       = 64
	maxItemKind         = 64
	maxItemPath         = 1024
	maxItemKeyPath      = 512
	maxItemMessage      = 1024
	maxCLIVersion       = 64
	maxLocalSkillLen    = 64
)

// ReportItem is one entry of a drift summary (docs/05-cli-and-sync.md, "Report").
type ReportItem struct {
	Target  string `json:"target"`
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	KeyPath string `json:"key_path,omitempty"`
	Message string `json:"message,omitempty"`
}

// DoctorSummary is the drift summary of a sync, as stored and shown in the console.
type DoctorSummary struct {
	Drift       []ReportItem `json:"drift"`
	Conflicts   []ReportItem `json:"conflicts"`
	Skipped     []ReportItem `json:"skipped"`
	Errors      []ReportItem `json:"errors"`
	LocalSkills []string     `json:"local_skills"`
	// PlainTextSecrets is how many plain-text secrets `quiver doctor` found in the agent config files (a count
	// only: never locations or values). Nil when the latest report didn't check (a sync).
	PlainTextSecrets *int `json:"plain_text_secrets,omitempty"`
}

// ReportInput is what the CLI sends after a sync.
type ReportInput struct {
	AppliedRevision int64
	CLIVersion      string
	Doctor          DoctorSummary // LocalSkills comes in here too
}

func validItems(field string, items []ReportItem) ([]ReportItem, error) {
	if len(items) > MaxReportItems {
		return nil, apperr.Invalid(field, fmt.Sprintf("%s may list at most %d items", field, MaxReportItems))
	}
	out := make([]ReportItem, 0, len(items))
	for _, it := range items {
		var err error
		var c ReportItem
		if c.Target, err = validText(field+".target", it.Target, maxItemTarget, false); err != nil {
			return nil, err
		}
		if c.Kind, err = validText(field+".kind", it.Kind, maxItemKind, false); err != nil {
			return nil, err
		}
		if c.Path, err = validText(field+".path", it.Path, maxItemPath, false); err != nil {
			return nil, err
		}
		if c.KeyPath, err = validText(field+".key_path", it.KeyPath, maxItemKeyPath, false); err != nil {
			return nil, err
		}
		// Messages may hold line breaks from the CLI; keep them readable but bounded.
		c.Message = cleanText(it.Message, maxItemMessage)
		out = append(out, c)
	}
	return out, nil
}

// Report records a machine's sync report on its row and as an event (with counts only).
func (s *Service) Report(ctx context.Context, a actor.Actor, in ReportInput) error {
	if err := requireMachine(a); err != nil {
		return err
	}
	if in.AppliedRevision < 0 {
		return apperr.Invalid("applied_revision", "applied_revision can't be negative")
	}
	cliVersion, err := validText("cli_version", in.CLIVersion, maxCLIVersion, false)
	if err != nil {
		return err
	}
	var d DoctorSummary
	if d.Drift, err = validItems("doctor.drift", in.Doctor.Drift); err != nil {
		return err
	}
	if d.Conflicts, err = validItems("doctor.conflicts", in.Doctor.Conflicts); err != nil {
		return err
	}
	if d.Skipped, err = validItems("doctor.skipped", in.Doctor.Skipped); err != nil {
		return err
	}
	if d.Errors, err = validItems("doctor.errors", in.Doctor.Errors); err != nil {
		return err
	}
	if len(in.Doctor.LocalSkills) > MaxLocalSkills {
		return apperr.Invalid("local_skills", fmt.Sprintf("local_skills may list at most %d skills", MaxLocalSkills))
	}
	d.LocalSkills = make([]string, 0, len(in.Doctor.LocalSkills))
	for _, id := range in.Doctor.LocalSkills {
		v, err := validText("local_skills", id, maxLocalSkillLen, true)
		if err != nil {
			return err
		}
		d.LocalSkills = append(d.LocalSkills, v)
	}
	if in.Doctor.PlainTextSecrets != nil {
		n := *in.Doctor.PlainTextSecrets
		if n < 0 || n > MaxPlainTextSecrets {
			return apperr.Invalid("doctor.plain_text_secrets", fmt.Sprintf("doctor.plain_text_secrets must be between 0 and %d", MaxPlainTextSecrets))
		}
		d.PlainTextSecrets = &n
	}
	doctor, err := json.Marshal(d)
	if err != nil {
		return apperr.Internal(err)
	}
	return s.inTx(ctx, func(tx store.Tx) error {
		q := tx.Queries()
		m, err := q.LockMachine(ctx, db.LockMachineParams{OwnerID: a.OwnerID, ID: a.ID})
		if noRows(err) {
			return errRevoked()
		}
		if err != nil {
			return apperr.Internal(err)
		}
		if m.Status != "active" {
			return errRevoked()
		}
		rev := in.AppliedRevision
		if err := q.RecordMachineReport(ctx, db.RecordMachineReportParams{
			OwnerID: a.OwnerID, ID: a.ID, AppliedRevision: rev, CliVersion: cliVersion, Doctor: doctor, Now: s.now(),
		}); err != nil {
			return apperr.Internal(err)
		}
		payload := map[string]any{
			"applied_revision": rev,
			"cli_version":      cliVersion,
			"drift":            len(d.Drift),
			"conflicts":        len(d.Conflicts),
			"skipped":          len(d.Skipped),
			"errors":           len(d.Errors),
			"local_skills":     len(d.LocalSkills),
		}
		if d.PlainTextSecrets != nil {
			payload["plain_text_secrets"] = *d.PlainTextSecrets
		}
		return s.emit(ctx, tx, a.OwnerID, eventActor(a), EventMachineReported, subjectMachine, a.ID, payload)
	})
}
