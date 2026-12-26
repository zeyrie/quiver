package library

import (
	"bytes"
	"context"
	"fmt"
	"uuid"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/content"
	"github.com/zeyrie/quiver/internal/manifest"
	"github.com/zeyrie/quiver/internal/store/db"
)

// ResolveManifest resolves a profile into the manifest a machine on it would apply
// (docs/02-architecture.md#desired-state--manifest--apply). Everything is read in one REPEATABLE READ snapshot, so
// the manifest is consistent with its revision.
func (s *Service) ResolveManifest(ctx context.Context, a actor.Actor, slug string) (manifest.Manifest, error) {
	if err := requireReader(a); err != nil {
		return manifest.Manifest{}, err
	}
	return inReadTx(ctx, s, func(q *db.Queries) (manifest.Manifest, error) {
		return resolveManifestQ(ctx, q, a.OwnerID, slug)
	})
}

func resolveManifestQ(ctx context.Context, q *db.Queries, ownerID uuid.UUID, slug string) (manifest.Manifest, error) {
	row, err := q.GetProfileBySlug(ctx, db.GetProfileBySlugParams{OwnerID: ownerID, Slug: slug})
	if err != nil {
		if noRows(err) {
			return manifest.Manifest{}, apperr.NotFound("no such profile")
		}
		return manifest.Manifest{}, apperr.Internal(err)
	}
	return resolveProfileQ(ctx, q, ownerID, db.Profile{
		ID: row.ID, OwnerID: row.OwnerID, Slug: row.Slug, ParentID: row.ParentID, Targets: row.Targets, Revision: row.Revision,
	})
}

// resolveProfileQ resolves the manifest of a profile row (only ID, Slug, ParentID, Targets and Revision are read).
func resolveProfileQ(ctx context.Context, q *db.Queries, ownerID uuid.UUID, row db.Profile) (manifest.Manifest, error) {
	prof, err := profileTreeQ(ctx, q, ownerID, row)
	if err != nil {
		return manifest.Manifest{}, err
	}
	cat, err := loadCatalogQ(ctx, q, ownerID)
	if err != nil {
		return manifest.Manifest{}, err
	}
	m, err := manifest.Resolve(prof, cat)
	if err != nil {
		return manifest.Manifest{}, err
	}
	return m, nil
}

// profileTreeQ reads a profile row's items and its parent's (only ID, Slug, ParentID, Targets and Revision are
// read) into the tree manifest.Resolve takes.
func profileTreeQ(ctx context.Context, q *db.Queries, ownerID uuid.UUID, row db.Profile) (manifest.Profile, error) {
	items, err := manifestItems(ctx, q, ownerID, row.ID)
	if err != nil {
		return manifest.Profile{}, err
	}
	prof := manifest.Profile{
		Slug:     row.Slug,
		Targets:  row.Targets,
		Revision: row.Revision,
		Items:    items,
	}
	if row.ParentID != nil {
		parentRow, err := q.GetProfileByID(ctx, db.GetProfileByIDParams{OwnerID: ownerID, ID: *row.ParentID})
		if err != nil {
			return manifest.Profile{}, apperr.Internal(err)
		}
		parentItems, err := manifestItems(ctx, q, ownerID, parentRow.ID)
		if err != nil {
			return manifest.Profile{}, err
		}
		prof.Parent = &manifest.Profile{
			Slug:     parentRow.Slug,
			Targets:  parentRow.Targets,
			Revision: parentRow.Revision,
			Items:    parentItems,
		}
	}
	return prof, nil
}

func manifestItems(ctx context.Context, q *db.Queries, ownerID uuid.UUID, profileID uuid.UUID) ([]manifest.Item, error) {
	list, err := listProfileItems(ctx, q, ownerID, profileID)
	if err != nil {
		return nil, err
	}
	items := make([]manifest.Item, 0, len(list))
	for _, it := range list {
		items = append(items, manifest.Item{
			Kind:  it.Kind,
			RefID: it.RefID,
			Mode:  it.Mode,
			Pin:   it.Pin,
		})
	}
	return items, nil
}

func loadCatalogQ(ctx context.Context, q *db.Queries, ownerID uuid.UUID) (manifest.Catalog, error) {
	cat := manifest.Catalog{
		Skills:    map[uuid.UUID]manifest.Skill{},
		Fragments: map[uuid.UUID]manifest.Fragment{},
	}
	skillRows, err := q.ListSkills(ctx, db.ListSkillsParams{OwnerID: ownerID, IncludeArchived: true})
	if err != nil {
		return manifest.Catalog{}, apperr.Internal(err)
	}
	for _, row := range skillRows {
		cat.Skills[row.ID] = manifest.Skill{
			Slug:     row.Slug,
			Origin:   row.Origin,
			Current:  currentVersion(row.CurrentVersion),
			Archived: row.ArchivedAt != nil,
			Versions: map[int]manifest.SkillVersion{},
		}
	}
	skillVersions, err := q.ListAllSkillVersions(ctx, ownerID)
	if err != nil {
		return manifest.Catalog{}, apperr.Internal(err)
	}
	for _, v := range skillVersions {
		skill, ok := cat.Skills[v.SkillID]
		if !ok {
			continue
		}
		hash, err := content.HashFromBytes(v.TreeSha256)
		if err != nil {
			return manifest.Catalog{}, apperr.Internal(err)
		}
		skill.Versions[int(v.Version)] = manifest.SkillVersion{Version: int(v.Version), Tree: hash.Prefixed()}
		cat.Skills[v.SkillID] = skill
	}

	fragRows, err := q.ListInstructions(ctx, db.ListInstructionsParams{OwnerID: ownerID, IncludeArchived: true})
	if err != nil {
		return manifest.Catalog{}, apperr.Internal(err)
	}
	for _, row := range fragRows {
		cat.Fragments[row.ID] = manifest.Fragment{
			Slug:     row.Slug,
			Title:    row.Title,
			Position: int(row.Position),
			Targets:  row.Targets,
			Current:  currentVersion(row.CurrentVersion),
			Archived: row.ArchivedAt != nil,
			Versions: map[int]manifest.FragmentVersion{},
		}
	}
	fragVersions, err := q.ListAllInstructionVersions(ctx, ownerID)
	if err != nil {
		return manifest.Catalog{}, apperr.Internal(err)
	}
	for _, v := range fragVersions {
		frag, ok := cat.Fragments[v.FragmentID]
		if !ok {
			continue
		}
		hash, err := content.HashFromBytes(v.BodySha256)
		if err != nil {
			return manifest.Catalog{}, apperr.Internal(err)
		}
		frag.Versions[int(v.Version)] = manifest.FragmentVersion{Version: int(v.Version), BodySHA256: hash.Prefixed()}
		cat.Fragments[v.FragmentID] = frag
	}
	return cat, nil
}

// RenderedInstruction is the preview of a target's rendered instructions file.
type RenderedInstruction struct {
	Profile  string
	Target   string
	Revision int64
	Content  []byte
	SHA256   content.Hash
}

// RenderInstructions renders the instructions file for one target of a profile:
//
//	generated header line
//	(blank line)
//	fragment bodies in position order, each ending with a newline, separated by a blank line
//
// The target must be one of the profile's targets.
func (s *Service) RenderInstructions(ctx context.Context, a actor.Actor, profileSlug, target string) (RenderedInstruction, error) {
	if err := requireReader(a); err != nil {
		return RenderedInstruction{}, err
	}
	if !manifest.ValidTarget(target) {
		return RenderedInstruction{}, apperr.Invalid("target", fmt.Sprintf("unknown target %q", target))
	}
	return inReadTx(ctx, s, func(q *db.Queries) (RenderedInstruction, error) {
		m, err := resolveManifestQ(ctx, q, a.OwnerID, profileSlug)
		if err != nil {
			return RenderedInstruction{}, err
		}
		hashes, ok := m.Instructions[target]
		if !ok {
			return RenderedInstruction{}, apperr.Invalid("target",
				fmt.Sprintf("profile %q doesn't target %q", profileSlug, target))
		}
		var bodies [][]byte
		for _, prefixed := range hashes {
			h, err := content.ParsePrefixed(prefixed)
			if err != nil {
				return RenderedInstruction{}, apperr.Internal(err)
			}
			blob, err := q.GetBlob(ctx, db.GetBlobParams{OwnerID: a.OwnerID, Sha256: h.Bytes()})
			if err != nil {
				return RenderedInstruction{}, apperr.Internal(fmt.Errorf("read instruction body %s: %w", prefixed, err))
			}
			bodies = append(bodies, blob.Data)
		}
		var buf bytes.Buffer
		buf.WriteString(manifest.InstructionHeader(m.Profile, m.Revision))
		buf.WriteByte('\n')
		if len(bodies) > 0 {
			buf.WriteByte('\n')
			for i, body := range bodies {
				buf.Write(body)
				if !bytes.HasSuffix(body, []byte("\n")) {
					buf.WriteByte('\n')
				}
				if i < len(bodies)-1 {
					buf.WriteByte('\n')
				}
			}
		}
		out := buf.Bytes()
		return RenderedInstruction{
			Profile:  m.Profile,
			Target:   target,
			Revision: m.Revision,
			Content:  out,
			SHA256:   content.HashBytes(out),
		}, nil
	})
}
