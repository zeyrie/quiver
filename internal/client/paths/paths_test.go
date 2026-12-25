package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestResolve(t *testing.T) {
	p, err := Resolve(env(map[string]string{"HOME": "/h/u"}))
	if err != nil || p.QuiverHome != "/h/u/.quiver" || p.Home != "/h/u" {
		t.Fatalf("default: %+v %v", p, err)
	}
	p, err = Resolve(env(map[string]string{"HOME": "/h/u/", "QUIVER_HOME": "/data/qv/"}))
	if err != nil || p.QuiverHome != "/data/qv" || p.Home != "/h/u" {
		t.Fatalf("override: %+v %v", p, err)
	}
	bad := []map[string]string{
		{},
		{"HOME": "relative"},
		{"HOME": "/h/u", "QUIVER_HOME": "rel"},
		{"HOME": "/h/u", "QUIVER_HOME": "/h/u"},
		{"HOME": "/h/u", "QUIVER_HOME": "/h/u/"},
		{"HOME": "/h/u", "QUIVER_HOME": "/h"},
		{"HOME": "/h/u", "QUIVER_HOME": "/"},
	}
	for _, m := range bad {
		if _, err := Resolve(env(m)); err == nil {
			t.Errorf("accepted %v", m)
		}
	}
	if p.Skills() != "/data/qv/skills" || p.SkillDir("x") != "/data/qv/skills/x" || p.Store() != "/data/qv/store" {
		t.Fatal("layout")
	}
}

func TestEnsure(t *testing.T) {
	root := t.TempDir()
	p := Paths{Home: root, QuiverHome: filepath.Join(root, ".quiver")}
	if err := os.MkdirAll(p.Secrets(), 0o755); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := p.Ensure(); err != nil {
			t.Fatal(err)
		}
	}
	for dir, want := range map[string]os.FileMode{p.Secrets(): 0o700, p.Backups(): 0o700, p.Skills(): 0o755, p.Store(): 0o755} {
		fi, err := os.Stat(dir)
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %v", dir, fi.Mode().Perm(), err, want)
		}
	}
}
