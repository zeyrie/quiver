package machine

import (
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/api"
)

// TestBoundReport: the report sent is capped to what the server accepts (200 items per list, byte limits on
// rune boundaries, control and format characters replaced, U+FFFD in single-line fields too, 500 local skills).
func TestBoundReport(t *testing.T) {
	rep := api.Report{
		AppliedRevision: 1, CLIVersion: "dev",
		LocalSkills: []string{strings.Repeat("s", 100), strings.Repeat("a", 70)},
		Doctor: api.ReportDoctor{
			Drift:  []api.ReportItem{{Target: "t\x1b[31m\u202e", Kind: strings.Repeat("k", 100), Path: strings.Repeat("p", 2000), KeyPath: strings.Repeat("q", 600), Message: "line\n\tkept\x1b[0m\u202e"}},
			Errors: []api.ReportItem{},
		},
	}
	for i := 0; i < 250; i++ {
		rep.Doctor.Errors = append(rep.Doctor.Errors, api.ReportItem{Target: "x", Kind: "k", Path: "~/" + strings.Repeat("e", 5)})
	}
	boundReport(&rep)
	if len(rep.Doctor.Errors) != 200 {
		t.Errorf("errors = %d, want 200", len(rep.Doctor.Errors))
	}
	d := rep.Doctor.Drift[0]
	if d.Target != "t?[31m?" || len(d.Kind) != 64 || len(d.Path) != 1024 || len(d.KeyPath) != 512 {
		t.Errorf("single-line fields not bounded or not cleaned: target %q kind %d path %d key_path %d", d.Target, len(d.Kind), len(d.Path), len(d.KeyPath))
	}
	if d.Message != "line\n\tkept?[0m?" {
		t.Errorf("message = %q, want line breaks and tabs kept, other control characters replaced", d.Message)
	}
	if len(rep.LocalSkills) != 2 || len(rep.LocalSkills[0]) != 64 || len(rep.LocalSkills[1]) != 64 {
		t.Errorf("local_skills not bounded: %d %d", len(rep.LocalSkills[0]), len(rep.LocalSkills[1]))
	}
	// A multi-byte rune isn't split, and U+FFFD itself becomes "?" in a single-line field.
	r := api.Report{Doctor: api.ReportDoctor{Errors: []api.ReportItem{{Path: "é" + strings.Repeat("x", 2000)}, {Target: "bad\xffval"}}}}
	boundReport(&r)
	if got := r.Doctor.Errors[0].Path; len(got) != 1024 || !strings.HasPrefix(got, "é") || strings.ContainsRune(got, '\uFFFD') {
		t.Errorf("multi-byte truncation = %q (%d bytes)", got[:20], len(got))
	}
	if got := r.Doctor.Errors[1].Target; got != "bad?val" {
		t.Errorf("invalid UTF-8 target = %q, want bad?val", got)
	}
}
