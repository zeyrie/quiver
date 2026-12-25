package library

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
	"uuid"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/content"
	"github.com/zeyrie/quiver/internal/manifest"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// Skill is a skill in the library.
type Skill struct {
	ID             uuid.UUID
	Slug           string
	Origin         string
	Description    string
	CurrentVersion int
	ArchivedAt     *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// SkillVersion is one stored version of a skill. Its content is the tree identified by TreeSHA256.
type SkillVersion struct {
	ID          uuid.UUID
	SkillID     uuid.UUID
	Version     int
	TreeSHA256  content.Hash
	Frontmatter []byte // JSON object copied from SKILL.md's YAML frontmatter
	Message     string
	AuthorID    *uuid.UUID
	CreatedFrom string
	CreatedAt   time.Time
}

// CreateSkillInput creates a skill with its first version.
type CreateSkillInput struct {
	Slug        string
	Message     string
	Files       []content.File
	TarGz       []byte
	CreatedFrom string
}

// AddSkillVersionInput adds a version to an existing skill. BaseVersion, when positive, must be the current
// version (optimistic concurrency). Zero skips the check (imports and the CLI don't send it).
type AddSkillVersionInput struct {
	Message     string
	Files       []content.File
	TarGz       []byte
	CreatedFrom string
	BaseVersion int
}

// RestoreSkillInput creates a new version from an older one.
type RestoreSkillInput struct {
	Version     int
	Message     string
	CreatedFrom string
}

// CreateSkill creates a skill with its first version, stores its blobs and returns warnings about SKILL.md.
// A slug already used by the owner is apperr.Conflict with code "slug_taken".
func (s *Service) CreateSkill(ctx context.Context, a actor.Actor, in CreateSkillInput) (Skill, SkillVersion, []content.Warning, error) {
	if err := requireAdder(a); err != nil {
		return Skill{}, SkillVersion{}, nil, err
	}
	if err := validateSlug("slug", in.Slug); err != nil {
		return Skill{}, SkillVersion{}, nil, err
	}
	from, err := validateCreatedFrom(in.CreatedFrom)
	if err != nil {
		return Skill{}, SkillVersion{}, nil, err
	}
	files, err := filesFromInput(in.Files, in.TarGz)
	if err != nil {
		return Skill{}, SkillVersion{}, nil, err
	}
	if _, err := content.BuildTree(files); err != nil {
		return Skill{}, SkillVersion{}, nil, err
	}
	skillMD, _ := content.SkillMD(files)
	fm, warnings := content.AnalyzeSkill(skillMD, in.Slug)
	now := s.clock.Now()

	type result struct {
		skill   Skill
		version SkillVersion
	}
	out, err := inTxValue(ctx, s, func(tx store.Tx) (result, error) {
		q := tx.Queries()
		if _, err := q.GetSkillBySlug(ctx, db.GetSkillBySlugParams{OwnerID: a.OwnerID, Slug: in.Slug}); err == nil {
			return result{}, apperr.Conflict("slug_taken", fmt.Sprintf("a skill with slug %q already exists", in.Slug))
		} else if !noRows(err) {
			return result{}, apperr.Internal(err)
		}
		_, treeHash, _, err := s.storeContent(ctx, tx, a.OwnerID, files, now)
		if err != nil {
			return result{}, err
		}
		skillID := s.ids.New()
		if _, err := q.CreateSkill(ctx, db.CreateSkillParams{
			ID:          skillID,
			OwnerID:     a.OwnerID,
			Slug:        in.Slug,
			Origin:      manifest.OriginOwn,
			Description: fm.Description,
			Now:         now,
		}); err != nil {
			if isUniqueViolation(err) {
				return result{}, apperr.Conflict("slug_taken", fmt.Sprintf("a skill with slug %q already exists", in.Slug))
			}
			return result{}, apperr.Internal(err)
		}
		versionID := s.ids.New()
		version, err := q.CreateSkillVersion(ctx, db.CreateSkillVersionParams{
			ID:          versionID,
			OwnerID:     a.OwnerID,
			SkillID:     skillID,
			Version:     1,
			TreeSha256:  treeHash.Bytes(),
			Frontmatter: fm.JSON(),
			Message:     in.Message,
			AuthorID:    authorID(a),
			CreatedFrom: from,
			Now:         now,
		})
		if err != nil {
			return result{}, apperr.Internal(err)
		}
		if err := q.SetSkillCurrentVersion(ctx, db.SetSkillCurrentVersionParams{
			CurrentVersionID: &versionID,
			Description:      fm.Description,
			Now:              now,
			ID:               skillID,
			OwnerID:          a.OwnerID,
		}); err != nil {
			return result{}, apperr.Internal(err)
		}
		if err := s.emit(ctx, tx, a, EventSkillCreated, "skill", skillID, map[string]any{
			"slug":    in.Slug,
			"version": 1,
			"tree":    treeHash.Prefixed(),
			"message": in.Message,
		}); err != nil {
			return result{}, err
		}
		fresh, err := q.GetSkillBySlug(ctx, db.GetSkillBySlugParams{OwnerID: a.OwnerID, Slug: in.Slug})
		if err != nil {
			return result{}, apperr.Internal(err)
		}
		return result{skill: skillFromRow(fresh), version: skillVersionFromRow(version)}, nil
	})
	if err != nil {
		return Skill{}, SkillVersion{}, nil, err
	}
	return out.skill, out.version, warnings, nil
}

// AddSkillVersion adds a version to an existing skill, making it the current one, and bumps the revision of
// every profile that includes the skill. When in.BaseVersion is positive and isn't the current version, it
// returns apperr.Conflict with code "stale_version" (HTTP 409).
func (s *Service) AddSkillVersion(ctx context.Context, a actor.Actor, slug string, in AddSkillVersionInput) (SkillVersion, []content.Warning, error) {
	if err := requireAdder(a); err != nil {
		return SkillVersion{}, nil, err
	}
	if in.BaseVersion < 0 {
		return SkillVersion{}, nil, apperr.Invalid("base_version", "base_version must be 0 or more")
	}
	from, err := validateCreatedFrom(in.CreatedFrom)
	if err != nil {
		return SkillVersion{}, nil, err
	}
	files, err := filesFromInput(in.Files, in.TarGz)
	if err != nil {
		return SkillVersion{}, nil, err
	}
	if _, err := content.BuildTree(files); err != nil {
		return SkillVersion{}, nil, err
	}
	skillMD, _ := content.SkillMD(files)
	fm, warnings := content.AnalyzeSkill(skillMD, slug)
	now := s.clock.Now()

	version, err := inTxValue(ctx, s, func(tx store.Tx) (db.SkillVersion, error) {
		q := tx.Queries()
		skill, ok, err := s.lockSkill(ctx, q, a, slug)
		if err != nil {
			return db.SkillVersion{}, err
		}
		if !ok {
			return db.SkillVersion{}, apperr.NotFound("no such skill")
		}
		if skill.ArchivedAt != nil {
			return db.SkillVersion{}, apperr.Conflict("skill_archived", fmt.Sprintf("skill %q is archived", slug))
		}
		current := 0
		if skill.CurrentVersionID != nil {
			cur, err := q.GetSkillVersionByID(ctx, db.GetSkillVersionByIDParams{OwnerID: a.OwnerID, ID: *skill.CurrentVersionID})
			if err != nil {
				return db.SkillVersion{}, apperr.Internal(err)
			}
			current = int(cur.Version)
		}
		if in.BaseVersion > 0 && in.BaseVersion != current {
			return db.SkillVersion{}, apperr.Conflict("stale_version",
				fmt.Sprintf("base_version %d is stale; the current version of %q is %d", in.BaseVersion, slug, current))
		}
		if isImportToken(a) {
			if err := importMayVersion(ctx, q, a, skill.ID, slug); err != nil {
				return db.SkillVersion{}, err
			}
		}
		_, treeHash, _, err := s.storeContent(ctx, tx, a.OwnerID, files, now)
		if err != nil {
			return db.SkillVersion{}, err
		}
		next, err := q.NextSkillVersion(ctx, db.NextSkillVersionParams{OwnerID: a.OwnerID, SkillID: skill.ID})
		if err != nil {
			return db.SkillVersion{}, apperr.Internal(err)
		}
		versionID := s.ids.New()
		version, err := q.CreateSkillVersion(ctx, db.CreateSkillVersionParams{
			ID:          versionID,
			OwnerID:     a.OwnerID,
			SkillID:     skill.ID,
			Version:     next,
			TreeSha256:  treeHash.Bytes(),
			Frontmatter: fm.JSON(),
			Message:     in.Message,
			AuthorID:    authorID(a),
			CreatedFrom: from,
			Now:         now,
		})
		if err != nil {
			return db.SkillVersion{}, apperr.Internal(err)
		}
		if err := q.SetSkillCurrentVersion(ctx, db.SetSkillCurrentVersionParams{
			CurrentVersionID: &versionID,
			Description:      fm.Description,
			Now:              now,
			ID:               skill.ID,
			OwnerID:          a.OwnerID,
		}); err != nil {
			return db.SkillVersion{}, apperr.Internal(err)
		}
		if err := s.emit(ctx, tx, a, EventSkillVersion, "skill", skill.ID, map[string]any{
			"slug":    slug,
			"version": next,
			"tree":    treeHash.Prefixed(),
			"message": in.Message,
		}); err != nil {
			return db.SkillVersion{}, err
		}
		if err := touchProfilesForRef(ctx, tx, a.OwnerID, manifest.KindSkill, skill.ID, now); err != nil {
			return db.SkillVersion{}, err
		}
		return version, nil
	})
	if err != nil {
		return SkillVersion{}, nil, err
	}
	return skillVersionFromRow(version), warnings, nil
}

// RestoreSkillVersion creates a new version pointing at the same tree as an older version and makes it current.
func (s *Service) RestoreSkillVersion(ctx context.Context, a actor.Actor, slug string, in RestoreSkillInput) (SkillVersion, error) {
	if err := requireWriter(a); err != nil {
		return SkillVersion{}, err
	}
	if in.Version < 1 {
		return SkillVersion{}, apperr.Invalid("version", "version must be at least 1")
	}
	if in.Version > math.MaxInt32 {
		return SkillVersion{}, apperr.NotFound(fmt.Sprintf("skill %q has no version %d", slug, in.Version))
	}
	from, err := validateCreatedFrom(in.CreatedFrom)
	if err != nil {
		return SkillVersion{}, err
	}
	now := s.clock.Now()
	version, err := inTxValue(ctx, s, func(tx store.Tx) (db.SkillVersion, error) {
		q := tx.Queries()
		skill, ok, err := s.lockSkill(ctx, q, a, slug)
		if err != nil {
			return db.SkillVersion{}, err
		}
		if !ok {
			return db.SkillVersion{}, apperr.NotFound("no such skill")
		}
		if skill.ArchivedAt != nil {
			return db.SkillVersion{}, apperr.Conflict("skill_archived", fmt.Sprintf("skill %q is archived", slug))
		}
		old, err := q.GetSkillVersion(ctx, db.GetSkillVersionParams{
			OwnerID: a.OwnerID,
			SkillID: skill.ID,
			Version: int32Of(in.Version),
		})
		if err != nil {
			if noRows(err) {
				return db.SkillVersion{}, apperr.NotFound(fmt.Sprintf("skill %q has no version %d", slug, in.Version))
			}
			return db.SkillVersion{}, apperr.Internal(err)
		}
		next, err := q.NextSkillVersion(ctx, db.NextSkillVersionParams{OwnerID: a.OwnerID, SkillID: skill.ID})
		if err != nil {
			return db.SkillVersion{}, apperr.Internal(err)
		}
		message := in.Message
		if message == "" {
			message = fmt.Sprintf("Restored from version %d", in.Version)
		}
		versionID := s.ids.New()
		version, err := q.CreateSkillVersion(ctx, db.CreateSkillVersionParams{
			ID:          versionID,
			OwnerID:     a.OwnerID,
			SkillID:     skill.ID,
			Version:     next,
			TreeSha256:  old.TreeSha256,
			Frontmatter: old.Frontmatter,
			Message:     message,
			AuthorID:    authorID(a),
			CreatedFrom: from,
			Now:         now,
		})
		if err != nil {
			return db.SkillVersion{}, apperr.Internal(err)
		}
		if err := q.SetSkillCurrentVersion(ctx, db.SetSkillCurrentVersionParams{
			CurrentVersionID: &versionID,
			Description:      descriptionFromFrontmatter(old.Frontmatter),
			Now:              now,
			ID:               skill.ID,
			OwnerID:          a.OwnerID,
		}); err != nil {
			return db.SkillVersion{}, apperr.Internal(err)
		}
		tree, err := content.HashFromBytes(old.TreeSha256)
		if err != nil {
			return db.SkillVersion{}, apperr.Internal(err)
		}
		if err := s.emit(ctx, tx, a, EventSkillRestored, "skill", skill.ID, map[string]any{
			"slug":          slug,
			"version":       next,
			"restored_from": in.Version,
			"tree":          tree.Prefixed(),
		}); err != nil {
			return db.SkillVersion{}, err
		}
		if err := touchProfilesForRef(ctx, tx, a.OwnerID, manifest.KindSkill, skill.ID, now); err != nil {
			return db.SkillVersion{}, err
		}
		return version, nil
	})
	if err != nil {
		return SkillVersion{}, err
	}
	return skillVersionFromRow(version), nil
}

// ListSkills returns the owner's skills sorted by slug.
func (s *Service) ListSkills(ctx context.Context, a actor.Actor, includeArchived bool) ([]Skill, error) {
	if err := requireReader(a); err != nil {
		return nil, err
	}
	rows, err := s.store.Q.ListSkills(ctx, db.ListSkillsParams{OwnerID: a.OwnerID, IncludeArchived: includeArchived})
	if err != nil {
		return nil, apperr.Internal(err)
	}
	skills := make([]Skill, 0, len(rows))
	for _, row := range rows {
		skills = append(skills, skillFromListRow(row))
	}
	return skills, nil
}

// GetSkill returns one skill, archived or not, with its current version, read in one snapshot.
func (s *Service) GetSkill(ctx context.Context, a actor.Actor, slug string) (Skill, SkillVersion, error) {
	if err := requireReader(a); err != nil {
		return Skill{}, SkillVersion{}, err
	}
	type result struct {
		skill   Skill
		current SkillVersion
	}
	out, err := inReadTx(ctx, s, func(q *db.Queries) (result, error) {
		row, err := q.GetSkillBySlug(ctx, db.GetSkillBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			if noRows(err) {
				return result{}, apperr.NotFound("no such skill")
			}
			return result{}, apperr.Internal(err)
		}
		if row.CurrentVersionID == nil {
			return result{}, apperr.NotFound("skill has no versions")
		}
		version, err := q.GetSkillVersionByID(ctx, db.GetSkillVersionByIDParams{OwnerID: a.OwnerID, ID: *row.CurrentVersionID})
		if err != nil {
			return result{}, apperr.Internal(err)
		}
		return result{skill: skillFromRow(row), current: skillVersionFromRow(version)}, nil
	})
	if err != nil {
		return Skill{}, SkillVersion{}, err
	}
	return out.skill, out.current, nil
}

// ListSkillVersions returns a skill's versions, newest first.
func (s *Service) ListSkillVersions(ctx context.Context, a actor.Actor, slug string) ([]SkillVersion, error) {
	if err := requireReader(a); err != nil {
		return nil, err
	}
	return inReadTx(ctx, s, func(q *db.Queries) ([]SkillVersion, error) {
		row, err := q.GetSkillBySlug(ctx, db.GetSkillBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			if noRows(err) {
				return nil, apperr.NotFound("no such skill")
			}
			return nil, apperr.Internal(err)
		}
		rows, err := q.ListSkillVersions(ctx, db.ListSkillVersionsParams{OwnerID: a.OwnerID, SkillID: row.ID})
		if err != nil {
			return nil, apperr.Internal(err)
		}
		versions := make([]SkillVersion, 0, len(rows))
		for _, v := range rows {
			versions = append(versions, skillVersionFromRow(v))
		}
		return versions, nil
	})
}

// UpdateSkillDescription changes the listing description without changing any content.
func (s *Service) UpdateSkillDescription(ctx context.Context, a actor.Actor, slug, description string) (Skill, error) {
	if err := requireWriter(a); err != nil {
		return Skill{}, err
	}
	now := s.clock.Now()
	skill, err := inTxValue(ctx, s, func(tx store.Tx) (Skill, error) {
		q := tx.Queries()
		locked, ok, err := s.lockSkill(ctx, q, a, slug)
		if err != nil {
			return Skill{}, err
		}
		if !ok {
			return Skill{}, apperr.NotFound("no such skill")
		}
		if _, err := q.UpdateSkillDescription(ctx, db.UpdateSkillDescriptionParams{
			Description: description,
			Now:         now,
			OwnerID:     a.OwnerID,
			Slug:        slug,
		}); err != nil {
			return Skill{}, apperr.Internal(err)
		}
		if err := s.emit(ctx, tx, a, EventSkillUpdated, "skill", locked.ID, map[string]any{
			"slug":        slug,
			"description": description,
		}); err != nil {
			return Skill{}, err
		}
		fresh, err := q.GetSkillBySlug(ctx, db.GetSkillBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			return Skill{}, apperr.Internal(err)
		}
		return skillFromRow(fresh), nil
	})
	if err != nil {
		return Skill{}, err
	}
	return skill, nil
}

// ArchiveSkill archives a skill. Archiving an archived skill is a no-op. Profiles that include the skill get a
// new revision because archived skills drop out of manifests.
func (s *Service) ArchiveSkill(ctx context.Context, a actor.Actor, slug string) (Skill, error) {
	if err := requireWriter(a); err != nil {
		return Skill{}, err
	}
	now := s.clock.Now()
	skill, err := inTxValue(ctx, s, func(tx store.Tx) (Skill, error) {
		q := tx.Queries()
		locked, ok, err := s.lockSkill(ctx, q, a, slug)
		if err != nil {
			return Skill{}, err
		}
		if !ok {
			return Skill{}, apperr.NotFound("no such skill")
		}
		if locked.ArchivedAt == nil {
			if _, err := q.ArchiveSkill(ctx, db.ArchiveSkillParams{Now: now, OwnerID: a.OwnerID, Slug: slug}); err != nil {
				return Skill{}, apperr.Internal(err)
			}
			if err := s.emit(ctx, tx, a, EventSkillArchived, "skill", locked.ID, map[string]any{"slug": slug}); err != nil {
				return Skill{}, err
			}
			if err := touchProfilesForRef(ctx, tx, a.OwnerID, manifest.KindSkill, locked.ID, now); err != nil {
				return Skill{}, err
			}
		}
		fresh, err := q.GetSkillBySlug(ctx, db.GetSkillBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			return Skill{}, apperr.Internal(err)
		}
		return skillFromRow(fresh), nil
	})
	if err != nil {
		return Skill{}, err
	}
	return skill, nil
}

// UnarchiveSkill restores an archived skill. Unarchiving one that isn't archived is a no-op. Profiles that
// include the skill get a new revision because the skill comes back into manifests.
func (s *Service) UnarchiveSkill(ctx context.Context, a actor.Actor, slug string) (Skill, error) {
	if err := requireWriter(a); err != nil {
		return Skill{}, err
	}
	now := s.clock.Now()
	skill, err := inTxValue(ctx, s, func(tx store.Tx) (Skill, error) {
		q := tx.Queries()
		locked, ok, err := s.lockSkill(ctx, q, a, slug)
		if err != nil {
			return Skill{}, err
		}
		if !ok {
			return Skill{}, apperr.NotFound("no such skill")
		}
		if locked.ArchivedAt != nil {
			if _, err := q.UnarchiveSkill(ctx, db.UnarchiveSkillParams{Now: now, OwnerID: a.OwnerID, Slug: slug}); err != nil {
				return Skill{}, apperr.Internal(err)
			}
			if err := s.emit(ctx, tx, a, EventSkillUnarchived, "skill", locked.ID, map[string]any{"slug": slug}); err != nil {
				return Skill{}, err
			}
			if err := touchProfilesForRef(ctx, tx, a.OwnerID, manifest.KindSkill, locked.ID, now); err != nil {
				return Skill{}, err
			}
		}
		fresh, err := q.GetSkillBySlug(ctx, db.GetSkillBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			return Skill{}, apperr.Internal(err)
		}
		return skillFromRow(fresh), nil
	})
	if err != nil {
		return Skill{}, err
	}
	return skill, nil
}

// lockSkill locks a skill row for the rest of the transaction. ok is false when the owner has no such skill.
func (s *Service) lockSkill(ctx context.Context, q *db.Queries, a actor.Actor, slug string) (db.Skill, bool, error) {
	row, err := q.LockSkillBySlug(ctx, db.LockSkillBySlugParams{OwnerID: a.OwnerID, Slug: slug})
	if err != nil {
		if noRows(err) {
			return db.Skill{}, false, nil
		}
		return db.Skill{}, false, apperr.Internal(err)
	}
	return row, true, nil
}

func descriptionFromFrontmatter(raw []byte) string {
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return ""
	}
	desc, _ := fields["description"].(string)
	return desc
}

func skillFromRow(row db.GetSkillBySlugRow) Skill {
	return Skill{
		ID:             row.ID,
		Slug:           row.Slug,
		Origin:         row.Origin,
		Description:    row.Description,
		CurrentVersion: currentVersion(row.CurrentVersion),
		ArchivedAt:     row.ArchivedAt,
		CreatedAt:      row.CreatedAt,
		UpdatedAt:      row.UpdatedAt,
	}
}

func skillFromListRow(row db.ListSkillsRow) Skill {
	return Skill{
		ID:             row.ID,
		Slug:           row.Slug,
		Origin:         row.Origin,
		Description:    row.Description,
		CurrentVersion: currentVersion(row.CurrentVersion),
		ArchivedAt:     row.ArchivedAt,
		CreatedAt:      row.CreatedAt,
		UpdatedAt:      row.UpdatedAt,
	}
}

func currentVersion(v *int32) int {
	if v == nil {
		return 0
	}
	return int(*v)
}

func skillVersionFromRow(row db.SkillVersion) SkillVersion {
	hash, _ := content.HashFromBytes(row.TreeSha256)
	return SkillVersion{
		ID:          row.ID,
		SkillID:     row.SkillID,
		Version:     int(row.Version),
		TreeSHA256:  hash,
		Frontmatter: row.Frontmatter,
		Message:     row.Message,
		AuthorID:    row.AuthorID,
		CreatedFrom: row.CreatedFrom,
		CreatedAt:   row.CreatedAt,
	}
}

// CodeSkillInUse is the refusal of a new version from an import token for a skill another profile uses.
const CodeSkillInUse = "skill_in_use"

// importMayVersion allows an import token a new version of a skill only when no profile but its grant's own
// (named by the grant and created by a grant of the same machine) has an item for it: skills can hold scripts, so
// one approved import must not change what other machines run. The skill row is locked FOR UPDATE, and a profile
// starting to reference it takes a share lock on it (checkItemRef, ShareSkillByID), so the answer holds until the
// version is written.
func importMayVersion(ctx context.Context, q *db.Queries, a actor.Actor, skillID uuid.UUID, slug string) error {
	rows, err := q.ProfilesIncludingSkill(ctx, db.ProfilesIncludingSkillParams{OwnerID: a.OwnerID, SkillID: &skillID})
	if err != nil {
		return apperr.Internal(err)
	}
	var others []string
	for _, r := range rows {
		if r.Slug == a.GrantProfile && grantMade(a, r.CreatedByMachine) {
			continue
		}
		others = append(others, r.Slug)
	}
	if len(others) > 0 {
		// The CLI shows the part before the first ";" (importer.inUseReason).
		return apperr.Forbidden(CodeSkillInUse, fmt.Sprintf("it's used by profile(s) %s; an import token can only add versions to skills no other profile uses (skill %q)",
			strings.Join(others, ", "), slug))
	}
	return nil
}
