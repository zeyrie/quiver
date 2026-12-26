package library

import (
	"context"
	"fmt"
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

// Instruction is an instruction fragment in the library.
type Instruction struct {
	ID             uuid.UUID
	Slug           string
	Title          string
	Targets        []string // nil = all targets
	Position       int
	CurrentVersion int
	ArchivedAt     *time.Time
	Size           int64        // bytes of the current version's body
	BodySHA256     content.Hash // hash of the current version's body; zero when the fragment has no current version
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// InstructionVersion is one version of an instruction fragment (its body is a blob).
type InstructionVersion struct {
	ID         uuid.UUID
	FragmentID uuid.UUID
	Version    int
	BodySHA256 content.Hash
	Message    string
	AuthorID   *uuid.UUID
	CreatedAt  time.Time
}

// InstructionDetail is a fragment with its current version and body.
type InstructionDetail struct {
	Instruction Instruction
	Version     InstructionVersion
	Body        []byte
}

// CreateInstructionInput creates an instruction fragment with its first version.
type CreateInstructionInput struct {
	Slug     string
	Title    string
	Targets  []string
	Position int
	Body     []byte
	Message  string
}

// UpdateInstructionInput changes a fragment's metadata. Nil fields stay unchanged; an empty Targets slice means
// all targets.
type UpdateInstructionInput struct {
	Title    *string
	Targets  *[]string
	Position *int
}

// AddInstructionVersionInput adds a version to a fragment. BaseVersion, when positive, must be the current
// version (optimistic concurrency).
type AddInstructionVersionInput struct {
	Body        []byte
	Message     string
	BaseVersion int
}

func normalizeFragmentTargets(targets []string) ([]string, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	canonical, err := manifest.CanonicalTargets(targets)
	if err != nil {
		return nil, err
	}
	return canonical, nil
}

// CreateInstruction creates a fragment and its first version, stores the body blob and returns both.
func (s *Service) CreateInstruction(ctx context.Context, a actor.Actor, in CreateInstructionInput) (Instruction, InstructionVersion, error) {
	if err := requireAdder(a); err != nil {
		return Instruction{}, InstructionVersion{}, err
	}
	if err := validateSlug("slug", in.Slug); err != nil {
		return Instruction{}, InstructionVersion{}, err
	}
	if strings.TrimSpace(in.Title) == "" {
		return Instruction{}, InstructionVersion{}, apperr.Invalid("title", "a title is required")
	}
	targets, err := normalizeFragmentTargets(in.Targets)
	if err != nil {
		return Instruction{}, InstructionVersion{}, err
	}
	if err := validatePosition(in.Position); err != nil {
		return Instruction{}, InstructionVersion{}, err
	}
	now := s.clock.Now()
	type result struct {
		instruction Instruction
		version     InstructionVersion
	}
	out, err := inTxValue(ctx, s, func(tx store.Tx) (result, error) {
		q := tx.Queries()
		if _, err := q.GetInstructionBySlug(ctx, db.GetInstructionBySlugParams{OwnerID: a.OwnerID, Slug: in.Slug}); err == nil {
			return result{}, apperr.Conflict("slug_taken", fmt.Sprintf("an instruction fragment with slug %q already exists", in.Slug))
		} else if !noRows(err) {
			return result{}, apperr.Internal(err)
		}
		bodyHash, err := s.putInstructionBody(ctx, tx, a.OwnerID, in.Body, now)
		if err != nil {
			return result{}, err
		}
		fragmentID := s.ids.New()
		if _, err := q.CreateInstructionFragment(ctx, db.CreateInstructionFragmentParams{
			ID:       fragmentID,
			OwnerID:  a.OwnerID,
			Slug:     in.Slug,
			Title:    in.Title,
			Targets:  targets,
			Position: int32Of(in.Position),
			Now:      now,
		}); err != nil {
			if isUniqueViolation(err) {
				return result{}, apperr.Conflict("slug_taken", fmt.Sprintf("an instruction fragment with slug %q already exists", in.Slug))
			}
			return result{}, apperr.Internal(err)
		}
		versionID := s.ids.New()
		version, err := q.CreateInstructionVersion(ctx, db.CreateInstructionVersionParams{
			ID:         versionID,
			OwnerID:    a.OwnerID,
			FragmentID: fragmentID,
			Version:    1,
			BodySha256: bodyHash.Bytes(),
			Message:    in.Message,
			AuthorID:   authorID(a),
			Now:        now,
		})
		if err != nil {
			return result{}, apperr.Internal(err)
		}
		if err := q.SetInstructionCurrentVersion(ctx, db.SetInstructionCurrentVersionParams{
			CurrentVersionID: &versionID,
			Now:              now,
			ID:               fragmentID,
			OwnerID:          a.OwnerID,
		}); err != nil {
			return result{}, apperr.Internal(err)
		}
		if err := s.emit(ctx, tx, a, EventInstructionCreated, "instruction_fragment", fragmentID, map[string]any{
			"slug":        in.Slug,
			"version":     1,
			"body_sha256": bodyHash.String(),
			"message":     in.Message,
		}); err != nil {
			return result{}, err
		}
		fresh, err := q.GetInstructionBySlug(ctx, db.GetInstructionBySlugParams{OwnerID: a.OwnerID, Slug: in.Slug})
		if err != nil {
			return result{}, apperr.Internal(err)
		}
		return result{instruction: instructionFromRow(fresh), version: instructionVersionFromRow(version)}, nil
	})
	if err != nil {
		return Instruction{}, InstructionVersion{}, err
	}
	return out.instruction, out.version, nil
}

// UpdateInstruction changes a fragment's title, targets or position. Changing targets or position bumps the
// revision of every profile that includes the fragment.
func (s *Service) UpdateInstruction(ctx context.Context, a actor.Actor, slug string, in UpdateInstructionInput) (Instruction, error) {
	if err := requireWriter(a); err != nil {
		return Instruction{}, err
	}
	if in.Position != nil {
		if err := validatePosition(*in.Position); err != nil {
			return Instruction{}, err
		}
	}
	now := s.clock.Now()
	instruction, err := inTxValue(ctx, s, func(tx store.Tx) (Instruction, error) {
		q := tx.Queries()
		frag, err := q.LockInstructionBySlug(ctx, db.LockInstructionBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			if noRows(err) {
				return Instruction{}, apperr.NotFound("no such instruction fragment")
			}
			return Instruction{}, apperr.Internal(err)
		}
		if frag.ArchivedAt != nil {
			return Instruction{}, apperr.Conflict("instruction_archived", fmt.Sprintf("instruction fragment %q is archived", slug))
		}
		title, targets, position := frag.Title, frag.Targets, int(frag.Position)
		changed := false
		bumped := false
		if in.Title != nil {
			if strings.TrimSpace(*in.Title) == "" {
				return Instruction{}, apperr.Invalid("title", "a title is required")
			}
			if *in.Title != title {
				title = *in.Title
				changed = true
			}
		}
		if in.Targets != nil {
			normalized, err := normalizeFragmentTargets(*in.Targets)
			if err != nil {
				return Instruction{}, err
			}
			if !sameTargets(normalized, targets) {
				targets = normalized
				changed = true
				bumped = true
			}
		}
		if in.Position != nil && *in.Position != position {
			position = *in.Position
			changed = true
			bumped = true
		}
		if changed {
			if _, err := q.UpdateInstructionFragment(ctx, db.UpdateInstructionFragmentParams{
				Title:    title,
				Targets:  targets,
				Position: int32Of(position),
				Now:      now,
				OwnerID:  a.OwnerID,
				Slug:     slug,
			}); err != nil {
				return Instruction{}, apperr.Internal(err)
			}
			data := map[string]any{
				"slug":     slug,
				"title":    title,
				"targets":  targets,
				"position": position,
			}
			if err := s.emit(ctx, tx, a, EventInstructionUpdated, "instruction_fragment", frag.ID, data); err != nil {
				return Instruction{}, err
			}
			if bumped {
				if err := touchProfilesForRef(ctx, tx, a.OwnerID, manifest.KindInstructionFragment, frag.ID, now); err != nil {
					return Instruction{}, err
				}
			}
		}
		fresh, err := q.GetInstructionBySlug(ctx, db.GetInstructionBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			return Instruction{}, apperr.Internal(err)
		}
		return instructionFromRow(fresh), nil
	})
	if err != nil {
		return Instruction{}, err
	}
	return instruction, nil
}

// AddInstructionVersion adds a version to a fragment. When in.BaseVersion is positive and isn't the current
// version, it returns apperr.Conflict with code "stale_version" (HTTP 409). A new version bumps the revision of
// every profile that includes the fragment.
func (s *Service) AddInstructionVersion(ctx context.Context, a actor.Actor, slug string, in AddInstructionVersionInput) (InstructionVersion, error) {
	if err := requireWriter(a); err != nil {
		return InstructionVersion{}, err
	}
	now := s.clock.Now()
	version, err := inTxValue(ctx, s, func(tx store.Tx) (db.InstructionVersion, error) {
		q := tx.Queries()
		frag, err := q.LockInstructionBySlug(ctx, db.LockInstructionBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			if noRows(err) {
				return db.InstructionVersion{}, apperr.NotFound("no such instruction fragment")
			}
			return db.InstructionVersion{}, apperr.Internal(err)
		}
		if frag.ArchivedAt != nil {
			return db.InstructionVersion{}, apperr.Conflict("instruction_archived", fmt.Sprintf("instruction fragment %q is archived", slug))
		}
		current := 0
		if frag.CurrentVersionID != nil {
			cur, err := q.GetInstructionVersionByID(ctx, db.GetInstructionVersionByIDParams{OwnerID: a.OwnerID, ID: *frag.CurrentVersionID})
			if err != nil {
				return db.InstructionVersion{}, apperr.Internal(err)
			}
			current = int(cur.Version)
		}
		if in.BaseVersion > 0 && in.BaseVersion != current {
			return db.InstructionVersion{}, apperr.Conflict("stale_version",
				fmt.Sprintf("base_version %d is stale; the current version of %q is %d", in.BaseVersion, slug, current))
		}
		bodyHash, err := s.putInstructionBody(ctx, tx, a.OwnerID, in.Body, now)
		if err != nil {
			return db.InstructionVersion{}, err
		}
		next, err := q.NextInstructionVersion(ctx, db.NextInstructionVersionParams{OwnerID: a.OwnerID, FragmentID: frag.ID})
		if err != nil {
			return db.InstructionVersion{}, apperr.Internal(err)
		}
		versionID := s.ids.New()
		version, err := q.CreateInstructionVersion(ctx, db.CreateInstructionVersionParams{
			ID:         versionID,
			OwnerID:    a.OwnerID,
			FragmentID: frag.ID,
			Version:    next,
			BodySha256: bodyHash.Bytes(),
			Message:    in.Message,
			AuthorID:   authorID(a),
			Now:        now,
		})
		if err != nil {
			return db.InstructionVersion{}, apperr.Internal(err)
		}
		if err := q.SetInstructionCurrentVersion(ctx, db.SetInstructionCurrentVersionParams{
			CurrentVersionID: &versionID,
			Now:              now,
			ID:               frag.ID,
			OwnerID:          a.OwnerID,
		}); err != nil {
			return db.InstructionVersion{}, apperr.Internal(err)
		}
		if err := s.emit(ctx, tx, a, EventInstructionVersion, "instruction_fragment", frag.ID, map[string]any{
			"slug":        slug,
			"version":     next,
			"body_sha256": bodyHash.String(),
			"message":     in.Message,
		}); err != nil {
			return db.InstructionVersion{}, err
		}
		if err := touchProfilesForRef(ctx, tx, a.OwnerID, manifest.KindInstructionFragment, frag.ID, now); err != nil {
			return db.InstructionVersion{}, err
		}
		return version, nil
	})
	if err != nil {
		return InstructionVersion{}, err
	}
	return instructionVersionFromRow(version), nil
}

// ListInstructions returns the owner's fragments in position order, then slug. Archived fragments are left out
// unless includeArchived is true.
func (s *Service) ListInstructions(ctx context.Context, a actor.Actor, includeArchived bool) ([]Instruction, error) {
	if err := requireReader(a); err != nil {
		return nil, err
	}
	rows, err := s.store.Q.ListInstructions(ctx, db.ListInstructionsParams{OwnerID: a.OwnerID, IncludeArchived: includeArchived})
	if err != nil {
		return nil, apperr.Internal(err)
	}
	out := make([]Instruction, 0, len(rows))
	for _, row := range rows {
		out = append(out, instructionFromListRow(row))
	}
	return out, nil
}

// ListInstructionVersions returns a fragment's versions, newest first. A missing fragment and another owner's
// fragment give the same not-found error.
func (s *Service) ListInstructionVersions(ctx context.Context, a actor.Actor, slug string) ([]InstructionVersion, error) {
	if err := requireReader(a); err != nil {
		return nil, err
	}
	return inReadTx(ctx, s, func(q *db.Queries) ([]InstructionVersion, error) {
		row, err := q.GetInstructionBySlug(ctx, db.GetInstructionBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			if noRows(err) {
				return nil, apperr.NotFound("no such instruction fragment")
			}
			return nil, apperr.Internal(err)
		}
		rows, err := q.ListInstructionVersions(ctx, db.ListInstructionVersionsParams{OwnerID: a.OwnerID, FragmentID: row.ID})
		if err != nil {
			return nil, apperr.Internal(err)
		}
		versions := make([]InstructionVersion, 0, len(rows))
		for _, v := range rows {
			versions = append(versions, instructionVersionFromRow(v))
		}
		return versions, nil
	})
}

// ArchiveInstruction archives a fragment. Archiving an archived fragment is a no-op. Profiles that include the
// fragment get a new revision because archived fragments drop out of manifests and rendered instructions.
func (s *Service) ArchiveInstruction(ctx context.Context, a actor.Actor, slug string) (Instruction, error) {
	if err := requireWriter(a); err != nil {
		return Instruction{}, err
	}
	now := s.clock.Now()
	instruction, err := inTxValue(ctx, s, func(tx store.Tx) (Instruction, error) {
		q := tx.Queries()
		locked, err := q.LockInstructionBySlug(ctx, db.LockInstructionBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			if noRows(err) {
				return Instruction{}, apperr.NotFound("no such instruction fragment")
			}
			return Instruction{}, apperr.Internal(err)
		}
		if locked.ArchivedAt == nil {
			if _, err := q.ArchiveInstruction(ctx, db.ArchiveInstructionParams{Now: now, OwnerID: a.OwnerID, Slug: slug}); err != nil {
				return Instruction{}, apperr.Internal(err)
			}
			if err := s.emit(ctx, tx, a, EventInstructionArchived, "instruction_fragment", locked.ID, map[string]any{"slug": slug}); err != nil {
				return Instruction{}, err
			}
			if err := touchProfilesForRef(ctx, tx, a.OwnerID, manifest.KindInstructionFragment, locked.ID, now); err != nil {
				return Instruction{}, err
			}
		}
		fresh, err := q.GetInstructionBySlug(ctx, db.GetInstructionBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			return Instruction{}, apperr.Internal(err)
		}
		return instructionFromRow(fresh), nil
	})
	if err != nil {
		return Instruction{}, err
	}
	return instruction, nil
}

// UnarchiveInstruction restores an archived fragment. Unarchiving one that isn't archived is a no-op. Profiles
// that include the fragment get a new revision because the fragment comes back into manifests and renders.
func (s *Service) UnarchiveInstruction(ctx context.Context, a actor.Actor, slug string) (Instruction, error) {
	if err := requireWriter(a); err != nil {
		return Instruction{}, err
	}
	now := s.clock.Now()
	instruction, err := inTxValue(ctx, s, func(tx store.Tx) (Instruction, error) {
		q := tx.Queries()
		locked, err := q.LockInstructionBySlug(ctx, db.LockInstructionBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			if noRows(err) {
				return Instruction{}, apperr.NotFound("no such instruction fragment")
			}
			return Instruction{}, apperr.Internal(err)
		}
		if locked.ArchivedAt != nil {
			if _, err := q.UnarchiveInstruction(ctx, db.UnarchiveInstructionParams{Now: now, OwnerID: a.OwnerID, Slug: slug}); err != nil {
				return Instruction{}, apperr.Internal(err)
			}
			if err := s.emit(ctx, tx, a, EventInstructionUnarchived, "instruction_fragment", locked.ID, map[string]any{"slug": slug}); err != nil {
				return Instruction{}, err
			}
			if err := touchProfilesForRef(ctx, tx, a.OwnerID, manifest.KindInstructionFragment, locked.ID, now); err != nil {
				return Instruction{}, err
			}
		}
		fresh, err := q.GetInstructionBySlug(ctx, db.GetInstructionBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			return Instruction{}, apperr.Internal(err)
		}
		return instructionFromRow(fresh), nil
	})
	if err != nil {
		return Instruction{}, err
	}
	return instruction, nil
}

// GetInstruction returns one fragment with its current version and body, read in one snapshot.
func (s *Service) GetInstruction(ctx context.Context, a actor.Actor, slug string) (InstructionDetail, error) {
	if err := requireReader(a); err != nil {
		return InstructionDetail{}, err
	}
	return inReadTx(ctx, s, func(q *db.Queries) (InstructionDetail, error) {
		row, err := q.GetInstructionBySlug(ctx, db.GetInstructionBySlugParams{OwnerID: a.OwnerID, Slug: slug})
		if err != nil {
			if noRows(err) {
				return InstructionDetail{}, apperr.NotFound("no such instruction fragment")
			}
			return InstructionDetail{}, apperr.Internal(err)
		}
		if row.CurrentVersionID == nil {
			return InstructionDetail{}, apperr.NotFound("instruction fragment has no versions")
		}
		ver, err := q.GetInstructionVersionByID(ctx, db.GetInstructionVersionByIDParams{OwnerID: a.OwnerID, ID: *row.CurrentVersionID})
		if err != nil {
			return InstructionDetail{}, apperr.Internal(err)
		}
		blob, err := q.GetBlob(ctx, db.GetBlobParams{OwnerID: a.OwnerID, Sha256: ver.BodySha256})
		if err != nil {
			return InstructionDetail{}, apperr.Internal(err)
		}
		return InstructionDetail{
			Instruction: instructionFromRow(row),
			Version:     instructionVersionFromRow(ver),
			Body:        blob.Data,
		}, nil
	})
}

func sameTargets(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func instructionFromRow(row db.GetInstructionBySlugRow) Instruction {
	return Instruction{
		ID:             row.ID,
		Slug:           row.Slug,
		Title:          row.Title,
		Targets:        row.Targets,
		Position:       int(row.Position),
		CurrentVersion: currentVersion(row.CurrentVersion),
		ArchivedAt:     row.ArchivedAt,
		Size:           row.CurrentSize,
		BodySHA256:     currentBodyHash(row.CurrentBodySha256),
		CreatedAt:      row.CreatedAt,
		UpdatedAt:      row.UpdatedAt,
	}
}

func instructionFromListRow(row db.ListInstructionsRow) Instruction {
	return Instruction{
		ID:             row.ID,
		Slug:           row.Slug,
		Title:          row.Title,
		Targets:        row.Targets,
		Position:       int(row.Position),
		CurrentVersion: currentVersion(row.CurrentVersion),
		ArchivedAt:     row.ArchivedAt,
		Size:           row.CurrentSize,
		BodySHA256:     currentBodyHash(row.CurrentBodySha256),
		CreatedAt:      row.CreatedAt,
		UpdatedAt:      row.UpdatedAt,
	}
}

// currentBodyHash parses the current version's body hash; nil (a fragment with no current version) gives the zero
// hash.
func currentBodyHash(b []byte) content.Hash {
	hash, _ := content.HashFromBytes(b)
	return hash
}

func instructionVersionFromRow(row db.InstructionVersion) InstructionVersion {
	hash, _ := content.HashFromBytes(row.BodySha256)
	return InstructionVersion{
		ID:         row.ID,
		FragmentID: row.FragmentID,
		Version:    int(row.Version),
		BodySHA256: hash,
		Message:    row.Message,
		AuthorID:   row.AuthorID,
		CreatedAt:  row.CreatedAt,
	}
}
