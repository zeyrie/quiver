package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/importer"
)

// TestDoctorImportAgainstRealServer: a real-server import whose switch-over leaves a kept retirement (CLAUDE.md
// edited after the import): doctor reports pending_switch_over before the switch-over, kept_retirement after,
// and drops the kept entry with --fix once the file is gone. A crash in a retire leaves a retire_leftover that
// doctor --fix finishes.
func TestDoctorImportAgainstRealServer(t *testing.T) {
	rs := newRealServer(t)
	rs.profile()
	var outputs strings.Builder
	m := rs.machine(t, &outputs)
	m.grantProfile = "edit"
	original := "# A\n\nOne.\n\n# B\n\nTwo.\n"
	edited := "# A\n\nOne.\n\n# B\n\nTwo, edited.\n"
	m.sb.WriteFile(t, m.home(".claude/CLAUDE.md"), original)
	m.sb.WriteFile(t, m.home(".codex/AGENTS.md"), original)
	m.sb.WriteFile(t, m.home(".config/opencode/opencode.json"), "{}\n")
	m.enroll("personal")
	m.mustRun(false, "", "import", "--yes", "--no-sync", "--profile", "edit")

	// --no-sync import: the takeover is pending; doctor shows a problem per adopt path and per retire entry.
	doc := m.doctorJSON(1, "doctor", "--json")
	ic := doc.check("import")
	pending := ic.findings("pending_switch_over")
	if len(pending) != len(mustJournal(t, m).Pending.Adopt)+len(mustJournal(t, m).Pending.Retire) || doc.Status != "problem" {
		t.Fatalf("pending switch-over: doctor = %+v", doc)
	}
	for _, f := range pending {
		if f.Status != "problem" || f.Message != "import took this over; the switch-over hasn't replaced it yet" || f.Fix != "quiver sync --adopt" || f.Fixable {
			t.Errorf("pending_switch_over = %+v", f)
		}
	}

	// Edit CLAUDE.md after the import: the switch-over keeps it and records it in import.json's kept list.
	m.sb.WriteFile(t, m.home(".claude/CLAUDE.md"), edited)
	m.mustRun(false, "", "sync", "--yes", "--adopt")
	j := mustJournal(t, m)
	if len(j.Kept) != 1 || j.Kept[0].Path != m.home(".claude/CLAUDE.md") || j.Kept[0].Kind != "file" {
		t.Fatalf("journal kept = %+v, want CLAUDE.md", j.Kept)
	}

	doc = m.doctorJSON(0, "doctor", "--json")
	ic = doc.check("import")
	kept := ic.findings("kept_retirement")
	if len(kept) != 1 || kept[0].Status != "warn" || kept[0].Path != "~/.claude/CLAUDE.md" ||
		kept[0].Message != "Claude Code reads these instructions twice: quiver's and ~/.claude/CLAUDE.md" ||
		kept[0].Fix != "delete ~/.claude/CLAUDE.md, or run quiver import again after undoing your edit" || kept[0].Fixable {
		t.Fatalf("kept_retirement = %+v", kept)
	}
	if len(ic.findings("pending_switch_over")) != 0 {
		t.Errorf("pending_switch_over still shown after the switch-over: %+v", ic.Findings)
	}
	orig := ic.findings("originals")
	if len(orig) != 1 || orig[0].Status != "info" || (orig[0].Message != "1 file or skill quiver import replaced is kept" && !strings.Contains(orig[0].Message, "files and skills quiver import replaced are kept")) || orig[0].Fix != "quiver unenroll --restore puts them back" {
		t.Errorf("originals = %+v", orig)
	}

	// Delete the kept file: doctor no longer warns, and --fix drops the entry from the journal.
	if err := os.Remove(m.home(".claude/CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if got := m.doctorJSON(0, "doctor", "--json").check("import").findings("kept_retirement"); len(got) != 0 {
		t.Errorf("kept_retirement shown after the file was deleted: %+v", got)
	}
	m.doctorJSON(0, "doctor", "--fix", "--json")
	if j := mustJournal(t, m); len(j.Kept) != 0 {
		t.Errorf("journal kept after --fix = %+v, want none", j.Kept)
	}
}

// doctorJSON runs doctor with args and checks its exit code.
func (m *realMachine) doctorJSON(wantCode int, args ...string) doctorDoc {
	m.t.Helper()
	o, code := m.run(false, "", args...)
	if code != wantCode {
		m.t.Fatalf("quiver %v: exit %d, want %d\n%s", args, code, wantCode, o)
	}
	var doc doctorDoc
	if err := json.Unmarshal([]byte(o), &doc); err != nil {
		m.t.Fatalf("quiver %v output isn't JSON: %v\n%s", args, err, o)
	}
	return doc
}

func mustJournal(t *testing.T, m *realMachine) *importer.Journal {
	t.Helper()
	j, err := journalOf(m)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// TestDoctorRetireCrashAgainstRealServer: a crash in the retire (after the rename) leaves a renamed copy; doctor
// shows retire_leftover, and doctor --fix finishes it: the path is retired, the original is in the restore
// record, the pending entry is gone and the originals info is present.
func TestDoctorRetireCrashAgainstRealServer(t *testing.T) {
	rs := newRealServer(t)
	rs.profile()
	var outputs strings.Builder
	m := rs.machine(t, &outputs)
	m.grantProfile = "edit"
	original := "# A\n\nOne.\n\n# B\n\nTwo.\n"
	m.sb.WriteFile(t, m.home(".claude/CLAUDE.md"), original)
	m.enroll("personal")
	m.mustRun(false, "", "import", "--yes", "--no-sync", "--profile", "edit")

	m.afterRetireRename = func(aside string) {
		if strings.Contains(filepath.Base(aside), "CLAUDE.md") {
			panic("crash")
		}
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the sync didn't crash")
			}
		}()
		m.run(false, "", "sync", "--yes", "--adopt")
	}()
	m.afterRetireRename = nil
	asides, err := filepath.Glob(m.home(".claude/.CLAUDE.md.quiver-retire-*"))
	if err != nil || len(asides) != 1 {
		t.Fatalf("asides after the crash = %v (%v), want 1", asides, err)
	}

	doc := m.doctorJSON(1, "doctor", "--json")
	ic := doc.check("import")
	left := ic.findings("retire_leftover")
	if len(left) != 1 || left[0].Status != "problem" || left[0].Path != "~/.claude/.CLAUDE.md.quiver-retire-"+strings.TrimPrefix(filepath.Base(asides[0]), ".CLAUDE.md.quiver-retire-") ||
		left[0].Message != "an interrupted switch-over left a renamed copy of ~/.claude/CLAUDE.md" || !left[0].Fixable || left[0].Fix != "quiver doctor --fix" {
		t.Fatalf("retire_leftover = %+v", left)
	}
	if doc.Status != "problem" || doc.ExitCode != 1 {
		t.Errorf("doctor status = %s exit %d, want problem 1", doc.Status, doc.ExitCode)
	}

	// doctor --fix finishes the retire.
	doc = m.doctorJSON(0, "doctor", "--fix", "--json")
	fixed := false
	for _, f := range doc.Fixed {
		if f.Path == "~/.claude/CLAUDE.md" && strings.Contains(f.Message, "interrupted retire") {
			fixed = true
		}
	}
	if !fixed {
		t.Fatalf("fixed = %+v, want the interrupted retire of CLAUDE.md", doc.Fixed)
	}
	if _, err := os.Lstat(m.home(".claude/CLAUDE.md")); !os.IsNotExist(err) {
		t.Errorf("CLAUDE.md still there after --fix: %v", err)
	}
	if left, _ := filepath.Glob(m.home(".claude/.CLAUDE.md.quiver-retire-*")); len(left) != 0 {
		t.Errorf("renamed copies left after --fix: %v", left)
	}
	// The original is in the restore record and the pending entry is gone.
	originals, err := os.ReadFile(m.home(".local/state/quiver/originals.json")) // #nosec G304 -- test file
	if err != nil || !strings.Contains(string(originals), "CLAUDE.md") {
		t.Errorf("originals.json = %s (%v), want CLAUDE.md", originals, err)
	}
	j := mustJournal(t, m)
	if j.Pending != nil && len(j.Pending.Retire) > 0 {
		for _, e := range j.Pending.Retire {
			if e.Path == m.home(".claude/CLAUDE.md") {
				t.Errorf("pending retire entry for CLAUDE.md still in the journal")
			}
		}
	}
	errs := doc.check("import").findings("retire_leftover")
	if len(errs) != 0 {
		t.Errorf("retire_leftover still reported after --fix: %+v", errs)
	}
	orig := doc.check("import").findings("originals")
	if len(orig) != 1 || orig[0].Status != "info" {
		t.Errorf("originals info = %+v", orig)
	}
}

// TestDoctorAgainstRealServer: enroll → sync → problems → doctor --json (exit 1) → doctor --fix (only the link
// and permissions repaired) → GET /machines/{id} shows the summary (drift 1, duplicate_id among the errors,
// plain_text_secrets, local_skills) and the raw response has no secret value or secret key path; a sync after
// that leaves plain_text_secrets null.
func TestDoctorAgainstRealServer(t *testing.T) {
	rs := newRealServer(t)
	rs.profile()
	var outputs strings.Builder
	m := rs.machine(t, &outputs)
	m.grantProfile = "personal"
	m.sb.WriteFile(t, m.home(".config/opencode/opencode.json"), "// my config\n{\n  \"theme\": \"dark\" // keep\n}\n")
	if err := os.MkdirAll(m.home(".claude/rules"), 0o750); err != nil {
		t.Fatal(err)
	}
	m.sb.WriteFile(t, m.home(".codex/AGENTS.md"), "# my codex notes\n")
	m.sb.WriteFile(t, m.home(".agents/skills/other-tool/SKILL.md"), "theirs\n")
	m.enroll("personal")
	m.mustRun(false, "", "sync", "--yes", "--adopt")

	// Problems: drift, a missing link, a Codex duplicate, AGENTS.override.md, a fake secret, loose state.json.
	if err := os.WriteFile(m.home(".claude/rules/quiver.md"), []byte("my edit\n"), 0o644); err != nil { // #nosec G306 -- test drift edit
		t.Fatal(err)
	}
	if err := os.Remove(m.home(".claude/skills/demo")); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(m.sb.Paths.SkillDir("demo"), "SKILL.md")
	sbSkill, err := os.ReadFile(store) // #nosec G304 -- test file
	if err != nil {
		t.Fatal(err)
	}
	m.sb.WriteFile(t, m.home(".codex/skills/demo/SKILL.md"), string(sbSkill))
	m.sb.WriteFile(t, m.home(".codex/AGENTS.override.md"), "override\n")
	secret := "sk-" + doctorRand(40)
	ocPath := m.home(".config/opencode/opencode.json")
	ocOrig := m.sb.ReadFile(t, ocPath)
	ocContent := strings.Replace(ocOrig, `"theme": "dark"`, `"theme": "dark", "mcp": {"notes": {"type": "local", "environment": {"NOTES_TOKEN": "`+secret+`"}}}`, 1)
	if ocContent == ocOrig {
		t.Fatalf("opencode.json wasn't rewritten:\n%s", ocOrig)
	}
	m.sb.WriteFile(t, ocPath, ocContent)
	if err := os.Chmod(m.sb.Paths.StateFile(), 0o644); err != nil {
		t.Fatal(err)
	}

	doc := m.doctorJSON(1, "doctor", "--json")
	if doc.Status != "problem" || doc.ExitCode != 1 {
		t.Errorf("doctor = %s exit %d, want problem 1", doc.Status, doc.ExitCode)
	}
	if len(doc.check("managed").findings("drift")) != 1 || len(doc.check("managed").findings("missing")) != 1 {
		t.Errorf("managed = %+v", doc.check("managed"))
	}
	if len(doc.check("secrets").findings("plain_text_secret")) != 1 {
		t.Errorf("secrets = %+v", doc.check("secrets"))
	}

	// --fix: only the link and the state.json mode are repaired.
	doc = m.doctorJSON(1, "doctor", "--fix", "--json")
	fixed := map[string]bool{}
	for _, f := range doc.Fixed {
		fixed[f.Path] = true
	}
	if len(fixed) != 2 || !fixed["~/.claude/skills/demo"] || !fixed["~/.local/state/quiver/state.json"] {
		t.Errorf("fixed = %+v, want the claude link and state.json only", doc.Fixed)
	}
	if link, err := os.Readlink(m.home(".claude/skills/demo")); err != nil || link != m.sb.Paths.SkillDir("demo") {
		t.Errorf("claude skill link after --fix: %q %v", link, err)
	}
	if fi, err := os.Lstat(m.sb.Paths.StateFile()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("state.json mode after --fix: %v %v", fi.Mode().Perm(), err)
	}
	if got := m.sb.ReadFile(t, m.home(".claude/rules/quiver.md")); got != "my edit\n" {
		t.Errorf("drift edit changed by --fix: %q", got)
	}
	if got := m.sb.ReadFile(t, ocPath); got != ocContent {
		t.Errorf("opencode.json changed by --fix")
	}
	if got := m.sb.ReadFile(t, m.home(".codex/AGENTS.override.md")); got != "override\n" {
		t.Errorf("AGENTS.override.md changed by --fix")
	}

	// GET /machines/{id}: the stored report.
	var list struct {
		Machines []struct {
			ID string `json:"id"`
		} `json:"machines"`
	}
	_ = json.Unmarshal(rs.console("GET", "/machines", nil), &list)
	if len(list.Machines) != 1 {
		t.Fatalf("machines = %+v", list.Machines)
	}
	raw := rs.console("GET", "/machines/"+list.Machines[0].ID, nil)
	type machineInfo struct {
		LocalSkills []string `json:"local_skills"`
		Doctor      *struct {
			Drift            []map[string]any `json:"drift"`
			Errors           []map[string]any `json:"errors"`
			PlainTextSecrets *int             `json:"plain_text_secrets"`
		} `json:"doctor"`
	}
	var got struct {
		Machine machineInfo `json:"machine"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	machine := got.Machine
	if machine.Doctor == nil || len(machine.Doctor.Drift) != 1 || machine.Doctor.Drift[0]["path"] != "~/.claude/rules/quiver.md" {
		t.Fatalf("machine doctor drift = %+v\n%s", machine.Doctor, raw)
	}
	hasDup := false
	for _, e := range machine.Doctor.Errors {
		if e["kind"] == "duplicate_id" {
			hasDup = true
		}
	}
	if !hasDup {
		t.Errorf("machine doctor errors = %+v, want duplicate_id", machine.Doctor.Errors)
	}
	if machine.Doctor.PlainTextSecrets == nil || *machine.Doctor.PlainTextSecrets != 1 {
		t.Errorf("plain_text_secrets = %v, want 1", machine.Doctor.PlainTextSecrets)
	}
	hasLocal := false
	for _, id := range machine.LocalSkills {
		if id == "other-tool" {
			hasLocal = true
		}
	}
	if !hasLocal {
		t.Errorf("local_skills = %v, want other-tool", machine.LocalSkills)
	}
	body := string(raw)
	for _, bad := range []string{secret, "NOTES_TOKEN", "mcp.notes"} {
		if strings.Contains(body, bad) {
			t.Errorf("the machine response contains %q:\n%s", bad, body)
		}
	}

	// A sync afterwards leaves plain_text_secrets null and keeps local_skills.
	m.mustRun(false, "", "sync", "--yes")
	raw = rs.console("GET", "/machines/"+list.Machines[0].ID, nil)
	got.Machine = machineInfo{}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Machine.Doctor == nil || got.Machine.Doctor.PlainTextSecrets != nil {
		t.Errorf("after a sync plain_text_secrets = %v, want null", got.Machine.Doctor)
	}
	hasLocal = false
	for _, id := range got.Machine.LocalSkills {
		if id == "other-tool" {
			hasLocal = true
		}
	}
	if !hasLocal {
		t.Errorf("after a sync local_skills = %v, want other-tool kept", got.Machine.LocalSkills)
	}
}
