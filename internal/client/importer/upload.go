package importer

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/zeyrie/quiver/internal/client/api"
	"github.com/zeyrie/quiver/internal/content"
	libmanifest "github.com/zeyrie/quiver/internal/manifest"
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
	CreateInstruction(ctx context.Context, in api.NewInstruction) (*api.CreatedInstruction, error)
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
	Skills    []SkillResult
	Fragments []FragmentResult
	// Replaced is how many of import's earlier fragments left the profile because this run imported their
	// tools' files again (they stay in the library).
	Replaced       int
	Profile        string
	ProfileCreated bool
	Revision       int64
}

// SkillResult is one skill's upload.
type SkillResult struct {
	ID     string
	Action string // created, new-version, unchanged (the library already had it), skipped, in-use
	Reason string // for skipped and in-use
}

// ActionInUse is a skill the library has with other content that another profile uses: an import token may not
// change it (the server refuses with skill_in_use), so import leaves it out and keeps the local copy.
const ActionInUse = "in-use"

// codeSkillInUse is the server's refusal of a new version for a skill another profile uses.
const codeSkillInUse = "skill_in_use"

// FragmentResult is one fragment's upload.
type FragmentResult struct {
	Slug   string
	Action string // created, unchanged (the library already had it), split (a copy for the tools not re-imported)
}

// Included reports whether the skill ended up in the profile.
func (r SkillResult) Included() bool { return r.Action != "skipped" && r.Action != ActionInUse }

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
// content is reused, so running import again after an interruption creates no duplicates. Then it puts everything
// in the profile (creating it, unless the journal says an earlier run of import did) and moves the machine to it.
//
// In a profile import created, the instruction fragments an earlier run put there for the tools whose files this
// run imports are replaced, not added to: each tool's fragments in the profile are exactly its file's sections
// again. A fragment shared with a tool whose file isn't imported this time gets a copy limited to that tool.
func (p *Plan) Upload(ctx context.Context, lib Library, in UploadInput) (*Uploaded, error) {
	up := &Uploaded{Profile: in.Profile}
	var skills []api.ProfileItem
	for _, g := range p.Skills.Groups {
		res, ref, err := p.uploadSkill(ctx, lib, g, in)
		if err != nil {
			return up, err
		}
		up.Skills = append(up.Skills, res)
		if ref != "" {
			skills = append(skills, api.ProfileItem{Kind: "skill", RefID: ref, Mode: "include"})
		}
	}

	profileID, err := p.ensureProfile(ctx, lib, in, up)
	if err != nil {
		return up, err
	}
	_, items, err := lib.ProfileItems(ctx, in.Profile)
	if err != nil {
		return up, fmt.Errorf("reading profile %s: %w", in.Profile, err)
	}
	earlier := map[string]bool{}
	for _, it := range items {
		if it.Kind == "instruction_fragment" && slices.Contains(in.Journal.Fragments[profileID], it.RefID) {
			earlier[it.RefID] = true
		}
	}
	frags, refs, drop, err := p.uploadFragments(ctx, lib, in.Message, earlier)
	if err != nil {
		return up, err
	}
	up.Fragments, up.Replaced = frags, len(drop)
	add := skills
	for _, ref := range refs {
		add = append(add, api.ProfileItem{Kind: "instruction_fragment", RefID: ref, Mode: "include"})
	}
	rev, err := setItems(ctx, lib, in.Profile, drop, add)
	if err != nil {
		return up, err
	}
	up.Revision = rev
	if len(refs) > 0 || len(drop) > 0 {
		if in.Journal.Fragments == nil {
			in.Journal.Fragments = map[string][]string{}
		}
		var mine []string
		for id := range earlier {
			if !drop[id] {
				mine = append(mine, id)
			}
		}
		for _, ref := range refs {
			if !slices.Contains(mine, ref) {
				mine = append(mine, ref)
			}
		}
		slices.Sort(mine)
		in.Journal.Fragments[profileID] = mine
		if in.SaveJournal != nil {
			if err := in.SaveJournal(in.Journal); err != nil {
				return up, err
			}
		}
	}
	if err := lib.MoveMachine(ctx, in.MachineID, in.Profile); err != nil {
		return up, fmt.Errorf("moving this machine to profile %s: %w", in.Profile, err)
	}
	return up, nil
}

// ensureProfile creates the profile, or checks that the existing one is the profile an earlier run of import
// created for this enrollment (same slug and server ID), and returns its ID.
func (p *Plan) ensureProfile(ctx context.Context, lib Library, in UploadInput, up *Uploaded) (string, error) {
	prof, err := lib.GetProfile(ctx, in.Profile)
	if api.IsStatus(err, http.StatusNotFound) {
		created, err := lib.CreateProfile(ctx, in.Profile, in.Profile)
		if err != nil {
			return "", fmt.Errorf("creating profile %s: %w", in.Profile, err)
		}
		up.ProfileCreated = true
		in.Journal.Profiles = append(slices.DeleteFunc(in.Journal.Profiles, func(c CreatedProfile) bool { return c.Slug == in.Profile }),
			CreatedProfile{Slug: in.Profile, ID: created.ID})
		if in.SaveJournal != nil {
			if err := in.SaveJournal(in.Journal); err != nil {
				return "", err
			}
		}
		return created.ID, nil
	}
	if err != nil {
		return "", fmt.Errorf("looking up profile %s: %w", in.Profile, err)
	}
	if id, ok := in.Journal.Created(in.Profile); !ok || id != prof.ID {
		return "", fmt.Errorf("profile %s already exists and wasn't created by quiver import on this machine; choose another name", in.Profile)
	}
	return prof.ID, nil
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
			if api.IsCode(err, codeSkillInUse) {
				return SkillResult{ID: g.ID, Action: ActionInUse, Reason: inUseReason(err)}, "", nil
			}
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

// inUseReason says why a skill wasn't imported, naming the profiles the server listed.
func inUseReason(err error) string {
	used := "another profile uses it"
	var p *api.Problem
	if errors.As(err, &p) {
		// The server's detail starts "it's used by profile(s) a, b; …".
		if first, _, _ := strings.Cut(p.Detail, ";"); strings.HasPrefix(first, "it's used by profile(s) ") {
			used = first
		}
	}
	return "already exists in your library with different content; " + used +
		"; update it in the console, or rename the local copy and import again"
}

// uploadFragments creates the plan's fragments, reusing any the library has with the same body, targets and
// position (an earlier run of import), and returns their IDs in position order. earlier are the fragments an
// earlier run of import put in the profile: drop are those that leave it, because every tool they're for has its
// file imported again; one also shared with a tool whose file isn't imported now leaves it too, replaced by a copy
// for that tool alone (among refs). Every body the server stores is checked against the file's.
func (p *Plan) uploadFragments(ctx context.Context, lib Library, message string, earlier map[string]bool) ([]FragmentResult, []string, map[string]bool, error) {
	drop := map[string]bool{}
	if len(p.Fragments) == 0 && len(earlier) == 0 {
		return nil, nil, drop, nil
	}
	existing, err := lib.ListInstructions(ctx)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("listing your instruction fragments: %w", err)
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
			return nil, nil, nil, fmt.Errorf("reading fragment %s: %w", e.Slug, err)
		}
		have = append(have, known{inst: d.Instruction, body: d.Current.BodySHA256})
	}
	var results []FragmentResult
	var refs []string
	// ensure returns the ID of a fragment with this content, creating it when the library has none.
	ensure := func(f Fragment, action string) (string, error) {
		body := hashOf(f.Body)
		for _, k := range have {
			if k.body == body && k.inst.Position == f.Position && slices.Equal(k.inst.Targets, f.Targets) {
				results = append(results, FragmentResult{Slug: k.inst.Slug, Action: "unchanged"})
				return k.inst.ID, nil
			}
		}
		slug := f.Slug
		for n := 2; taken[slug]; n++ {
			slug = fmt.Sprintf("%s-%d", f.Slug, n)
		}
		created, err := lib.CreateInstruction(ctx, api.NewInstruction{
			Slug: slug, Title: f.Title, Targets: f.Targets, Position: f.Position, Body: string(f.Body), Message: message,
		})
		if err != nil {
			return "", fmt.Errorf("uploading fragment %s: %w", slug, err)
		}
		if created.BodySHA256 != body {
			return "", fmt.Errorf("uploading fragment %s: the server stored a different body than the file's (%s, not %s); nothing on this machine is changed", slug, created.BodySHA256, body)
		}
		taken[slug] = true
		have = append(have, known{inst: created.Instruction, body: body})
		results = append(results, FragmentResult{Slug: slug, Action: action})
		return created.ID, nil
	}

	imported := map[string]bool{} // the tools whose files this run imports
	for _, f := range p.Instructions {
		imported[f.Tool] = true
	}
	for _, k := range have {
		if !earlier[k.inst.ID] {
			continue
		}
		var rest []string // the tools it's for whose files aren't imported now
		hit := false
		for _, tool := range fragmentTools(k.inst.Targets) {
			if imported[tool] {
				hit = true
			} else {
				rest = append(rest, tool)
			}
		}
		if !hit {
			continue
		}
		drop[k.inst.ID] = true
		if len(rest) == 0 {
			continue
		}
		d, err := lib.GetInstruction(ctx, k.inst.Slug)
		if err != nil {
			return results, refs, drop, fmt.Errorf("reading fragment %s: %w", k.inst.Slug, err)
		}
		if hashOf([]byte(d.Body)) != k.body {
			return results, refs, drop, fmt.Errorf("fragment %s: the body doesn't match its hash", k.inst.Slug)
		}
		targets, _ := libmanifest.CanonicalTargets(rest) // tools are known target names
		id, err := ensure(Fragment{Slug: Slugify(k.inst.Title + " " + strings.Join(targets, " ")), Title: k.inst.Title,
			Body: []byte(d.Body), Targets: targets, Position: k.inst.Position}, "split")
		if err != nil {
			return results, refs, drop, err
		}
		refs = append(refs, id)
	}
	for _, f := range p.Fragments {
		id, err := ensure(f, "created")
		if err != nil {
			return results, refs, drop, err
		}
		refs = append(refs, id)
	}
	for _, id := range refs {
		delete(drop, id) // the same fragment again: it stays
	}
	return results, refs, drop, nil
}

// fragmentTools are the instruction tools a fragment with these targets is rendered for (nil: all).
func fragmentTools(targets []string) []string {
	if targets == nil {
		return InstructionTools
	}
	var out []string
	for _, t := range InstructionTools {
		if slices.Contains(targets, t) {
			out = append(out, t)
		}
	}
	return out
}

// setItems takes drop out of the profile and adds add (keeping everything else it holds), retrying once when
// someone changed it meanwhile.
func setItems(ctx context.Context, lib Library, profile string, drop map[string]bool, add []api.ProfileItem) (int64, error) {
	for attempt := 0; ; attempt++ {
		rev, items, err := lib.ProfileItems(ctx, profile)
		if err != nil {
			return 0, fmt.Errorf("reading profile %s: %w", profile, err)
		}
		has := map[string]bool{}
		changed := false
		kept := items[:0:0]
		for _, it := range items {
			if it.Kind == "instruction_fragment" && drop[it.RefID] {
				changed = true
				continue
			}
			kept = append(kept, it)
			has[it.Kind+"/"+it.RefID] = true
		}
		for _, it := range add {
			if !has[it.Kind+"/"+it.RefID] {
				kept = append(kept, it)
				has[it.Kind+"/"+it.RefID] = true
				changed = true
			}
		}
		if !changed {
			return rev, nil
		}
		rev, err = lib.SetProfileItems(ctx, profile, rev, kept)
		if api.IsCode(err, "stale_revision") && attempt == 0 {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("putting the imported items in profile %s: %w", profile, err)
		}
		return rev, nil
	}
}

// SuggestProfile turns a hostname into a profile slug ("Ann's MacBook.local" → "anns-macbook"), or "imported-"
// and four random characters (a-z2-7) when the hostname gives nothing usable, so two machines that suggest it
// don't collide (409 profile_exists). It never suggests "main": every account has main from sign-up (QVR-12),
// and an import grant can only create a new profile or reuse one an earlier import from this machine created
// (ADR-017), so "main" would always be refused.
func SuggestProfile(hostname string) string {
	return suggestProfile(hostname, cryptoRandText)
}

// cryptoRandText returns n random characters from the lowercase base32 alphabet (a-z2-7), for a slug suffix.
func cryptoRandText(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz234567"
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

// suggestProfile is SuggestProfile with the random source passed in, so tests can make the fallback exact.
func suggestProfile(hostname string, random func(n int) string) string {
	h := strings.ToLower(hostname)
	h = strings.TrimSuffix(h, ".local")
	if i := strings.IndexByte(h, '.'); i > 0 {
		h = h[:i]
	}
	h = strings.ReplaceAll(h, "'", "")
	s := Slugify(h)
	if s == "fragment" || len(s) > 64 {
		return "imported-" + random(4)
	}
	return s
}
