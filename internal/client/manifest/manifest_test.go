package manifest

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const h = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestParseSkillIDs(t *testing.T) {
	for _, id := range []string{"../x", "/abs", "Upper", "a/b", "", "-x", "x-", "a--b", "a b", strings.Repeat("a", 65), "é"} {
		m, _ := json.Marshal(Manifest{Skills: []Skill{{ID: id}}})
		if _, err := Parse(m); err == nil {
			t.Errorf("accepted skill ID %q", id)
		}
	}
	m, _ := json.Marshal(Manifest{Revision: 3, Skills: []Skill{{ID: "swiftui-specialist", Tree: "sha256:" + h}, {ID: "a1"}}})
	got, err := Parse(m)
	if err != nil || got.Revision != 3 || len(got.Blobs()) != 1 {
		t.Fatalf("valid manifest: %+v %v", got, err)
	}
	m, _ = json.Marshal(Manifest{Skills: []Skill{{ID: "x", Tree: "sha256:nothex"}}})
	if _, err := Parse(m); err == nil {
		t.Error("accepted a bad tree hash")
	}
	if _, err := Parse([]byte("{")); err == nil {
		t.Error("accepted broken JSON")
	}
}

func tree(paths ...string) []byte {
	var es []TreeEntry
	for _, p := range paths {
		es = append(es, TreeEntry{Path: p, Mode: "0644", Blob: h})
	}
	b, _ := json.Marshal(es)
	return b
}

func TestParseTreeCollisions(t *testing.T) {
	bad := [][]string{
		{"SKILL.md", "skill.md"},
		{"caf\u00e9.md", "cafe\u0301.md"}, // NFC vs NFD
		{"a", "a/b"},
		{"A", "a/b"},
	}
	for _, ps := range bad {
		if _, err := ParseTree(tree(ps...)); err == nil {
			t.Errorf("accepted %q", ps)
		}
	}
	if _, err := ParseTree(tree("SKILL.md", "refs/a.md", "refs/b.md")); err != nil {
		t.Fatal(err)
	}
	many := make([]string, MaxTreeFiles+1)
	for i := range many {
		many[i] = fmt.Sprintf("f%04d", i)
	}
	if _, err := ParseTree(tree(many[:MaxTreeFiles]...)); err != nil {
		t.Fatalf("%d files: %v", MaxTreeFiles, err)
	}
	if _, err := ParseTree(tree(many...)); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Error("accepted more than MaxTreeFiles files")
	}
}

func TestExecutable(t *testing.T) {
	if !(TreeEntry{Mode: "0755"}).Executable() || (TreeEntry{Mode: "0644"}).Executable() || (TreeEntry{Mode: "x"}).Executable() {
		t.Fatal("Executable")
	}
}
