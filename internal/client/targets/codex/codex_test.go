package codex_test

import (
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/config"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/codex"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit/targettest"
)

func TestFreshInstallAndUpdate(t *testing.T) {
	h := targettest.New(t)
	h.Install("codex")
	h.Targets(manifest.TargetCodex)
	h.SetInstructions(manifest.TargetCodex, "Be kind.\n", "Be brief.\n")
	h.Rev()

	p := h.Plan()
	if c := targettest.Find(p, h.Home(".codex/AGENTS.md"), ""); c == nil || c.Action != apply.ActionCreate {
		t.Fatalf("AGENTS.md block: %v", c)
	}
	h.Apply(p, apply.Options{})
	targettest.Golden(t, h, "fresh-AGENTS.md", h.Read(".codex/AGENTS.md"))
	if h.Owner(".codex/AGENTS.md") != codex.Name {
		t.Fatalf("owner: %+v", h.State().Items)
	}
	if p := h.Plan(); p.Pending() {
		t.Fatalf("second plan not clean: %v", targettest.Actions(p))
	}

	// Update: the block changes, the file is backed up first.
	h.SetInstructions(manifest.TargetCodex, "Be precise.\n")
	h.Rev()
	res := h.Sync()
	if res.BackupDir == "" || !strings.Contains(h.Read(".codex/AGENTS.md"), "Be precise.") {
		t.Fatalf("update: %v", res)
	}

	// Removal: the instructions key goes from the manifest; the block goes, the file quiver created goes.
	delete(h.M.Instructions, manifest.TargetCodex)
	h.Rev()
	h.Sync()
	if h.Exists(".codex/AGENTS.md") {
		t.Fatal("AGENTS.md created by quiver kept after the instructions were removed")
	}
}

func TestExistingUserTextKept(t *testing.T) {
	h := targettest.New(t)
	h.Install("codex")
	h.Targets(manifest.TargetCodex)
	h.SetInstructions(manifest.TargetCodex, "Be kind.\n")
	h.Rev()
	user := "# My own Codex notes\n\nKeep this exactly.   \n"
	h.Write(".codex/AGENTS.md", user)
	h.Sync()
	got := h.Read(".codex/AGENTS.md")
	if !strings.HasPrefix(got, user) {
		t.Fatalf("user's text changed:\n%q", got)
	}
	if !strings.Contains(got, "<!-- quiver:begin -->\n<!-- Managed by quiver (profile: personal, revision 2)") {
		t.Fatalf("block missing:\n%s", got)
	}
	targettest.Golden(t, h, "existing-AGENTS.md", got)

	// The user adds text below the block: no drift, survives an update.
	h.Write(".codex/AGENTS.md", got+"\n## After\nMy footer.\n")
	h.SetInstructions(manifest.TargetCodex, "Be precise.\n")
	h.Rev()
	h.Sync()
	after := h.Read(".codex/AGENTS.md")
	if !strings.HasPrefix(after, user) || !strings.HasSuffix(after, "\n## After\nMy footer.\n") || !strings.Contains(after, "Be precise.") {
		t.Fatalf("text around the block lost:\n%s", after)
	}

	// Removing the instructions restores the user's file around where the block was.
	delete(h.M.Instructions, manifest.TargetCodex)
	h.Rev()
	h.Sync()
	back := h.Read(".codex/AGENTS.md")
	if !strings.HasPrefix(back, user) || strings.Contains(back, "quiver:begin") || !strings.HasSuffix(back, "My footer.\n") {
		t.Fatalf("after removal:\n%q", back)
	}
}

func TestDriftConflictAndAdopt(t *testing.T) {
	h := targettest.New(t)
	h.Install("codex")
	h.Targets(manifest.TargetCodex)
	h.SetInstructions(manifest.TargetCodex, "Be kind.\n")
	h.Rev()
	h.Sync()

	// Drift: the user edits inside the block; the edit is kept and reported.
	edited := strings.Replace(h.Read(".codex/AGENTS.md"), "Be kind.", "Be kind. And brief.", 1)
	h.Write(".codex/AGENTS.md", edited)
	p := h.Plan()
	if c := targettest.Find(p, h.Home(".codex/AGENTS.md"), ""); c == nil || c.Action != apply.ActionDrift {
		t.Fatalf("drift: %v", c)
	}
	h.Apply(p, apply.Options{})
	if !strings.Contains(h.Read(".codex/AGENTS.md"), "And brief.") {
		t.Fatal("drift overwritten")
	}

	// Conflict: the profile changes the instructions; backup + replace, user's text outside stays.
	h.Write(".codex/AGENTS.md", "# above\n"+h.Read(".codex/AGENTS.md")+"# below\n")
	h.SetInstructions(manifest.TargetCodex, "Be very kind.\n")
	h.Rev()
	p = h.Plan()
	if c := targettest.Find(p, h.Home(".codex/AGENTS.md"), ""); c == nil || c.Action != apply.ActionConflict {
		t.Fatalf("conflict: %v", c)
	}
	res := h.Apply(p, apply.Options{})
	got := h.Read(".codex/AGENTS.md")
	if len(res.Conflicts()) != 1 || res.BackupDir == "" || !strings.Contains(got, "Be very kind.") || !strings.HasPrefix(got, "# above\n") || !strings.HasSuffix(got, "# below\n") {
		t.Fatalf("conflict:\n%s", got)
	}

	// Adopt: a hand-written block is replaced only with confirmation; a missing pair of markers is an error.
	h2 := targettest.New(t)
	h2.Install("codex")
	h2.Targets(manifest.TargetCodex)
	h2.SetInstructions(manifest.TargetCodex, "Be kind.\n")
	h2.Rev()
	h2.Write(".codex/AGENTS.md", "# mine\n<!-- quiver:begin -->\nhand\n<!-- quiver:end -->\n")
	p = h2.Plan()
	c := targettest.Find(p, h2.Home(".codex/AGENTS.md"), "")
	if c == nil || c.Action != apply.ActionAdopt || !c.NeedsConfirm {
		t.Fatalf("adopt: %v", c)
	}
	h2.Apply(p, apply.Options{})
	if !strings.Contains(h2.Read(".codex/AGENTS.md"), "\nhand\n") {
		t.Fatal("adopted without confirmation")
	}
	p = h2.Plan()
	h2.Apply(p, apply.Options{AdoptConfirmed: true})
	if !strings.Contains(h2.Read(".codex/AGENTS.md"), "Be kind.") {
		t.Fatal("adopt not applied")
	}

	// Malformed block (begin without end): planned as an error, file untouched.
	h3 := targettest.New(t)
	h3.Install("codex")
	h3.Targets(manifest.TargetCodex)
	h3.SetInstructions(manifest.TargetCodex, "Be kind.\n")
	h3.Rev()
	h3.Write(".codex/AGENTS.md", "<!-- quiver:begin -->\nbroken\n")
	p = h3.Plan()
	c = targettest.Find(p, h3.Home(".codex/AGENTS.md"), "")
	if c == nil || c.Action != apply.ActionError {
		t.Fatalf("malformed block: %v", c)
	}
	h3.Apply(p, apply.Options{})
	if h3.Read(".codex/AGENTS.md") != "<!-- quiver:begin -->\nbroken\n" {
		t.Fatal("malformed file changed")
	}
}

func TestSizeLimit(t *testing.T) {
	// A block that takes ~/.codex/AGENTS.md past 32 KiB is planned as an error with a clear message; nothing
	// is written and the revision isn't recorded as applied.
	h := targettest.New(t)
	h.Install("codex")
	h.Targets(manifest.TargetCodex)
	h.Rev()
	big := strings.Repeat("x", targetkit.MaxCodexAgentsBytes-10) + "\n"
	h.SetInstructions(manifest.TargetCodex, big)
	p := h.Plan()
	c := targettest.Find(p, h.Home(".codex/AGENTS.md"), "")
	if c == nil || c.Action != apply.ActionError || !strings.Contains(c.Err.Error(), "32 KiB") {
		t.Fatalf("too big: action=%v err=%v", actionOf(c), errOf(c))
	}
	res := h.Apply(p, apply.Options{})
	if len(res.Errors()) == 0 || h.Exists(".codex/AGENTS.md") {
		t.Fatal("too-big block was written")
	}
	if res.AppliedRevision != 0 {
		t.Fatal("revision recorded as applied although the plan had errors")
	}

	// The limit counts the user's text around the block too.
	h2 := targettest.New(t)
	h2.Install("codex")
	h2.Targets(manifest.TargetCodex)
	h2.Rev()
	h2.Write(".codex/AGENTS.md", strings.Repeat("u", targetkit.MaxCodexAgentsBytes-100)+"\n")
	h2.SetInstructions(manifest.TargetCodex, "Be kind.\n")
	p = h2.Plan()
	c = targettest.Find(p, h2.Home(".codex/AGENTS.md"), "")
	if c == nil || c.Action != apply.ActionError || !strings.Contains(c.Err.Error(), "32 KiB") {
		t.Fatalf("too big with user text: action=%v err=%v", actionOf(c), errOf(c))
	}

	// The exact boundary: a file of 32 KiB minus one byte is allowed; 32 KiB exactly is refused.
	hb := targettest.New(t)
	if n := blockSize(t, hb, 100); n <= 0 {
		t.Fatal("blockSize")
	}
	// Find the body length that makes the file exactly 32 KiB minus one byte.
	k := targetkit.MaxCodexAgentsBytes - blockSize(t, hb, 0) - 1
	if got := blockSize(t, hb, k); got != targetkit.MaxCodexAgentsBytes-1 {
		t.Fatalf("blockSize(%d) = %d", k, got)
	}
	h3 := targettest.New(t)
	h3.Install("codex")
	h3.Targets(manifest.TargetCodex)
	h3.Rev()
	h3.SetInstructions(manifest.TargetCodex, strings.Repeat("c", k))
	if c := targettest.Find(h3.Plan(), h3.Home(".codex/AGENTS.md"), ""); c == nil || c.Action != apply.ActionCreate {
		t.Fatalf("32 KiB minus one should be allowed: action=%v err=%v", actionOf(c), errOf(c))
	}
	h3.Sync()
	if size := len(h3.Read(".codex/AGENTS.md")); size != targetkit.MaxCodexAgentsBytes-1 {
		t.Fatalf("size %d, want %d", size, targetkit.MaxCodexAgentsBytes-1)
	}
	h4 := targettest.New(t)
	h4.Install("codex")
	h4.Targets(manifest.TargetCodex)
	h4.Rev()
	h4.SetInstructions(manifest.TargetCodex, strings.Repeat("c", k+1))
	if c := targettest.Find(h4.Plan(), h4.Home(".codex/AGENTS.md"), ""); c == nil || c.Action != apply.ActionError {
		t.Fatalf("32 KiB exactly should be refused: action=%v err=%v", actionOf(c), errOf(c))
	}
}

func actionOf(c *apply.Change) apply.Action {
	if c == nil {
		return ""
	}
	return c.Action
}

func errOf(c *apply.Change) string {
	if c == nil || c.Err == nil {
		return ""
	}
	return c.Err.Error()
}

// blockSize is the size of the ~/.codex/AGENTS.md quiver would write for one fragment of k characters.
func blockSize(t *testing.T, h *targettest.Harness, k int) int {
	t.Helper()
	frag := strings.Repeat("c", k)
	hash := h.AddBlob(frag)
	m := &manifest.Manifest{Revision: 1, Profile: "personal", Instructions: map[string][]string{manifest.TargetCodex: {hash}}}
	body, err := targetkit.RenderInstructions(apply.Env{Home: h.SB.Paths.Home, QuiverHome: h.SB.Paths.QuiverHome, Manifest: m, Blobs: h.Blobs}, manifest.TargetCodex)
	if err != nil {
		t.Fatal(err)
	}
	return len(targetkit.CodexBlockBegin + "\n" + string(body) + targetkit.CodexBlockEnd + "\n")
}

func TestNotInstalledOverrideAndReserved(t *testing.T) {
	h := targettest.New(t)
	h.Targets(manifest.TargetCodex)
	h.SetInstructions(manifest.TargetCodex, "Be kind.\n")
	h.Rev()

	// Not installed: nothing planned for codex.
	p := h.Plan()
	for _, c := range p.Changes {
		if c.Target == codex.Name {
			t.Fatalf("codex planned while not installed: %s", c.Item.Describe(h.SB.Paths.Home))
		}
	}
	h.Apply(p, apply.Options{})
	if h.Exists(".codex") {
		t.Fatal("wrote ~/.codex without the tool installed")
	}

	// enable override (still needs the profile to list it).
	h.Config = config.Targets{Enable: []string{manifest.TargetCodex}}
	h.SaveConfig()
	h.Sync()
	targettest.Golden(t, h, "override-AGENTS.md", h.Read(".codex/AGENTS.md"))

	// Installed but disabled: removed.
	h.Install("codex")
	h.Config = config.Targets{Disable: []string{manifest.TargetCodex}}
	h.SaveConfig()
	h.Sync()
	if h.Exists(".codex/AGENTS.md") {
		t.Fatal("disabled codex file kept")
	}

	// Legacy Codex skills dir and built-in .system are never touched; skills go to ~/.agents/skills.
	h2 := targettest.New(t)
	h2.Install("codex")
	h2.Install("agents")
	h2.Targets(manifest.TargetCodex)
	h2.AddSkill("demo", map[string]string{"SKILL.md": "x"})
	h2.SetInstructions(manifest.TargetCodex, "Be kind.\n")
	h2.Rev()
	h2.Write(".codex/skills/.system/SKILL.md", "system\n")
	h2.Write(".codex/skills/legacy/SKILL.md", "legacy\n")
	h2.Sync()
	if h2.Exists(".codex/skills/demo") {
		t.Fatal("wrote to Codex's legacy ~/.codex/skills")
	}
	if !h2.Exists(".agents/skills/demo") {
		t.Fatal("skill link missing from ~/.agents/skills")
	}
	if h2.Read(".codex/skills/.system/SKILL.md") != "system\n" || h2.Read(".codex/skills/legacy/SKILL.md") != "legacy\n" {
		t.Fatal("touched Codex's skills directory")
	}
}

func TestInstructionsKeyPresentEmpty(t *testing.T) {
	h := targettest.New(t)
	h.Install("codex")
	h.Targets(manifest.TargetCodex)
	h.M.Instructions = map[string][]string{manifest.TargetCodex: {}}
	h.Rev()
	h.Sync()
	want := "<!-- quiver:begin -->\n<!-- Managed by quiver (profile: personal, revision 2). Edit in the console or with `quiver instructions edit`. -->\n<!-- quiver:end -->\n"
	if got := h.Read(".codex/AGENTS.md"); got != want {
		t.Fatalf("header-only block:\n%q\nwant\n%q", got, want)
	}
}

// renderedBody returns the instruction body the manifest currently renders for Codex.
func renderedBody(t *testing.T, h *targettest.Harness) []byte {
	t.Helper()
	body, err := targetkit.RenderInstructions(apply.Env{
		Home: h.SB.Paths.Home, QuiverHome: h.SB.Paths.QuiverHome, Manifest: h.M, Blobs: h.Blobs,
	}, manifest.TargetCodex)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// setFragmentForSize sets the Codex instructions to a single fragment ending in a newline so that, with the
// harness's current revision, applying the rendered block to existing yields a file of exactly n bytes. It
// checks the exact size before returning.
func setFragmentForSize(t *testing.T, h *targettest.Harness, existing []byte, n int) {
	t.Helper()
	// Measure with a two-byte placeholder fragment ("x\n", which ends in a newline so RenderInstructions
	// adds nothing).
	h.SetInstructions(manifest.TargetCodex, "x\n")
	probeBody := renderedBody(t, h)
	probeOut, err := apply.SetBlock(existing, targetkit.CodexBlockBegin, targetkit.CodexBlockEnd, probeBody)
	if err != nil {
		t.Fatalf("SetBlock probe: %v", err)
	}
	overhead := len(probeOut) - len(probeBody)
	bodyLen := n - overhead
	// The fragment contributes all but the 2 bytes of the placeholder and the fixed header/separator.
	fragLen := bodyLen - (len(probeBody) - 2)
	if fragLen < 1 {
		t.Fatalf("size %d: fragment length %d < 1 (overhead %d, body %d)", n, fragLen, overhead, bodyLen)
	}
	h.SetInstructions(manifest.TargetCodex, strings.Repeat("c", fragLen-1)+"\n")
	finalBody := renderedBody(t, h)
	if len(finalBody) != bodyLen {
		t.Fatalf("size %d: rendered body is %d bytes, want %d", n, len(finalBody), bodyLen)
	}
	out, err := apply.SetBlock(existing, targetkit.CodexBlockBegin, targetkit.CodexBlockEnd, finalBody)
	if err != nil {
		t.Fatalf("SetBlock: %v", err)
	}
	if len(out) != n {
		t.Fatalf("SetBlock output is %d bytes, want exactly %d", len(out), n)
	}
}

func TestSizeLimitBoundaryWithExistingBlock(t *testing.T) {
	h := targettest.New(t)
	h.Install("codex")
	h.Targets(manifest.TargetCodex)
	// User text exists before the first sync, so there is an existing block with user text around it.
	h.Write(".codex/AGENTS.md", "# mine\n")
	h.SetInstructions(manifest.TargetCodex, "Be kind.\n")
	h.Rev()
	h.Sync()
	existing := h.Read(".codex/AGENTS.md")
	if !strings.Contains(existing, "quiver:begin") || !strings.HasPrefix(existing, "# mine\n") {
		t.Fatalf("setup: expected an existing block after user text, got:\n%q", existing)
	}
	// Bump the revision once. SetInstructions doesn't change the revision, so the revision used to measure is
	// the revision used to plan.
	h.Rev()

	// Exactly 32 KiB minus one byte: allowed, written, and the block is updated in place.
	setFragmentForSize(t, h, []byte(existing), targetkit.MaxCodexAgentsBytes-1)
	c := targettest.Find(h.Plan(), h.Home(".codex/AGENTS.md"), "")
	if c == nil || c.Action == apply.ActionError {
		t.Fatalf("32 KiB minus one should be allowed: action=%v err=%v", actionOf(c), errOf(c))
	}
	h.Sync()
	got := h.Read(".codex/AGENTS.md")
	if len(got) != targetkit.MaxCodexAgentsBytes-1 {
		t.Fatalf("size %d, want %d", len(got), targetkit.MaxCodexAgentsBytes-1)
	}
	if !strings.HasPrefix(got, "# mine\n") {
		t.Fatalf("user text before the block lost:\n%q", got[:20])
	}

	// Exactly 32 KiB: planned as an error mentioning 32 KiB, and the file on disk is unchanged.
	before := h.Read(".codex/AGENTS.md")
	setFragmentForSize(t, h, []byte(before), targetkit.MaxCodexAgentsBytes)
	c = targettest.Find(h.Plan(), h.Home(".codex/AGENTS.md"), "")
	if c == nil || c.Action != apply.ActionError || !strings.Contains(c.Err.Error(), "32 KiB") {
		t.Fatalf("32 KiB exactly should be refused: action=%v err=%v", actionOf(c), errOf(c))
	}
	if after := h.Read(".codex/AGENTS.md"); after != before {
		t.Fatal("file changed after planning an oversized block")
	}
}
