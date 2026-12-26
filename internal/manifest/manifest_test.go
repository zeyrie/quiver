package manifest_test

import (
	"encoding/json"
	"strings"
	"testing"
	"uuid"

	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/manifest"
)

func id(n byte) uuid.UUID {
	var u uuid.UUID
	u[15] = n
	return u
}

func treeHash(c byte) string {
	return "sha256:" + strings.Repeat(string([]byte{c}), 64)
}

func bodyHash(c byte) string {
	return "sha256:" + strings.Repeat(string([]byte{c}), 64)
}

func catalog() manifest.Catalog {
	return manifest.Catalog{
		Skills: map[uuid.UUID]manifest.Skill{
			id(1): {
				Slug:    "swiftui-specialist",
				Origin:  "own",
				Current: 2,
				Versions: map[int]manifest.SkillVersion{
					1: {Version: 1, Tree: treeHash('a')},
					2: {Version: 2, Tree: treeHash('b')},
				},
			},
			id(2): {
				Slug:    "pdf",
				Origin:  "own",
				Current: 1,
				Versions: map[int]manifest.SkillVersion{
					1: {Version: 1, Tree: treeHash('c')},
				},
			},
			id(3): {
				Slug:     "old",
				Origin:   "own",
				Current:  1,
				Archived: true,
				Versions: map[int]manifest.SkillVersion{1: {Version: 1, Tree: treeHash('d')}},
			},
		},
		Fragments: map[uuid.UUID]manifest.Fragment{
			id(11): {
				Slug:     "base",
				Title:    "Base rules",
				Position: 10,
				Current:  2,
				Versions: map[int]manifest.FragmentVersion{
					1: {Version: 1, BodySHA256: bodyHash('1')},
					2: {Version: 2, BodySHA256: bodyHash('2')},
				},
			},
			id(12): {
				Slug:     "claude-only",
				Title:    "Claude rules",
				Position: 20,
				Targets:  []string{"claude-code"},
				Current:  1,
				Versions: map[int]manifest.FragmentVersion{1: {Version: 1, BodySHA256: bodyHash('3')}},
			},
			id(13): {
				Slug:     "early",
				Title:    "Early rules",
				Position: 5,
				Current:  1,
				Versions: map[int]manifest.FragmentVersion{1: {Version: 1, BodySHA256: bodyHash('4')}},
			},
			id(14): {
				Slug:     "old-rules",
				Title:    "Old rules",
				Position: 1,
				Current:  1,
				Archived: true,
				Versions: map[int]manifest.FragmentVersion{1: {Version: 1, BodySHA256: bodyHash('5')}},
			},
		},
	}
}

func TestCanonicalTargets(t *testing.T) {
	got, err := manifest.CanonicalTargets([]string{"agents", "opencode", "codex", "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "opencode,codex,agents" {
		t.Errorf("CanonicalTargets = %v", got)
	}
	empty, err := manifest.CanonicalTargets(nil)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("empty = %#v, %v", empty, err)
	}
	if _, err := manifest.CanonicalTargets([]string{"opencode", "vim"}); !apperr.IsKind(err, apperr.KindInvalid) {
		t.Errorf("unknown target err = %v", err)
	}
}

func TestResolveEmptyProfile(t *testing.T) {
	m, err := manifest.Resolve(manifest.Profile{
		Slug:     "personal",
		Targets:  []string{"opencode", "claude-code", "codex", "agents"},
		Revision: 7,
	}, catalog())
	if err != nil {
		t.Fatal(err)
	}
	if m.Revision != 7 || m.Profile != "personal" || len(m.Skills) != 0 || len(m.MCP) != 0 || len(m.Secrets) != 0 {
		t.Errorf("manifest = %+v", m)
	}
	if strings.Join(m.Targets, ",") != "opencode,claude-code,codex,agents" {
		t.Errorf("targets = %v", m.Targets)
	}
	for _, target := range m.Targets {
		hashes, ok := m.Instructions[target]
		if !ok || hashes == nil || len(hashes) != 0 {
			t.Errorf("instructions[%s] = %#v, present=%v; want empty non-nil list", target, hashes, ok)
		}
	}
	if len(m.Instructions) != 4 {
		t.Errorf("instructions keys = %v", m.Instructions)
	}
	got, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"revision":7,"profile":"personal","targets":["opencode","claude-code","codex","agents"],"skills":[],"instructions":{"agents":[],"claude-code":[],"codex":[],"opencode":[]},"mcp":[],"secrets":[]}`
	if string(got) != want {
		t.Errorf("JSON = %s\nwant  %s", got, want)
	}
}

func TestResolveSkills(t *testing.T) {
	tests := []struct {
		name    string
		profile manifest.Profile
		want    []manifest.SkillEntry
		wantErr string // apperr code
	}{
		{
			name: "current versions, sorted by ID",
			profile: manifest.Profile{
				Slug:    "p",
				Targets: []string{"opencode"},
				Items: []manifest.Item{
					{Kind: manifest.KindSkill, RefID: id(2), Mode: manifest.ModeInclude},
					{Kind: manifest.KindSkill, RefID: id(1), Mode: manifest.ModeInclude},
				},
			},
			want: []manifest.SkillEntry{
				{ID: "pdf", Origin: "own", Version: 1, Tree: treeHash('c')},
				{ID: "swiftui-specialist", Origin: "own", Version: 2, Tree: treeHash('b')},
			},
		},
		{
			name: "pin selects an older version",
			profile: manifest.Profile{
				Slug:    "p",
				Targets: []string{"opencode"},
				Items: []manifest.Item{
					{Kind: manifest.KindSkill, RefID: id(1), Mode: manifest.ModeInclude, Pin: &manifest.Pin{Version: 1}},
				},
			},
			want: []manifest.SkillEntry{
				{ID: "swiftui-specialist", Origin: "own", Version: 1, Tree: treeHash('a')},
			},
		},
		{
			name: "archived skills are skipped",
			profile: manifest.Profile{
				Slug:    "p",
				Targets: []string{"opencode"},
				Items: []manifest.Item{
					{Kind: manifest.KindSkill, RefID: id(3), Mode: manifest.ModeInclude},
					{Kind: manifest.KindSkill, RefID: id(2), Mode: manifest.ModeInclude},
				},
			},
			want: []manifest.SkillEntry{
				{ID: "pdf", Origin: "own", Version: 1, Tree: treeHash('c')},
			},
		},
		{
			name: "parent items are inherited",
			profile: manifest.Profile{
				Slug:    "child",
				Targets: []string{"opencode"},
				Parent: &manifest.Profile{
					Slug:    "base",
					Targets: []string{"opencode"},
					Items: []manifest.Item{
						{Kind: manifest.KindSkill, RefID: id(1), Mode: manifest.ModeInclude},
					},
				},
				Items: []manifest.Item{
					{Kind: manifest.KindSkill, RefID: id(2), Mode: manifest.ModeInclude},
				},
			},
			want: []manifest.SkillEntry{
				{ID: "pdf", Origin: "own", Version: 1, Tree: treeHash('c')},
				{ID: "swiftui-specialist", Origin: "own", Version: 2, Tree: treeHash('b')},
			},
		},
		{
			name: "child exclude removes inherited skill",
			profile: manifest.Profile{
				Slug:    "child",
				Targets: []string{"opencode"},
				Parent: &manifest.Profile{
					Slug: "base",
					Items: []manifest.Item{
						{Kind: manifest.KindSkill, RefID: id(1), Mode: manifest.ModeInclude},
						{Kind: manifest.KindSkill, RefID: id(2), Mode: manifest.ModeInclude},
					},
				},
				Items: []manifest.Item{
					{Kind: manifest.KindSkill, RefID: id(1), Mode: manifest.ModeExclude},
				},
			},
			want: []manifest.SkillEntry{
				{ID: "pdf", Origin: "own", Version: 1, Tree: treeHash('c')},
			},
		},
		{
			name: "child include overrides the inherited pin",
			profile: manifest.Profile{
				Slug:    "child",
				Targets: []string{"opencode"},
				Parent: &manifest.Profile{
					Slug: "base",
					Items: []manifest.Item{
						{Kind: manifest.KindSkill, RefID: id(1), Mode: manifest.ModeInclude, Pin: &manifest.Pin{Version: 1}},
					},
				},
				Items: []manifest.Item{
					{Kind: manifest.KindSkill, RefID: id(1), Mode: manifest.ModeInclude},
				},
			},
			want: []manifest.SkillEntry{
				{ID: "swiftui-specialist", Origin: "own", Version: 2, Tree: treeHash('b')},
			},
		},
		{
			name: "parent excludes do nothing and an exclude with no parent include is harmless",
			profile: manifest.Profile{
				Slug:    "child",
				Targets: []string{"opencode"},
				Parent: &manifest.Profile{
					Slug: "base",
					Items: []manifest.Item{
						{Kind: manifest.KindSkill, RefID: id(1), Mode: manifest.ModeExclude},
					},
				},
				Items: []manifest.Item{
					{Kind: manifest.KindSkill, RefID: id(2), Mode: manifest.ModeExclude},
					{Kind: manifest.KindSkill, RefID: id(1), Mode: manifest.ModeInclude},
				},
			},
			want: []manifest.SkillEntry{
				{ID: "swiftui-specialist", Origin: "own", Version: 2, Tree: treeHash('b')},
			},
		},
		{
			name: "unknown skill",
			profile: manifest.Profile{
				Slug:  "p",
				Items: []manifest.Item{{Kind: manifest.KindSkill, RefID: id(99), Mode: manifest.ModeInclude}},
			},
			wantErr: "missing_item",
		},
		{
			name: "unknown pinned version",
			profile: manifest.Profile{
				Slug: "p",
				Items: []manifest.Item{
					{Kind: manifest.KindSkill, RefID: id(1), Mode: manifest.ModeInclude, Pin: &manifest.Pin{Version: 9}},
				},
			},
			wantErr: "pin_not_found",
		},
		{
			name: "pin version zero",
			profile: manifest.Profile{
				Slug: "p",
				Items: []manifest.Item{
					{Kind: manifest.KindSkill, RefID: id(1), Mode: manifest.ModeInclude, Pin: &manifest.Pin{}},
				},
			},
			wantErr: "invalid",
		},
		{
			name: "unknown kind",
			profile: manifest.Profile{
				Slug:  "p",
				Items: []manifest.Item{{Kind: "secret", RefID: id(1), Mode: manifest.ModeInclude}},
			},
			wantErr: "invalid",
		},
		{
			name: "unknown mode",
			profile: manifest.Profile{
				Slug:  "p",
				Items: []manifest.Item{{Kind: manifest.KindSkill, RefID: id(1), Mode: "maybe"}},
			},
			wantErr: "invalid",
		},
		{
			name: "two levels of inheritance",
			profile: manifest.Profile{
				Slug: "grandchild",
				Parent: &manifest.Profile{
					Slug:   "child",
					Parent: &manifest.Profile{Slug: "base"},
				},
			},
			wantErr: "invalid",
		},
		{
			name:    "unknown target",
			profile: manifest.Profile{Slug: "p", Targets: []string{"vim"}},
			wantErr: "invalid",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := manifest.Resolve(tt.profile, catalog())
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("Resolve succeeded with %+v, want error %s", m, tt.wantErr)
				}
				if e, ok := apperr.As(err); !ok || e.Code != tt.wantErr {
					t.Errorf("err = %v, want code %s", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(m.Skills) != len(tt.want) {
				t.Fatalf("skills = %+v, want %+v", m.Skills, tt.want)
			}
			for i := range tt.want {
				if m.Skills[i] != tt.want[i] {
					t.Errorf("skills[%d] = %+v, want %+v", i, m.Skills[i], tt.want[i])
				}
			}
		})
	}
}

func TestResolveInstructions(t *testing.T) {
	profile := manifest.Profile{
		Slug:    "personal",
		Targets: []string{"opencode", "claude-code", "codex", "agents"},
		Items: []manifest.Item{
			{Kind: manifest.KindInstructionFragment, RefID: id(12), Mode: manifest.ModeInclude},
			{Kind: manifest.KindInstructionFragment, RefID: id(11), Mode: manifest.ModeInclude},
			{Kind: manifest.KindInstructionFragment, RefID: id(13), Mode: manifest.ModeInclude},
		},
	}
	m, err := manifest.Resolve(profile, catalog())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		// Position 5 (early), 10 (base v2), 20 (claude-only only for claude-code).
		"opencode":    {bodyHash('4'), bodyHash('2')},
		"claude-code": {bodyHash('4'), bodyHash('2'), bodyHash('3')},
		"codex":       {bodyHash('4'), bodyHash('2')},
		"agents":      {bodyHash('4'), bodyHash('2')},
	}
	for target, hashes := range want {
		if strings.Join(m.Instructions[target], ",") != strings.Join(hashes, ",") {
			t.Errorf("instructions[%s] = %v, want %v", target, m.Instructions[target], hashes)
		}
	}

	// Pinning a fragment selects the pinned body.
	pinned := profile
	pinned.Items = []manifest.Item{
		{Kind: manifest.KindInstructionFragment, RefID: id(11), Mode: manifest.ModeInclude, Pin: &manifest.Pin{Version: 1}},
	}
	m, err = manifest.Resolve(pinned, catalog())
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Instructions["opencode"]; len(got) != 1 || got[0] != bodyHash('1') {
		t.Errorf("pinned instructions = %v, want [%s]", got, bodyHash('1'))
	}

	// Child excludes an inherited fragment.
	child := manifest.Profile{
		Slug:    "child",
		Targets: []string{"opencode"},
		Parent: &manifest.Profile{
			Slug: "base",
			Items: []manifest.Item{
				{Kind: manifest.KindInstructionFragment, RefID: id(11), Mode: manifest.ModeInclude},
				{Kind: manifest.KindInstructionFragment, RefID: id(13), Mode: manifest.ModeInclude},
			},
		},
		Items: []manifest.Item{
			{Kind: manifest.KindInstructionFragment, RefID: id(11), Mode: manifest.ModeExclude},
			{Kind: manifest.KindInstructionFragment, RefID: id(12), Mode: manifest.ModeInclude},
		},
	}
	m, err = manifest.Resolve(child, catalog())
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Instructions["opencode"]; len(got) != 1 || got[0] != bodyHash('4') {
		t.Errorf("child instructions = %v, want only early", got)
	}
	if len(m.Instructions) != 1 {
		t.Errorf("only targets of the profile appear: %v", m.Instructions)
	}

	// Archived fragments are skipped.
	archived := manifest.Profile{
		Slug:    "p",
		Targets: []string{"opencode", "codex"},
		Items: []manifest.Item{
			{Kind: manifest.KindInstructionFragment, RefID: id(14), Mode: manifest.ModeInclude},
			{Kind: manifest.KindInstructionFragment, RefID: id(11), Mode: manifest.ModeInclude},
		},
	}
	m, err = manifest.Resolve(archived, catalog())
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"opencode", "codex"} {
		if got := m.Instructions[target]; len(got) != 1 || got[0] != bodyHash('2') {
			t.Errorf("instructions[%s] with an archived fragment = %v, want [%s]", target, got, bodyHash('2'))
		}
	}

	// Unknown fragment.
	bad := manifest.Profile{
		Slug:  "p",
		Items: []manifest.Item{{Kind: manifest.KindInstructionFragment, RefID: id(99), Mode: manifest.ModeInclude}},
	}
	if _, err := manifest.Resolve(bad, catalog()); !apperr.IsCode(err, "missing_item") {
		t.Errorf("missing fragment err = %v", err)
	}
}

func TestResolveIsDeterministic(t *testing.T) {
	profile := manifest.Profile{
		Slug:     "personal",
		Targets:  []string{"agents", "codex", "claude-code", "opencode"},
		Revision: 42,
		Items: []manifest.Item{
			{Kind: manifest.KindSkill, RefID: id(2), Mode: manifest.ModeInclude},
			{Kind: manifest.KindInstructionFragment, RefID: id(12), Mode: manifest.ModeInclude},
			{Kind: manifest.KindSkill, RefID: id(1), Mode: manifest.ModeInclude},
			{Kind: manifest.KindInstructionFragment, RefID: id(11), Mode: manifest.ModeInclude},
		},
	}
	m, err := manifest.Resolve(profile, catalog())
	if err != nil {
		t.Fatal(err)
	}
	first, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		got, err := manifest.Resolve(profile, catalog())
		if err != nil {
			t.Fatal(err)
		}
		second, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if string(second) != string(first) {
			t.Fatalf("output changed between runs:\n%s\n%s", first, second)
		}
	}
	// Targets are emitted in canonical order regardless of input order.
	if strings.Join(m.Targets, ",") != "opencode,claude-code,codex,agents" {
		t.Errorf("targets = %v", m.Targets)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(first, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"revision", "profile", "targets", "skills", "instructions", "mcp", "secrets"} {
		if _, ok := decoded[key]; !ok {
			t.Errorf("manifest JSON lacks %q: %s", key, first)
		}
	}
}
