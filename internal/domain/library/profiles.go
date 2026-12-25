package library

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
	"uuid"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/manifest"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// Profile is a profile with its parent reference.
type Profile struct {
	ID         uuid.UUID
	Slug       string
	Name       string
	ParentID   *uuid.UUID
	ParentSlug *string
	Targets    []string
	Revision   int64
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// ProfileItem is one item of a profile.
type ProfileItem struct {
	ID        uuid.UUID
	ProfileID uuid.UUID
	Kind      string
	RefID     uuid.UUID
	RefSlug   string
	RefLabel  string
	Mode      string
	Pin       *manifest.Pin
	Settings  map[string]any
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ProfileItems is a profile's revision and items, as GET /profiles/{slug}/items returns them.
type ProfileItems struct {
	ProfileSlug string
	Revision    int64
	Items       []ProfileItem
}

// CreateProfileInput creates a profile. A nil Targets means the parent's targets, or all targets when there is
// no parent. ParentSlug is the slug of the parent profile (empty for none).
type CreateProfileInput struct {
	Slug       string
	Name       string
	ParentSlug string
	Targets    []string
}

// UpdateProfileInput changes a profile. Nil fields stay unchanged. ParentSlug points to "" to remove the parent
// (or to another profile's slug to change it).
type UpdateProfileInput struct {
	Name       *string
	Targets    *[]string
	ParentSlug *string
}

// ItemInput is one item for ReplaceProfileItems.
type ItemInput struct {
	Kind     string
	RefID    uuid.UUID
	Mode     string
	Pin      *manifest.Pin
	Settings map[string]any
}

// CreateProfile creates a profile at revision 1. The parent, if any, is locked before it is checked, so a
// concurrent change can't give it a parent of its own in the meantime (inheritance is one level deep).
func (s *Service) CreateProfile(ctx context.Context, a actor.Actor, in CreateProfileInput) (Profile, error) {
	if err := requireProfileWriter(a, in.Slug); err != nil {
		return Profile{}, err
	}
	if a.GrantProfile != "" && in.ParentSlug != "" {
		// An import grant creates a plain profile; inheriting from another is the owner's choice.
		return Profile{}, apperr.Forbidden("", "an import token can't create a profile with a parent")
	}
	if err := validateSlug("slug", in.Slug); err != nil {
		return Profile{}, err
	}
	if strings.TrimSpace(in.Name) == "" {
		return Profile{}, apperr.Invalid("name", "a name is required")
	}
	now := s.clock.Now()
	return inTxValue(ctx, s, func(tx store.Tx) (Profile, error) {
		q := tx.Queries()
		if _, err := q.GetProfileBySlug(ctx, db.GetProfileBySlugParams{OwnerID: a.OwnerID, Slug: in.Slug}); err == nil {
			return Profile{}, apperr.Conflict("slug_taken", fmt.Sprintf("a profile with slug %q already exists", in.Slug))
		} else if !noRows(err) {
			return Profile{}, apperr.Internal(err)
		}
		var parentID *uuid.UUID
		var parentTargets []string
		if in.ParentSlug != "" {
			parent, err := q.LockProfileBySlug(ctx, db.LockProfileBySlugParams{OwnerID: a.OwnerID, Slug: in.ParentSlug})
			if err != nil {
				if noRows(err) {
					return Profile{}, noSuchParent(in.ParentSlug)
				}
				return Profile{}, apperr.Internal(err)
			}
			if parent.ParentID != nil {
				return Profile{}, apperr.Invalid("parent", "a profile can have only one level of inheritance; the parent profile already has a parent")
			}
			id := parent.ID
			parentID = &id
			parentTargets = parent.Targets
		}
		targets := in.Targets
		if targets == nil {
			if in.ParentSlug != "" {
				targets = parentTargets
			} else {
				targets = manifest.AllTargets
			}
		}
		canonical, err := manifest.CanonicalTargets(targets)
		if err != nil {
			return Profile{}, err
		}
		id := s.ids.New()
		var createdBy *uuid.UUID
		if isImportToken(a) {
			// Only this machine's grants may fill or move to it (ReplaceProfileItems, machines.Update).
			m := a.GrantMachine
			createdBy = &m
		}
		if _, err := q.CreateProfile(ctx, db.CreateProfileParams{
			ID:               id,
			OwnerID:          a.OwnerID,
			Slug:             in.Slug,
			Name:             in.Name,
			ParentID:         parentID,
			Targets:          canonical,
			Revision:         1,
			CreatedByMachine: createdBy,
			Now:              now,
		}); err != nil {
			if isUniqueViolation(err) {
				return Profile{}, apperr.Conflict("slug_taken", fmt.Sprintf("a profile with slug %q already exists", in.Slug))
			}
			return Profile{}, apperr.Internal(err)
		}
		if err := s.emit(ctx, tx, a, EventProfileCreated, "profile", id, map[string]any{
			"slug":     in.Slug,
			"name":     in.Name,
			"parent":   in.ParentSlug,
			"targets":  canonical,
			"revision": 1,
		}); err != nil {
			return Profile{}, err
		}
		return getProfile(ctx, q, a.OwnerID, in.Slug)
	})
}

// noSuchParent is the same problem whether the parent doesn't exist or belongs to another user.
func noSuchParent(slug string) error {
	return apperr.NotFound(fmt.Sprintf("no such parent profile %q", slug))
}

// Values for the account's own profile, created with the account (docs/04-api.md#profiles).
const (
	MainProfileSlug = "main"
	MainProfileName = "Main"
)

// CreateAccountProfile creates the empty profile every new account starts with: slug "main", name "Main", all
// four targets and revision 1. It runs inside the account-creation transaction (auth.Options.NewAccount), so an
// error rolls the user back with it. The event's actor is the system: no user existed a moment before.
func (s *Service) CreateAccountProfile(ctx context.Context, tx store.Tx, ownerID uuid.UUID) error {
	q := tx.Queries()
	id := s.ids.New()
	if _, err := q.CreateProfile(ctx, db.CreateProfileParams{
		ID:       id,
		OwnerID:  ownerID,
		Slug:     MainProfileSlug,
		Name:     MainProfileName,
		Targets:  append([]string{}, manifest.AllTargets...),
		Revision: 1,
		Now:      s.clock.Now(),
	}); err != nil {
		return apperr.Internal(fmt.Errorf("library: create account profile: %w", err))
	}
	return s.emit(ctx, tx, actor.Actor{Kind: actor.System, OwnerID: ownerID}, EventProfileCreated, "profile", id, map[string]any{
		"slug":     MainProfileSlug,
		"name":     MainProfileName,
		"parent":   "",
		"targets":  manifest.AllTargets,
		"revision": 1,
		"reason":   "account_created",
	})
}

// UpdateProfile changes a profile's name, targets or parent. Any change bumps the revision. Changing the parent
// locks the profile and the new parent in ID order and checks the one-level rule after locking: the new parent
// has no parent, and the profile has no children.
func (s *Service) UpdateProfile(ctx context.Context, a actor.Actor, slug string, in UpdateProfileInput) (Profile, error) {
	if err := requireWriter(a); err != nil {
		return Profile{}, err
	}
	if in.Name != nil && strings.TrimSpace(*in.Name) == "" {
		return Profile{}, apperr.Invalid("name", "a name is required")
	}
	if in.ParentSlug != nil && *in.ParentSlug == slug {
		return Profile{}, apperr.Invalid("parent", "a profile can't be its own parent")
	}
	now := s.clock.Now()
	return inTxValue(ctx, s, func(tx store.Tx) (Profile, error) {
		q := tx.Queries()
		current, err := q.GetProfileBySlug(ctx, db.GetProfileBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			if noRows(err) {
				return Profile{}, apperr.NotFound("no such profile")
			}
			return Profile{}, apperr.Internal(err)
		}
		lockIDs := []uuid.UUID{current.ID}
		var newParentID *uuid.UUID
		if in.ParentSlug != nil && *in.ParentSlug != "" {
			parent, err := q.GetProfileBySlug(ctx, db.GetProfileBySlugParams{OwnerID: a.OwnerID, Slug: *in.ParentSlug})
			if err != nil {
				if noRows(err) {
					return Profile{}, noSuchParent(*in.ParentSlug)
				}
				return Profile{}, apperr.Internal(err)
			}
			id := parent.ID
			newParentID = &id
			lockIDs = append(lockIDs, parent.ID)
		}
		if err := lockProfiles(ctx, q, a.OwnerID, lockIDs); err != nil {
			return Profile{}, err
		}
		locked, err := q.LockProfileByID(ctx, db.LockProfileByIDParams{OwnerID: a.OwnerID, ID: current.ID})
		if err != nil {
			if noRows(err) {
				return Profile{}, apperr.NotFound("no such profile")
			}
			return Profile{}, apperr.Internal(err)
		}
		name, targets, parentID := locked.Name, locked.Targets, locked.ParentID
		var changed []string
		if in.Name != nil && *in.Name != name {
			name = *in.Name
			changed = append(changed, "name")
		}
		if in.Targets != nil {
			canonical, err := manifest.CanonicalTargets(*in.Targets)
			if err != nil {
				return Profile{}, err
			}
			if !slices.Equal(canonical, targets) {
				targets = canonical
				changed = append(changed, "targets")
			}
		}
		if in.ParentSlug != nil {
			if newParentID != nil {
				parent, err := q.LockProfileByID(ctx, db.LockProfileByIDParams{OwnerID: a.OwnerID, ID: *newParentID})
				if err != nil {
					if noRows(err) {
						return Profile{}, noSuchParent(*in.ParentSlug)
					}
					return Profile{}, apperr.Internal(err)
				}
				if parent.ParentID != nil {
					return Profile{}, apperr.Invalid("parent", "a profile can have only one level of inheritance; the chosen parent already has a parent")
				}
				children, err := q.ListChildProfileIDs(ctx, db.ListChildProfileIDsParams{OwnerID: a.OwnerID, ParentID: &locked.ID})
				if err != nil {
					return Profile{}, apperr.Internal(err)
				}
				if len(children) > 0 {
					return Profile{}, apperr.Invalid("parent", "a profile with child profiles can't itself have a parent")
				}
			}
			if !sameUUIDPtr(newParentID, parentID) {
				parentID = newParentID
				changed = append(changed, "parent")
			}
		}
		if len(changed) == 0 {
			return getProfile(ctx, q, a.OwnerID, slug)
		}
		revision := locked.Revision + 1
		if _, err := q.UpdateProfile(ctx, db.UpdateProfileParams{
			Name:     name,
			ParentID: parentID,
			Targets:  targets,
			Revision: revision,
			Now:      now,
			OwnerID:  a.OwnerID,
			ID:       locked.ID,
		}); err != nil {
			return Profile{}, apperr.Internal(err)
		}
		if err := s.emit(ctx, tx, a, EventProfileChanged, "profile", locked.ID, map[string]any{
			"slug":     slug,
			"revision": revision,
			"fields":   changed,
		}); err != nil {
			return Profile{}, err
		}
		return getProfile(ctx, q, a.OwnerID, slug)
	})
}

// DeleteProfile deletes a profile and its items. A profile with child profiles can't be deleted (conflict
// "has_children").
func (s *Service) DeleteProfile(ctx context.Context, a actor.Actor, slug string) error {
	if err := requireWriter(a); err != nil {
		return err
	}
	now := s.clock.Now()
	return s.inTx(ctx, func(tx store.Tx) error {
		q := tx.Queries()
		locked, err := q.LockProfileBySlug(ctx, db.LockProfileBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			if noRows(err) {
				return apperr.NotFound("no such profile")
			}
			return apperr.Internal(err)
		}
		children, err := q.ListChildProfileIDs(ctx, db.ListChildProfileIDsParams{OwnerID: a.OwnerID, ParentID: &locked.ID})
		if err != nil {
			return apperr.Internal(err)
		}
		if len(children) > 0 {
			return apperr.Conflict("has_children", "this profile has child profiles; delete them or remove their parent first")
		}
		// Machines take a key-share lock on the profile before moving onto it, so this count is final under our lock.
		inUse, err := q.CountActiveMachinesOnProfile(ctx, db.CountActiveMachinesOnProfileParams{OwnerID: a.OwnerID, ProfileID: locked.ID})
		if err != nil {
			return apperr.Internal(err)
		}
		if inUse > 0 {
			return apperr.Conflict("profile_in_use", "machines are on this profile; move them to another profile or revoke them first")
		}
		if err := q.DeleteProfile(ctx, db.DeleteProfileParams{OwnerID: a.OwnerID, ID: locked.ID}); err != nil {
			return apperr.Internal(err)
		}
		return s.emit(ctx, tx, a, EventProfileDeleted, "profile", locked.ID, map[string]any{
			"slug": slug,
			"at":   now,
		})
	})
}

// ListProfiles returns the owner's profiles sorted by slug.
func (s *Service) ListProfiles(ctx context.Context, a actor.Actor) ([]Profile, error) {
	if err := requireReader(a); err != nil {
		return nil, err
	}
	rows, err := s.store.Q.ListProfiles(ctx, a.OwnerID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	out := make([]Profile, 0, len(rows))
	for _, row := range rows {
		out = append(out, profileFromListRow(row))
	}
	return out, nil
}

// GetProfile returns one profile.
func (s *Service) GetProfile(ctx context.Context, a actor.Actor, slug string) (Profile, error) {
	if err := requireReader(a); err != nil {
		return Profile{}, err
	}
	return getProfile(ctx, s.store.Q, a.OwnerID, slug)
}

func getProfile(ctx context.Context, q *db.Queries, ownerID uuid.UUID, slug string) (Profile, error) {
	row, err := q.GetProfileBySlug(ctx, db.GetProfileBySlugParams{OwnerID: ownerID, Slug: slug})
	if err != nil {
		if noRows(err) {
			return Profile{}, apperr.NotFound("no such profile")
		}
		return Profile{}, apperr.Internal(err)
	}
	return profileFromRow(row), nil
}

// GetProfileItems returns a profile's revision and items, read in one snapshot.
func (s *Service) GetProfileItems(ctx context.Context, a actor.Actor, slug string) (ProfileItems, error) {
	if err := requireReader(a); err != nil {
		return ProfileItems{}, err
	}
	return inReadTx(ctx, s, func(q *db.Queries) (ProfileItems, error) {
		row, err := q.GetProfileBySlug(ctx, db.GetProfileBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			if noRows(err) {
				return ProfileItems{}, apperr.NotFound("no such profile")
			}
			return ProfileItems{}, apperr.Internal(err)
		}
		items, err := listProfileItems(ctx, q, a.OwnerID, row.ID)
		if err != nil {
			return ProfileItems{}, err
		}
		return ProfileItems{ProfileSlug: row.Slug, Revision: row.Revision, Items: items}, nil
	})
}

// ReplaceProfileItems replaces all items of a profile. baseRevision must equal the profile's current revision,
// or it returns apperr.Conflict with code "stale_revision" (HTTP 409). The profile's revision increases, and so
// does every child profile's (their parent's items changed).
//
// Locks are taken in a fixed order to avoid deadlocks: first every referenced skill and fragment FOR SHARE (in
// kind, then ID order; the same order changes to them use before they lock profiles), then the profile and its
// children together in ID order.
func (s *Service) ReplaceProfileItems(ctx context.Context, a actor.Actor, slug string, baseRevision int64, items []ItemInput) (ProfileItems, error) {
	if err := requireProfileWriter(a, slug); err != nil {
		return ProfileItems{}, err
	}
	type prepared struct {
		in       ItemInput
		pin      []byte
		settings []byte
	}
	seen := make(map[string]struct{}, len(items))
	prep := make([]prepared, 0, len(items))
	for _, it := range items {
		if err := validateProfileItem(it); err != nil {
			return ProfileItems{}, err
		}
		key := it.Kind + ":" + it.RefID.String()
		if _, dup := seen[key]; dup {
			return ProfileItems{}, apperr.Invalid("items", fmt.Sprintf("duplicate %s item %s", it.Kind, it.RefID))
		}
		seen[key] = struct{}{}
		var pinJSON []byte
		if it.Pin != nil {
			var err error
			if pinJSON, err = json.Marshal(it.Pin); err != nil {
				return ProfileItems{}, apperr.Invalid("pin", "the pin can't be encoded as JSON")
			}
		}
		settings := it.Settings
		if settings == nil {
			settings = map[string]any{}
		}
		settingsJSON, err := json.Marshal(settings)
		if err != nil {
			return ProfileItems{}, apperr.Invalid("settings", "the settings can't be encoded as JSON")
		}
		prep = append(prep, prepared{in: it, pin: pinJSON, settings: settingsJSON})
	}
	now := s.clock.Now()
	return inTxValue(ctx, s, func(tx store.Tx) (ProfileItems, error) {
		q := tx.Queries()
		current, err := q.GetProfileBySlug(ctx, db.GetProfileBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			if noRows(err) {
				return ProfileItems{}, apperr.NotFound("no such profile")
			}
			return ProfileItems{}, apperr.Internal(err)
		}
		if isImportToken(a) && !grantMade(a, current.CreatedByMachine) {
			// The grant names an existing profile: other machines may be on it.
			return ProfileItems{}, apperr.Forbidden("", fmt.Sprintf("an import token may only fill a profile that an import from this machine created; %q wasn't", slug))
		}
		// The includes the profile already has: keeping an archived skill or fragment that is already included is
		// allowed, only a new archived include is refused. This read is safe before the profile lock: references
		// are locked FOR SHARE (in checkItemRef) before profiles (the lock order), and any concurrent change to the
		// profile's items bumps its revision, which the base_revision check under the lock turns into 409
		// stale_revision.
		currentItems, err := q.ListProfileItems(ctx, db.ListProfileItemsParams{OwnerID: a.OwnerID, ProfileID: current.ID})
		if err != nil {
			return ProfileItems{}, apperr.Internal(err)
		}
		existingIncludes := make(map[string]struct{}, len(currentItems))
		for _, it := range currentItems {
			if it.Mode == manifest.ModeInclude {
				existingIncludes[it.Kind+":"+it.RefID.String()] = struct{}{}
			}
		}
		refs := make([]ItemInput, 0, len(items))
		refs = append(refs, items...)
		sort.Slice(refs, func(i, j int) bool {
			if refs[i].Kind != refs[j].Kind {
				return refs[i].Kind < refs[j].Kind
			}
			return uuidLess(refs[i].RefID, refs[j].RefID)
		})
		for _, it := range refs {
			if err := checkItemRef(ctx, q, a.OwnerID, it, existingIncludes); err != nil {
				return ProfileItems{}, err
			}
		}
		children, err := q.ListChildProfileIDs(ctx, db.ListChildProfileIDsParams{OwnerID: a.OwnerID, ParentID: &current.ID})
		if err != nil {
			return ProfileItems{}, apperr.Internal(err)
		}
		if err := lockProfiles(ctx, q, a.OwnerID, append([]uuid.UUID{current.ID}, children...)); err != nil {
			return ProfileItems{}, err
		}
		locked, err := q.LockProfileByID(ctx, db.LockProfileByIDParams{OwnerID: a.OwnerID, ID: current.ID})
		if err != nil {
			if noRows(err) {
				return ProfileItems{}, apperr.NotFound("no such profile")
			}
			return ProfileItems{}, apperr.Internal(err)
		}
		if baseRevision != locked.Revision {
			return ProfileItems{}, apperr.Conflict("stale_revision",
				fmt.Sprintf("profile %q is at revision %d; base_revision %d is stale", slug, locked.Revision, baseRevision))
		}
		// Attaching a child locks this profile, which we hold now, so the children can't change any more. A child
		// attached between the first read and the lock is locked here (out of ID order, which is rare; a deadlock
		// then ends as conflict_retry).
		lockedChildren, err := q.ListChildProfileIDs(ctx, db.ListChildProfileIDsParams{OwnerID: a.OwnerID, ParentID: &locked.ID})
		if err != nil {
			return ProfileItems{}, apperr.Internal(err)
		}
		if extra := missingIDs(lockedChildren, children); len(extra) > 0 {
			if err := lockProfiles(ctx, q, a.OwnerID, extra); err != nil {
				return ProfileItems{}, err
			}
		}
		if err := q.DeleteProfileItems(ctx, db.DeleteProfileItemsParams{OwnerID: a.OwnerID, ProfileID: locked.ID}); err != nil {
			return ProfileItems{}, apperr.Internal(err)
		}
		for _, p := range prep {
			params := db.CreateProfileItemParams{
				ID:        s.ids.New(),
				OwnerID:   a.OwnerID,
				ProfileID: locked.ID,
				Kind:      p.in.Kind,
				Mode:      p.in.Mode,
				Pin:       p.pin,
				Settings:  p.settings,
				Now:       now,
			}
			ref := p.in.RefID
			if p.in.Kind == manifest.KindSkill {
				params.SkillID = &ref
			} else {
				params.FragmentID = &ref
			}
			if _, err := q.CreateProfileItem(ctx, params); err != nil {
				return ProfileItems{}, apperr.Internal(err)
			}
		}
		revision := locked.Revision + 1
		if _, err := q.UpdateProfile(ctx, db.UpdateProfileParams{
			Name:     locked.Name,
			ParentID: locked.ParentID,
			Targets:  locked.Targets,
			Revision: revision,
			Now:      now,
			OwnerID:  a.OwnerID,
			ID:       locked.ID,
		}); err != nil {
			return ProfileItems{}, apperr.Internal(err)
		}
		if len(lockedChildren) > 0 {
			if err := q.BumpProfileRevisions(ctx, db.BumpProfileRevisionsParams{Now: now, OwnerID: a.OwnerID, Ids: lockedChildren}); err != nil {
				return ProfileItems{}, apperr.Internal(err)
			}
		}
		if err := s.emit(ctx, tx, a, EventProfileChanged, "profile", locked.ID, map[string]any{
			"slug":     slug,
			"revision": revision,
			"items":    len(items),
		}); err != nil {
			return ProfileItems{}, err
		}
		list, err := listProfileItems(ctx, q, a.OwnerID, locked.ID)
		if err != nil {
			return ProfileItems{}, err
		}
		return ProfileItems{ProfileSlug: locked.Slug, Revision: revision, Items: list}, nil
	})
}

func validateProfileItem(it ItemInput) error {
	switch it.Kind {
	case manifest.KindSkill, manifest.KindInstructionFragment:
	default:
		return apperr.Invalid("items", fmt.Sprintf("unknown item kind %q; use skill or instruction_fragment", it.Kind))
	}
	switch it.Mode {
	case manifest.ModeInclude, manifest.ModeExclude:
	default:
		return apperr.Invalid("items", fmt.Sprintf("unknown item mode %q; use include or exclude", it.Mode))
	}
	if it.Pin != nil && it.Pin.Version < 1 {
		return apperr.Invalid("pin", "a pin's version must be at least 1")
	}
	return nil
}

// checkItemRef verifies that an item's ref exists for the owner (and a pin points at an existing version). It
// reads the skill or fragment FOR SHARE, so a concurrent new version or archive waits for this transaction and
// then sees the new item when it bumps revisions. A ref that doesn't exist and one that belongs to another user
// give the same error. Including an archived ref is refused unless existingIncludes (the profile's current
// includes, keyed kind:id) already includes it: an item that is already there stays saveable after its skill or
// fragment is archived.
func checkItemRef(ctx context.Context, q *db.Queries, ownerID uuid.UUID, it ItemInput, existingIncludes map[string]struct{}) error {
	_, alreadyIncluded := existingIncludes[it.Kind+":"+it.RefID.String()]
	switch it.Kind {
	case manifest.KindSkill:
		skill, err := q.ShareSkillByID(ctx, db.ShareSkillByIDParams{OwnerID: ownerID, ID: it.RefID})
		if err != nil {
			if noRows(err) {
				return apperr.Invalid("items", fmt.Sprintf("skill %s doesn't exist", it.RefID))
			}
			return apperr.Internal(err)
		}
		if it.Mode == manifest.ModeInclude && skill.ArchivedAt != nil && !alreadyIncluded {
			return apperr.Invalid("items", fmt.Sprintf("skill %q is archived", skill.Slug))
		}
		if it.Pin != nil {
			missing := apperr.Invalid("pin", fmt.Sprintf("skill %q has no version %d", skill.Slug, it.Pin.Version))
			if it.Pin.Version > math.MaxInt32 {
				return missing
			}
			if _, err := q.GetSkillVersion(ctx, db.GetSkillVersionParams{
				OwnerID: ownerID,
				SkillID: it.RefID,
				Version: int32Of(it.Pin.Version),
			}); err != nil {
				if noRows(err) {
					return missing
				}
				return apperr.Internal(err)
			}
		}
	case manifest.KindInstructionFragment:
		frag, err := q.ShareInstructionByID(ctx, db.ShareInstructionByIDParams{OwnerID: ownerID, ID: it.RefID})
		if err != nil {
			if noRows(err) {
				return apperr.Invalid("items", fmt.Sprintf("instruction fragment %s doesn't exist", it.RefID))
			}
			return apperr.Internal(err)
		}
		if it.Mode == manifest.ModeInclude && frag.ArchivedAt != nil && !alreadyIncluded {
			return apperr.Invalid("items", fmt.Sprintf("fragment %q is archived", frag.Slug))
		}
		if it.Pin != nil {
			missing := apperr.Invalid("pin", fmt.Sprintf("instruction fragment %q has no version %d", frag.Slug, it.Pin.Version))
			if it.Pin.Version > math.MaxInt32 {
				return missing
			}
			if _, err := q.GetInstructionVersion(ctx, db.GetInstructionVersionParams{
				OwnerID:    ownerID,
				FragmentID: it.RefID,
				Version:    int32Of(it.Pin.Version),
			}); err != nil {
				if noRows(err) {
					return missing
				}
				return apperr.Internal(err)
			}
		}
	}
	return nil
}

// lockProfiles locks the owner's profiles with the given IDs FOR UPDATE, in ID order.
func lockProfiles(ctx context.Context, q *db.Queries, ownerID uuid.UUID, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	if _, err := q.LockProfilesByIDs(ctx, db.LockProfilesByIDsParams{OwnerID: ownerID, Ids: ids}); err != nil {
		return apperr.Internal(err)
	}
	return nil
}

// missingIDs returns the IDs in want that aren't in have.
func missingIDs(want, have []uuid.UUID) []uuid.UUID {
	var out []uuid.UUID
	for _, id := range want {
		if !slices.Contains(have, id) {
			out = append(out, id)
		}
	}
	return out
}

func uuidLess(a, b uuid.UUID) bool { return bytes.Compare(a[:], b[:]) < 0 }

// touchProfilesForRef bumps the revision of every profile whose resolved content includes a skill or fragment
// that just changed: profiles with an include item for it, and their children unless the child excludes it.
// The caller holds the skill or fragment FOR UPDATE; the profiles are locked in ID order before the update.
//
// These indirect bumps write no event of their own: the event of the change that caused them (a new version,
// an archive, a fragment update) is the record, and clients learn about the new revisions from it.
func touchProfilesForRef(ctx context.Context, tx store.Tx, ownerID uuid.UUID, kind string, refID uuid.UUID, now time.Time) error {
	q := tx.Queries()
	var includes, excludes []uuid.UUID
	var err error
	ref := refID
	switch kind {
	case manifest.KindSkill:
		if includes, err = q.ListProfilesWithSkill(ctx, db.ListProfilesWithSkillParams{OwnerID: ownerID, SkillID: &ref, Mode: manifest.ModeInclude}); err != nil {
			return apperr.Internal(err)
		}
		if len(includes) == 0 {
			return nil
		}
		if excludes, err = q.ListProfilesWithSkill(ctx, db.ListProfilesWithSkillParams{OwnerID: ownerID, SkillID: &ref, Mode: manifest.ModeExclude}); err != nil {
			return apperr.Internal(err)
		}
	default:
		if includes, err = q.ListProfilesWithFragment(ctx, db.ListProfilesWithFragmentParams{OwnerID: ownerID, FragmentID: &ref, Mode: manifest.ModeInclude}); err != nil {
			return apperr.Internal(err)
		}
		if len(includes) == 0 {
			return nil
		}
		if excludes, err = q.ListProfilesWithFragment(ctx, db.ListProfilesWithFragmentParams{OwnerID: ownerID, FragmentID: &ref, Mode: manifest.ModeExclude}); err != nil {
			return apperr.Internal(err)
		}
	}
	affected := func(children []uuid.UUID) []uuid.UUID {
		set := make(map[uuid.UUID]struct{}, len(includes)+len(children))
		for _, id := range includes {
			set[id] = struct{}{}
		}
		for _, id := range children {
			if !slices.Contains(excludes, id) {
				set[id] = struct{}{}
			}
		}
		ids := make([]uuid.UUID, 0, len(set))
		for id := range set {
			ids = append(ids, id)
		}
		return ids
	}
	children, err := q.ListChildProfileIDsFor(ctx, db.ListChildProfileIDsForParams{OwnerID: ownerID, ParentIds: includes})
	if err != nil {
		return apperr.Internal(err)
	}
	ids := affected(children)
	if err := lockProfiles(ctx, q, ownerID, ids); err != nil {
		return err
	}
	// Attaching a child (or changing its parent) locks the parent, which we hold now, so a second read sees every
	// child. One attached between the two reads is locked here, out of ID order (rare; a deadlock then ends as
	// conflict_retry). Excludes can't change meanwhile: adding one reads the ref FOR SHARE, and the caller holds it
	// FOR UPDATE.
	children, err = q.ListChildProfileIDsFor(ctx, db.ListChildProfileIDsForParams{OwnerID: ownerID, ParentIds: includes})
	if err != nil {
		return apperr.Internal(err)
	}
	all := affected(children)
	if err := lockProfiles(ctx, q, ownerID, missingIDs(all, ids)); err != nil {
		return err
	}
	ids = all
	if err := q.BumpProfileRevisions(ctx, db.BumpProfileRevisionsParams{Now: now, OwnerID: ownerID, Ids: ids}); err != nil {
		return apperr.Internal(err)
	}
	return nil
}

func listProfileItems(ctx context.Context, q *db.Queries, ownerID, profileID uuid.UUID) ([]ProfileItem, error) {
	rows, err := q.ListProfileItems(ctx, db.ListProfileItemsParams{OwnerID: ownerID, ProfileID: profileID})
	if err != nil {
		return nil, apperr.Internal(err)
	}
	items := make([]ProfileItem, 0, len(rows))
	for _, row := range rows {
		item := ProfileItem{
			ID:        row.ID,
			ProfileID: row.ProfileID,
			Kind:      row.Kind,
			RefID:     row.RefID,
			RefSlug:   row.RefSlug,
			RefLabel:  row.RefLabel,
			Mode:      row.Mode,
			CreatedAt: row.CreatedAt,
			UpdatedAt: row.UpdatedAt,
		}
		if len(row.Pin) > 0 && string(row.Pin) != "null" {
			var pin manifest.Pin
			if err := json.Unmarshal(row.Pin, &pin); err != nil {
				return nil, apperr.Internal(err)
			}
			item.Pin = &pin
		}
		settings := map[string]any{}
		if len(row.Settings) > 0 && string(row.Settings) != "null" {
			if err := json.Unmarshal(row.Settings, &settings); err != nil {
				return nil, apperr.Internal(err)
			}
		}
		item.Settings = settings
		items = append(items, item)
	}
	return items, nil
}

func sameUUIDPtr(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func profileFromRow(row db.GetProfileBySlugRow) Profile {
	targets := append([]string{}, row.Targets...)
	return Profile{
		ID:         row.ID,
		Slug:       row.Slug,
		Name:       row.Name,
		ParentID:   row.ParentID,
		ParentSlug: row.ParentSlug,
		Targets:    targets,
		Revision:   row.Revision,
		CreatedAt:  row.CreatedAt,
		UpdatedAt:  row.UpdatedAt,
	}
}

func profileFromListRow(row db.ListProfilesRow) Profile {
	targets := append([]string{}, row.Targets...)
	return Profile{
		ID:         row.ID,
		Slug:       row.Slug,
		Name:       row.Name,
		ParentID:   row.ParentID,
		ParentSlug: row.ParentSlug,
		Targets:    targets,
		Revision:   row.Revision,
		CreatedAt:  row.CreatedAt,
		UpdatedAt:  row.UpdatedAt,
	}
}
