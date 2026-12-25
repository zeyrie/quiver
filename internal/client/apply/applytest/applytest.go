// Package applytest has a fake target and a fake config editor that exercise every item kind, for engine,
// sync and end-to-end tests. Nothing here is used by the real CLI.
package applytest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/manifest"
)

// FakeName is the fake target's name; enable it by listing it in the manifest's targets.
const FakeName = "fake"

// Fake is a target writing under ~/.fake. With Items set, it returns those; otherwise it derives items from
// the manifest so tests can change desired content by changing the manifest:
//
//	~/.fake/settings.txt         File      "profile=<profile>\n"
//	~/.fake/cache/               Dir
//	~/.fake/skills/<id>          Symlink → ~/.local/share/quiver/skills/<id> (skills with a tree)
//	~/.fake/AGENTS.md            ManagedBlock with the base instructions blob
//	~/.fake/config.json          ConfigEdit "mcp.<name>" = {"url": …} per MCP server
type Fake struct {
	Items func(env apply.Env) []apply.Item
}

// Name implements apply.Target.
func (Fake) Name() string { return FakeName }

// Root is the fake target's directory.
func Root(home string) string { return filepath.Join(home, ".fake") }

// Roots implements apply.Target.
func (Fake) Roots(env apply.Env) []string { return []string{Root(env.Paths.Home)} }

// Editors implements apply.EditorProvider.
func (Fake) Editors(apply.Env) []apply.ConfigEditor { return []apply.ConfigEditor{JSONEditor{}} }

// Markers for the fake managed block.
const (
	Begin = "<!-- quiver:begin -->"
	End   = "<!-- quiver:end -->"
)

// Desired implements apply.Target.
func (f Fake) Desired(_ context.Context, env apply.Env) ([]apply.Item, error) {
	if f.Items != nil {
		return f.Items(env), nil
	}
	root := Root(env.Paths.Home)
	m := env.Manifest
	items := []apply.Item{
		apply.File(filepath.Join(root, "settings.txt"), []byte("profile="+m.Profile+"\n"), 0o644),
		apply.Dir(filepath.Join(root, "cache"), 0o755),
	}
	for _, s := range m.Skills {
		if s.Tree != "" {
			items = append(items, apply.Symlink(filepath.Join(root, "skills", s.ID), env.SkillDir(s.ID)))
		}
	}
	if hashes := m.Instructions[manifest.TargetOpenCode]; len(hashes) > 0 {
		body, err := env.Blobs.Get(hashes[0])
		if err != nil {
			return nil, err
		}
		items = append(items, apply.Block(filepath.Join(root, "AGENTS.md"), Begin, End, body))
	}
	for _, s := range m.MCP {
		v, _ := json.Marshal(map[string]string{"url": s.URL})
		items = append(items, apply.ConfigKey(filepath.Join(root, "config.json"), "json", "mcp."+s.Name, v))
	}
	return items, nil
}

// JSONEditor edits dotted keys in a JSON object file. It re-encodes the file (it doesn't keep formatting),
// which is fine for tests; real adapters use hujson.
type JSONEditor struct{}

// Name implements apply.ConfigEditor.
func (JSONEditor) Name() string { return "json" }

func load(doc []byte) (map[string]any, error) {
	m := map[string]any{}
	if len(bytes.TrimSpace(doc)) == 0 {
		return m, nil
	}
	if err := json.Unmarshal(doc, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// Get implements apply.ConfigEditor.
func (JSONEditor) Get(doc []byte, keyPath string) ([]byte, bool, error) {
	m, err := load(doc)
	if err != nil {
		return nil, false, err
	}
	var cur any = m
	for _, k := range strings.Split(keyPath, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false, nil
		}
		if cur, ok = obj[k]; !ok {
			return nil, false, nil
		}
	}
	b, err := json.Marshal(cur)
	return b, err == nil, err
}

// Set implements apply.ConfigEditor.
func (JSONEditor) Set(doc []byte, keyPath string, value []byte) ([]byte, error) {
	m, err := load(doc)
	if err != nil {
		return nil, err
	}
	var v any
	if err := json.Unmarshal(value, &v); err != nil {
		return nil, err
	}
	keys := strings.Split(keyPath, ".")
	obj := m
	for _, k := range keys[:len(keys)-1] {
		next, ok := obj[k].(map[string]any)
		if !ok {
			if _, exists := obj[k]; exists {
				return nil, fmt.Errorf("%s isn't an object", k)
			}
			next = map[string]any{}
			obj[k] = next
		}
		obj = next
	}
	obj[keys[len(keys)-1]] = v
	return marshal(m)
}

// Delete implements apply.ConfigEditor.
func (JSONEditor) Delete(doc []byte, keyPath string) ([]byte, error) {
	m, err := load(doc)
	if err != nil {
		return nil, err
	}
	keys := strings.Split(keyPath, ".")
	obj := m
	for _, k := range keys[:len(keys)-1] {
		next, ok := obj[k].(map[string]any)
		if !ok {
			return doc, nil
		}
		obj = next
	}
	delete(obj, keys[len(keys)-1])
	if len(m) == 1 {
		// Drop the "mcp" object when it's become empty, so a file quiver created ends up empty.
		for k, v := range m {
			if o, ok := v.(map[string]any); ok && len(o) == 0 {
				delete(m, k)
			}
		}
	}
	if len(m) == 0 {
		return []byte("{}\n"), nil
	}
	return marshal(m)
}

// Empty implements apply.ConfigEditor.
func (JSONEditor) Empty(doc []byte) bool {
	m, err := load(doc)
	return err == nil && len(m) == 0
}

// Canonical implements apply.ConfigEditor.
func (JSONEditor) Canonical(value []byte) ([]byte, error) {
	var v any
	if err := json.Unmarshal(value, &v); err != nil {
		return nil, errors.New("value isn't JSON")
	}
	return json.Marshal(v)
}

func marshal(m map[string]any) ([]byte, error) {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}
