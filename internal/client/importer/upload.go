package importer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/zeyrie/quiver/internal/client/api"
	"github.com/zeyrie/quiver/internal/content"
)

// Library is the part of the API client import uses, with a machine grant's access token.
type Library interface {
	ListSkills(ctx context.Context) ([]api.Skill, error)
	GetSkill(ctx context.Context, slug string) (*api.SkillDetail, error)
	CreateSkill(ctx context.Context, slug string, p api.SkillPush) (*api.Skill, error)
	AddSkillVersion(ctx context.Context, slug string, p api.SkillPush) error
	Blob(ctx context.Context, sha256hex string) ([]byte, error)
	ListInstructions(ctx context.Context) ([]api.Instruction, error)
	GetInstruction(ctx context.Context, slug string) (*api.InstructionDetail, error)
	CreateInstruction(ctx context.Context, in api.NewInstruction) (*api.Instruction, error)
	GetProfile(ctx context.Context, slug string) (*api.Profile, error)
	CreateProfile(ctx context.Context, slug, name string) (*api.Profile, error)
	ProfileItems(ctx context.Context, slug string) (int64, []api.ProfileItem, error)
	SetProfileItems(ctx context.Context, slug string, base int64, items []api.ProfileItem) (int64, error)
	MoveMachine(ctx context.Context, machineID, profile string) error
}

// FetchLibrary looks up the skill IDs the plan found in the library. A skill whose current version differs from
// every local copy gets its SKILL.md, for the conflict question's diff.
func (p *Plan) FetchLibrary(ctx context.Context, lib Library) (map[string]*LibrarySkill, error) {
	skills, err := lib.ListSkills(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing your library's skills: %w", err)
	}
	have := map[string]api.Skill{}
	for _, s := range skills {
		have[s.Slug] = s
	}
	out := map[string]*LibrarySkill{}
	for _, g := range p.Skills.Groups {
		s, ok := have[g.ID]
		if !ok {
			continue
		}
		ls := &LibrarySkill{ID: s.ID, Version: s.CurrentVersion, Archived: s.ArchivedAt != nil}
		out[g.ID] = ls
		if ls.Archived {
			continue
		}
		d, err := lib.GetSkill(ctx, g.ID)
		if err != nil {
			return nil, fmt.Errorf("reading skill %s from your library: %w", g.ID, err)
		}
		if ls.Tree, err = content.ParsePrefixed(d.Current.TreeSHA256); err != nil {
			return nil, fmt.Errorf("skill %s: the server sent a bad tree hash: %w", g.ID, err)
		}
		ls.Version = d.Current.Version
		same := false
		for _, v := range g.Variants {
			same = same || v.Tree == ls.Tree
		}
		if !same {
			if ls.SkillMD, err = skillMDOf(ctx, lib, ls.Tree); err != nil {
				return nil, fmt.Errorf("reading skill %s from your library: %w", g.ID, err)
			}
		}
	}
	return out, nil
}

// skillMDOf fetches a stored tree and its SKILL.md.
func skillMDOf(ctx context.Context, lib Library, tree content.Hash) ([]byte, error) {
	data, err := lib.Blob(ctx, tree.String())
	if err != nil {
		return nil, err
	}
	if content.HashBytes(data) != tree {
		return nil, errors.New("the tree doesn't match its hash")
	}
	t, err := content.ParseTree(data)
	if err != nil {
		return nil, err
	}
	for _, e := range t {
		if e.Path == "SKILL.md" {
			h, err := content.ParseHash(e.Blob)
			if err != nil {
				return nil, err
			}
			b, err := lib.Blob(ctx, e.Blob)
			if err != nil {
				return nil, err
			}
			if content.HashBytes(b) != h {
				return nil, errors.New("SKILL.md doesn't match its hash")
			}
			return b, nil
		}
	}
	return nil, errors.New("the stored skill has no SKILL.md")
}

// Uploaded is what an upload did.
type Uploaded struct {
	Skills         []SkillResult
	Fragments      []FragmentResult
	Profile        string
	ProfileCreated bool
	Revision       int64
}

// SkillResult is one skill's upload.
type SkillResult struct {
	ID     string
	Action string // created, new-version, unchanged (the library already had it), skipped
	Reason string // for skipped
}

// FragmentResult is one fragment's upload.
type FragmentResult struct {
	Slug   string
	Action string // created, unchanged (the library already had it)
}

// Included reports whether the skill ended up in the profile.
func (r SkillResult) Included() bool { return r.Action != "skipped" }

// UploadInput is everything an upload needs, after every conflict is answered.
type UploadInput struct {
	Library   map[string]*LibrarySkill // from FetchLibrary
	Decisions map[string]Decision      // for every skill ID with more than one candidate
	Profile   string
	MachineID string
	Message   string // version message, e.g. "Imported from my-mac"
	Journal   *Journal
	// SaveJournal persists the journal (called when a profile was created, so a re-run reuses it).
	SaveJournal func(*Journal) error
}

// Upload stores the plan in the library, idempotently: a skill or fragment the library already has with the same
// content is reused, so running import again after an interruption creates no duplicates. Then it adds everything
// to the profile (creating it, unless the journal says an earlier run of import did) and moves the machine to it.
func (p *Plan) Upload(ctx context.Context, lib Library, in UploadInput) (*Uploaded, error) {
	up := &Uploaded{Profile: in.Profile}
	var items []api.ProfileItem
	for _, g := range p.Skills.Groups {
		res, ref, err := p.uploadSkill(ctx, lib, g, in)
		if err != nil {
			return up, err
		}
		up.Skills = append(up.Skills, res)
		if ref != "" {
			items = append(items, api.ProfileItem{Kind: "skill", RefID: ref, Mode: "include"})
		}
	}
	frags, refs, err := p.uploadFragments(ctx, lib, in.Message)
	if err != nil {
		return up, err
	}
	up.Fragments = frags
	for _, ref := range refs {
		items = append(items, api.ProfileItem{Kind: "instruction_fragment", RefID: ref, Mode: "include"})
	}

	if _, err := lib.GetProfile(ctx, in.Profile); api.IsStatus(err, http.StatusNotFound) {
		if _, err := lib.CreateProfile(ctx, in.Profile, in.Profile); err != nil {
			return up, fmt.Errorf("creating profile %s: %w", in.Profile, err)
		}
		up.ProfileCreated = true
		in.Journal.ProfilesCreated = appendNew(in.Journal.ProfilesCreated, in.Profile)
		if in.SaveJournal != nil {
			if err := in.SaveJournal(in.Journal); err != nil {
				return up, err
			}
		}
	} else if err != nil {
		return up, fmt.Errorf("looking up profile %s: %w", in.Profile, err)
	} else if !slices.Contains(in.Journal.ProfilesCreated, in.Profile) {
		return up, fmt.Errorf("profile %s already exists and wasn't created by quiver import on this machine; choose another name", in.Profile)
	}
	rev, err := addItems(ctx, lib, in.Profile, items)
	if err != nil {
		return up, err
	}
	up.Revision = rev
	if err := lib.MoveMachine(ctx, in.MachineID, in.Profile); err != nil {
		return up, fmt.Errorf("moving this machine to profile %s: %w", in.Profile, err)
	}
	return up, nil
}

// uploadSkill stores one skill as decided and returns its library ID ("" when skipped).
func (p *Plan) uploadSkill(ctx context.Context, lib Library, g SkillGroup, in UploadInput) (SkillResult, string, error) {
	have := in.Library[g.ID]
	if have != nil && have.Archived {
		return SkillResult{ID: g.ID, Action: "skipped", Reason: "archived in your library; restore it in the console, then run quiver import again"}, "", nil
	}
	cands := p.Candidates(g, have)
	pick := 0
	if len(cands) > 1 {
		d, ok := in.Decisions[g.ID]
		switch {
		case !ok:
			return SkillResult{}, "", fmt.Errorf("skill %s has several versions and no choice was made", g.ID)
		case d.Skip:
			return SkillResult{ID: g.ID, Action: "skipped", Reason: "you chose to skip it"}, "", nil
		case d.Candidate < 0 || d.Candidate >= len(cands):
			return SkillResult{}, "", fmt.Errorf("skill %s: choice %d is out of range", g.ID, d.Candidate)
		}
		pick = d.Candidate
	}
	c := cands[pick]
	if c.InLib {
		return SkillResult{ID: g.ID, Action: "unchanged"}, have.ID, nil
	}
	v := g.Variants[c.Variant]
	push := api.SkillPush{Message: in.Message}
	for _, f := range v.Files {
		push.Files = append(push.Files, api.SkillFile{Path: f.Path, Data: f.Data, Mode: f.Mode})
	}
	if have != nil {
		if err := lib.AddSkillVersion(ctx, g.ID, push); err != nil {
			return SkillResult{}, "", fmt.Errorf("uploading skill %s: %w", g.ID, err)
		}
		return SkillResult{ID: g.ID, Action: "new-version"}, have.ID, nil
	}
	s, err := lib.CreateSkill(ctx, g.ID, push)
	if api.IsCode(err, "slug_taken") {
		// Created meanwhile (another run of import): use it if it holds the same content.
		d, gerr := lib.GetSkill(ctx, g.ID)
		if gerr == nil && d.Current.TreeSHA256 == v.Tree.Prefixed() {
			return SkillResult{ID: g.ID, Action: "unchanged"}, d.Skill.ID, nil
		}
		return SkillResult{}, "", fmt.Errorf("uploading skill %s: it appeared in your library meanwhile with other content; run quiver import again", g.ID)
	}
	if err != nil {
		return SkillResult{}, "", fmt.Errorf("uploading skill %s: %w", g.ID, err)
	}
	return SkillResult{ID: g.ID, Action: "created"}, s.ID, nil
}

// uploadFragments creates the plan's fragments, reusing any the library has with the same body, targets and
// position (an earlier run of import), and returns their IDs in position order.
func (p *Plan) uploadFragments(ctx context.Context, lib Library, message string) ([]FragmentResult, []string, error) {
	if len(p.Fragments) == 0 {
		return nil, nil, nil
	}
	existing, err := lib.ListInstructions(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("listing your instruction fragments: %w", err)
	}
	taken := map[string]bool{}
	type known struct {
		inst api.Instruction
		body string
	}
	var have []known
	for _, e := range existing {
		taken[e.Slug] = true
		d, err := lib.GetInstruction(ctx, e.Slug)
		if err != nil {
			return nil, nil, fmt.Errorf("reading fragment %s: %w", e.Slug, err)
		}
		have = append(have, known{inst: d.Instruction, body: d.Current.BodySHA256})
	}
	var results []FragmentResult
	var refs []string
	for _, f := range p.Fragments {
		body := hashOf(f.Body)
		found := ""
		for _, k := range have {
			if k.body == body && k.inst.Position == f.Position && slices.Equal(k.inst.Targets, f.Targets) {
				found = k.inst.ID
				results = append(results, FragmentResult{Slug: k.inst.Slug, Action: "unchanged"})
				break
			}
		}
		if found == "" {
			slug := f.Slug
			for n := 2; taken[slug]; n++ {
				slug = fmt.Sprintf("%s-%d", f.Slug, n)
			}
			created, err := lib.CreateInstruction(ctx, api.NewInstruction{
				Slug: slug, Title: f.Title, Targets: f.Targets, Position: f.Position, Body: string(f.Body), Message: message,
			})
			if err != nil {
				return results, refs, fmt.Errorf("uploading fragment %s: %w", slug, err)
			}
			taken[slug] = true
			found = created.ID
			results = append(results, FragmentResult{Slug: slug, Action: "created"})
		}
		refs = append(refs, found)
	}
	return results, refs, nil
}

// addItems adds items to the profile (keeping what it holds), retrying once when someone changed it meanwhile.
func addItems(ctx context.Context, lib Library, profile string, add []api.ProfileItem) (int64, error) {
	for attempt := 0; ; attempt++ {
		rev, items, err := lib.ProfileItems(ctx, profile)
		if err != nil {
			return 0, fmt.Errorf("reading profile %s: %w", profile, err)
		}
		has := map[string]bool{}
		for _, it := range items {
			has[it.Kind+"/"+it.RefID] = true
		}
		changed := false
		for _, it := range add {
			if !has[it.Kind+"/"+it.RefID] {
				items = append(items, it)
				has[it.Kind+"/"+it.RefID] = true
				changed = true
			}
		}
		if !changed {
			return rev, nil
		}
		rev, err = lib.SetProfileItems(ctx, profile, rev, items)
		if api.IsCode(err, "stale_revision") && attempt == 0 {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("adding the imported items to profile %s: %w", profile, err)
		}
		return rev, nil
	}
}

func appendNew(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// SuggestProfile turns a hostname into a profile slug ("Ann's MacBook.local" → "anns-macbook"), or "main".
func SuggestProfile(hostname string) string {
	h := strings.ToLower(hostname)
	h = strings.TrimSuffix(h, ".local")
	if i := strings.IndexByte(h, '.'); i > 0 {
		h = h[:i]
	}
	h = strings.ReplaceAll(h, "'", "")
	s := Slugify(h)
	if s == "fragment" || len(s) > 64 {
		return "main"
	}
	return s
}
