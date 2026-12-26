// Package manifest resolves a profile (its parent, items, pins and current versions) into the manifest a
// machine applies (docs/02-architecture.md#desired-state--manifest--apply, ADR-003). Everything here is pure:
// the database is read by the domain layer, which hands Resolve a Profile tree and a Catalog.
//
// Resolution rules:
//   - The parent's items come first. A child `exclude` removes an inherited item; a child `include` adds an
//     item, and replaces an inherited item for the same kind and ref (for example to change its pin).
//   - Parent profiles have no parent themselves: one level of inheritance only.
//   - An item's pin {"version": N} selects that version; without a pin the current version is used.
//   - Archived skills and fragments are left out.
//   - Fragments are rendered in position order, then by slug. A fragment with no targets applies to every
//     target; otherwise only to the targets it names.
//   - Skills are sorted by ID; the output is deterministic.
//
// The manifest's `instructions` map holds, per target, the ordered list of fragment body hashes as
// "sha256:<hex>". The CLI fetches each body blob and prepends the generated header
// (docs/06-agent-targets.md#instructions). Fragments whose body is empty still appear.
package manifest

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"uuid"

	"github.com/zeyrie/quiver/internal/apperr"
)

// Target names (docs/06-agent-targets.md).
const (
	TargetOpenCode   = "opencode"
	TargetClaudeCode = "claude-code"
	TargetCodex      = "codex"
	TargetAgents     = "agents"
)

// AllTargets lists the targets in their canonical order.
var AllTargets = []string{TargetOpenCode, TargetClaudeCode, TargetCodex, TargetAgents}

// Item kinds and modes (docs/03-data-model.md#profiles).
const (
	KindSkill               = "skill"
	KindInstructionFragment = "instruction_fragment"
	ModeInclude             = "include"
	ModeExclude             = "exclude"
)

// OriginOwn is the origin of own skills. Source and local origins arrive with their phases.
const OriginOwn = "own"

// ValidTarget reports whether s names an agent target.
func ValidTarget(s string) bool { return slices.Contains(AllTargets, s) }

// CanonicalTargets validates and deduplicates targets, returning them in canonical order. The result is never
// nil: an empty input gives an empty non-nil slice.
func CanonicalTargets(targets []string) ([]string, error) {
	seen := make(map[string]struct{}, len(targets))
	for _, t := range targets {
		if !ValidTarget(t) {
			return nil, apperr.Invalid("targets", fmt.Sprintf("unknown target %q; use %s", t, strings.Join(AllTargets, ", ")))
		}
		seen[t] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for _, t := range AllTargets {
		if _, ok := seen[t]; ok {
			out = append(out, t)
		}
	}
	return out, nil
}

// Pin selects a specific version of a skill or fragment. A nil Pin means the current version.
type Pin struct {
	Version int `json:"version,omitempty"`
}

// Item is one profile item.
type Item struct {
	Kind string
	// RefID is the skill or instruction_fragment ID.
	RefID uuid.UUID
	Mode  string
	Pin   *Pin
}

// Profile is a profile with its items and optional parent.
type Profile struct {
	Slug     string
	Targets  []string
	Revision int64
	Parent   *Profile
	Items    []Item
}

// SkillVersion is one version of a skill.
type SkillVersion struct {
	Version int
	Tree    string // "sha256:<hex>"
}

// Skill is a skill in the catalog, keyed in Catalog.Skills by its ID.
type Skill struct {
	Slug     string
	Origin   string
	Current  int
	Archived bool
	Versions map[int]SkillVersion
}

// FragmentVersion is one version of an instruction fragment.
type FragmentVersion struct {
	Version    int
	BodySHA256 string // "sha256:<hex>"
}

// Fragment is an instruction fragment in the catalog, keyed in Catalog.Fragments by its ID.
type Fragment struct {
	Slug     string
	Title    string
	Position int
	Targets  []string // nil or empty = all targets
	Current  int
	Archived bool
	Versions map[int]FragmentVersion
}

// Catalog holds the skills and fragments a profile may refer to.
type Catalog struct {
	Skills    map[uuid.UUID]Skill
	Fragments map[uuid.UUID]Fragment
}

// SkillEntry is one skill in the manifest.
type SkillEntry struct {
	ID      string `json:"id" doc:"Skill ID; the directory name in every agent tool"`
	Origin  string `json:"origin" doc:"Where the skill comes from: own, source or local"`
	Version int    `json:"version" doc:"Version of an own skill's tree"`
	Tree    string `json:"tree" doc:"Content hash of the skill tree, sha256:<hex>"`
}

// Manifest is the resolved desired state of a machine on a profile (docs/02-architecture.md). MCP servers and
// secrets arrive with their phases; the fields stay as empty arrays so clients can rely on their presence.
type Manifest struct {
	Revision     int64               `json:"revision"`
	Profile      string              `json:"profile"`
	Targets      []string            `json:"targets"`
	Skills       []SkillEntry        `json:"skills"`
	Instructions map[string][]string `json:"instructions"`
	MCP          []any               `json:"mcp"`
	Secrets      []any               `json:"secrets"`
}

type itemKey struct {
	kind  string
	refID uuid.UUID
}

// Resolve turns a profile tree and the catalog into its manifest. It returns apperr errors when the profile
// is malformed or points at something missing.
func Resolve(p Profile, cat Catalog) (Manifest, error) {
	targets, err := CanonicalTargets(p.Targets)
	if err != nil {
		return Manifest{}, err
	}
	effective, err := effectiveItems(p)
	if err != nil {
		return Manifest{}, err
	}

	manifest := Manifest{
		Revision:     p.Revision,
		Profile:      p.Slug,
		Targets:      targets,
		Skills:       []SkillEntry{},
		Instructions: make(map[string][]string, len(targets)),
		MCP:          []any{},
		Secrets:      []any{},
	}
	for _, t := range targets {
		manifest.Instructions[t] = []string{}
	}

	type resolvedFragment struct {
		id       uuid.UUID
		fragment Fragment
		body     string
	}
	var fragments []resolvedFragment

	for _, item := range effective {
		switch item.Kind {
		case KindSkill:
			skill, ok := cat.Skills[item.RefID]
			if !ok {
				return Manifest{}, apperr.Conflict("missing_item",
					fmt.Sprintf("profile %q includes skill %s, which doesn't exist", p.Slug, item.RefID))
			}
			if skill.Archived {
				continue
			}
			version, err := resolveVersion(p.Slug, "skill", skill.Slug, skill.Current, func(v int) bool {
				_, ok := skill.Versions[v]
				return ok
			}, item.Pin)
			if err != nil {
				return Manifest{}, err
			}
			v, ok := skill.Versions[version]
			if !ok {
				return Manifest{}, apperr.Conflict("version_not_found",
					fmt.Sprintf("skill %q has no version %d", skill.Slug, version))
			}
			origin := skill.Origin
			if origin == "" {
				origin = OriginOwn
			}
			manifest.Skills = append(manifest.Skills, SkillEntry{
				ID:      skill.Slug,
				Origin:  origin,
				Version: version,
				Tree:    v.Tree,
			})
		case KindInstructionFragment:
			fragment, ok := cat.Fragments[item.RefID]
			if !ok {
				return Manifest{}, apperr.Conflict("missing_item",
					fmt.Sprintf("profile %q includes instruction fragment %s, which doesn't exist", p.Slug, item.RefID))
			}
			if fragment.Archived {
				continue
			}
			version, err := resolveVersion(p.Slug, "instruction fragment", fragment.Slug, fragment.Current, func(v int) bool {
				_, ok := fragment.Versions[v]
				return ok
			}, item.Pin)
			if err != nil {
				return Manifest{}, err
			}
			v, ok := fragment.Versions[version]
			if !ok {
				return Manifest{}, apperr.Conflict("version_not_found",
					fmt.Sprintf("instruction fragment %q has no version %d", fragment.Slug, version))
			}
			fragments = append(fragments, resolvedFragment{id: item.RefID, fragment: fragment, body: v.BodySHA256})
		default:
			return Manifest{}, apperr.Invalid("items", fmt.Sprintf("unknown profile item kind %q", item.Kind))
		}
	}

	sort.Slice(manifest.Skills, func(i, j int) bool { return manifest.Skills[i].ID < manifest.Skills[j].ID })
	sort.Slice(fragments, func(i, j int) bool {
		a, b := fragments[i], fragments[j]
		switch {
		case a.fragment.Position != b.fragment.Position:
			return a.fragment.Position < b.fragment.Position
		case a.fragment.Slug != b.fragment.Slug:
			return a.fragment.Slug < b.fragment.Slug
		default:
			return a.id.String() < b.id.String()
		}
	})
	for _, f := range fragments {
		for _, t := range targets {
			if len(f.fragment.Targets) == 0 || slices.Contains(f.fragment.Targets, t) {
				manifest.Instructions[t] = append(manifest.Instructions[t], f.body)
			}
		}
	}
	return manifest, nil
}

// effectiveItems applies parent inheritance, excludes and child overrides, returning items sorted by kind and
// ref ID so resolution doesn't depend on database order.
func effectiveItems(p Profile) ([]Item, error) {
	if p.Parent != nil && p.Parent.Parent != nil {
		return nil, apperr.Invalid("parent", "a profile can have only one level of inheritance")
	}
	effective := map[itemKey]Item{}
	apply := func(items []Item) error {
		for _, it := range items {
			if err := validateItem(it); err != nil {
				return err
			}
			key := itemKey{kind: it.Kind, refID: it.RefID}
			switch it.Mode {
			case ModeInclude:
				effective[key] = it
			case ModeExclude:
				delete(effective, key)
			}
		}
		return nil
	}
	if p.Parent != nil {
		if err := apply(p.Parent.Items); err != nil {
			return nil, err
		}
	}
	if err := apply(p.Items); err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(effective))
	for _, it := range effective {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].RefID.String() < out[j].RefID.String()
	})
	return out, nil
}

func validateItem(it Item) error {
	switch it.Kind {
	case KindSkill, KindInstructionFragment:
	default:
		return apperr.Invalid("items", fmt.Sprintf("unknown profile item kind %q", it.Kind))
	}
	switch it.Mode {
	case ModeInclude, ModeExclude:
	default:
		return apperr.Invalid("items", fmt.Sprintf("unknown profile item mode %q", it.Mode))
	}
	if it.Pin != nil && it.Pin.Version < 1 {
		return apperr.Invalid("pin", "a pin's version must be at least 1")
	}
	return nil
}

func resolveVersion(profileSlug, kind, name string, current int, hasVersion func(int) bool, pin *Pin) (int, error) {
	if pin != nil {
		if !hasVersion(pin.Version) {
			return 0, apperr.Conflict("pin_not_found",
				fmt.Sprintf("profile %q pins %s %q to version %d, which doesn't exist", profileSlug, kind, name, pin.Version))
		}
		return pin.Version, nil
	}
	if current < 1 {
		return 0, apperr.Conflict("version_not_found",
			fmt.Sprintf("%s %q has no current version", kind, name))
	}
	return current, nil
}

// InstructionHeader is the generated header line at the top of every rendered instructions document
// (docs/06-agent-targets.md): the profile and its revision, and where to edit it. It has no trailing newline; the
// rendered file has the header line, a newline, then a blank line and the fragments when there are any.
func InstructionHeader(profile string, revision int64) string {
	return fmt.Sprintf("<!-- Managed by quiver (profile: %s, revision %d). Edit it in the Quiver console. -->", profile, revision)
}
