package targetkit_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/paths"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

func TestReservedPath(t *testing.T) {
	const home = "/h"
	cases := []struct {
		path string
		want bool
	}{
		// Inside Claude Code's synced skills directory.
		{"/h/.claude/skills/synced", true},
		{"/h/.claude/skills/synced/x/SKILL.md", true},
		// Inside Codex's built-in skills directory.
		{"/h/.codex/skills/.system", true},
		{"/h/.codex/skills/.system/a", true},
		// anthropic-skills* directories in any tool's skills directory.
		{"/h/.claude/skills/anthropic-skills", true},
		{"/h/.claude/skills/anthropic-skills-foo", true},
		{"/h/.agents/skills/anthropic-skills-x", true},
		{"/h/.codex/skills/anthropic-skills-y", true},
		// Not reserved.
		{"/h/.claude/skills/demo", false},
		// "syncedx" shares the prefix but is not the synced directory.
		{"/h/.claude/skills/syncedx", false},
		{"/h/.agents/skills/demo", false},
		{"/other/.claude/skills/synced", false},
		{"/h/.claude/skills", false},
	}
	for _, c := range cases {
		if got := targetkit.ReservedPath(home, c.path); got != c.want {
			t.Errorf("ReservedPath(%q, %q) = %v, want %v", home, c.path, got, c.want)
		}
	}
}

func TestReservedSkillID(t *testing.T) {
	cases := []struct {
		id   string
		want bool
	}{
		{"synced", true},
		{".system", true},
		{"anthropic-skills", true},
		{"anthropic-skills-x", true},
		{"demo", false},
		{"my-synced", false},
	}
	for _, c := range cases {
		if got := targetkit.ReservedSkillID(c.id); got != c.want {
			t.Errorf("ReservedSkillID(%q) = %v, want %v", c.id, got, c.want)
		}
	}
}

func TestSkillLinks(t *testing.T) {
	home := t.TempDir()
	p, err := paths.Resolve(func(k string) string {
		if k == paths.EnvHome {
			return home
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	env := apply.Env{Paths: p}
	m := &manifest.Manifest{Skills: []manifest.Skill{
		{ID: "demo", Tree: "sha256:1"},
		{ID: "synced", Tree: "sha256:2"},
		{ID: "anthropic-skills-x", Tree: "sha256:3"},
		{ID: "notree", Tree: ""},
	}}

	dir := filepath.Join(home, ".claude", "skills")
	links := targetkit.SkillLinks(m, env, dir)
	if len(links) != 1 {
		t.Fatalf("SkillLinks = %d links (%v), want 1", len(links), links)
	}
	want := targetkit.SkillLink{ID: "demo", Path: filepath.Join(dir, "demo"), Target: env.SkillDir("demo")}
	if links[0] != want {
		t.Fatalf("SkillLinks[0] = %+v, want %+v", links[0], want)
	}
	if links[0].Target != filepath.Join(home, ".local", "share", "quiver", "skills", "demo") {
		t.Fatalf("Target = %q", links[0].Target)
	}

	if got := targetkit.SkillLinks(nil, env, dir); got != nil {
		t.Fatalf("SkillLinks(nil) = %v, want nil", got)
	}
}

func TestInstalledNilLookPathFindsNoBinaries(t *testing.T) {
	home := t.TempDir()
	// Nil lookPath must find no binaries even when they are on the real PATH: detection by files only,
	// and the fresh temp home has none.
	for _, tool := range []string{"opencode", "claude-code", "codex", "agents"} {
		if targetkit.Installed(tool, targetkit.Paths{Home: home}, nil) {
			t.Errorf("Installed(%q, emptyHome, nil) = true, want false", tool)
		}
	}
}

func TestInstalledStubLookPath(t *testing.T) {
	home := t.TempDir()
	stub := func(name string) (string, error) {
		if name == "codex" {
			return "/bin/x", nil
		}
		return "", errors.New("not found")
	}
	if !targetkit.Installed("codex", targetkit.Paths{Home: home}, stub) {
		t.Error(`Installed("codex") with codex on PATH = false, want true`)
	}
	if !targetkit.Installed("agents", targetkit.Paths{Home: home}, stub) {
		t.Error(`Installed("agents") with only codex on PATH = false, want true`)
	}
	if targetkit.Installed("opencode", targetkit.Paths{Home: home}, stub) {
		t.Error(`Installed("opencode") with only codex on PATH = true, want false`)
	}
}

// blockOfSize returns a body of 'x' characters ending in "\n" such that
// apply.SetBlock(existing, CodexBlockBegin, CodexBlockEnd, body) has length n. It fails the test when the
// requested size can't be met exactly.
func blockOfSize(t *testing.T, existing []byte, n int) []byte {
	t.Helper()
	probe, err := apply.SetBlock(existing, targetkit.CodexBlockBegin, targetkit.CodexBlockEnd, []byte("x\n"))
	if err != nil {
		t.Fatalf("SetBlock probe: %v", err)
	}
	overhead := len(probe) - len("x\n")
	k := n - overhead
	if k < 1 {
		t.Fatalf("blockOfSize(%d): body length %d < 1 (overhead %d)", n, k, overhead)
	}
	body := append([]byte(strings.Repeat("x", k-1)), '\n')
	out, err := apply.SetBlock(existing, targetkit.CodexBlockBegin, targetkit.CodexBlockEnd, body)
	if err != nil {
		t.Fatalf("SetBlock: %v", err)
	}
	if len(out) != n {
		t.Fatalf("SetBlock output is %d bytes, want exactly %d", len(out), n)
	}
	return body
}

func TestCheckCodexAgentsSizeBoundary(t *testing.T) {
	if targetkit.MaxCodexAgentsBytes != 32768 {
		t.Fatalf("MaxCodexAgentsBytes = %d, want 32768", targetkit.MaxCodexAgentsBytes)
	}
	existingDocs := []struct {
		name     string
		existing []byte
	}{
		{"fresh file", nil},
		{"user text no block", []byte("# my notes\n")},
		{"existing block with text around", []byte("# before\n\n" + targetkit.CodexBlockBegin + "\nold body that is fairly long and takes up some room\n" + targetkit.CodexBlockEnd + "\n\n# after\n")},
		{"marker lines with surrounding whitespace", []byte("  " + targetkit.CodexBlockBegin + "  \nold\n\t" + targetkit.CodexBlockEnd + "\n")},
	}
	for _, d := range existingDocs {
		t.Run(d.name, func(t *testing.T) {
			for _, n := range []int{targetkit.MaxCodexAgentsBytes - 1, targetkit.MaxCodexAgentsBytes} {
				body := blockOfSize(t, d.existing, n)
				err := targetkit.CheckCodexAgentsSize(d.existing, body)
				if n < targetkit.MaxCodexAgentsBytes {
					if err != nil {
						t.Errorf("size %d: unexpected error: %v", n, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "32 KiB") {
					t.Errorf("size %d: err = %v, want an error mentioning 32 KiB", n, err)
				}
			}
		})
	}
}

func TestCheckCodexAgentsSizeMalformedLeftToEngine(t *testing.T) {
	malformed := []byte("<!-- quiver:begin -->\nbroken\n")
	if err := targetkit.CheckCodexAgentsSize(malformed, []byte(strings.Repeat("x", 10*targetkit.MaxCodexAgentsBytes)+"\n")); err != nil {
		t.Fatalf("malformed existing: err = %v, want nil (the engine reports it)", err)
	}
}
