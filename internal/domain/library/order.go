package library

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"uuid"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/manifest"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// EventInstructionsReordered is written once per reorder that changes something (PUT /instructions/order).
const EventInstructionsReordered = "instruction.reordered"

// MaxOrderSlugs bounds the list PUT /instructions/order takes.
const MaxOrderSlugs = 10_000

// CodeStaleOrder is the 409 code of a reorder whose list isn't exactly the owner's active fragments.
const CodeStaleOrder = "stale_order"

// orderStep spaces positions when a reorder has to renumber.
const orderStep = 1000

// ReorderInstructions puts the owner's active (non-archived) fragments in the order of slugs, in one transaction,
// and returns them in their new order (docs/04-api.md#instructions).
//
// slugs must name every active fragment exactly once. A malformed or repeated slug is 422 invalid; a list that
// isn't exactly the active set (a missing fragment, or an archived, unknown or another user's slug) is 409
// stale_order: the list changed since the caller read it. A list already in the current order changes nothing.
//
// Otherwise the fragments take the positions they already have, in the new order, so only those that moved
// change; when two active fragments share a position they are renumbered 0, 1000, 2000, …. One event is written,
// and every profile whose rendered instructions change gets exactly one new revision: profiles where the moved
// fragments don't change the order of anything they render keep theirs.
func (s *Service) ReorderInstructions(ctx context.Context, a actor.Actor, slugs []string) ([]Instruction, error) {
	if err := requireWriter(a); err != nil {
		return nil, err
	}
	if len(slugs) > MaxOrderSlugs {
		return nil, apperr.Invalid("slugs", fmt.Sprintf("at most %d slugs", MaxOrderSlugs))
	}
	seen := make(map[string]struct{}, len(slugs))
	for _, slug := range slugs {
		if err := validateSlug("slugs", slug); err != nil {
			return nil, err
		}
		if _, dup := seen[slug]; dup {
			return nil, apperr.Invalid("slugs", fmt.Sprintf("%q appears more than once", slug))
		}
		seen[slug] = struct{}{}
	}
	now := s.clock.Now()
	return inTxValue(ctx, s, func(tx store.Tx) ([]Instruction, error) {
		q := tx.Queries()
		// Lock order: fragments (all of the owner's, in ID order), then profiles (in ID order).
		rows, err := q.LockInstructionsForOrder(ctx, a.OwnerID)
		if err != nil {
			return nil, apperr.Internal(err)
		}
		active := make(map[string]db.LockInstructionsForOrderRow, len(rows))
		current := make([]db.LockInstructionsForOrderRow, 0, len(rows))
		for _, row := range rows {
			if row.ArchivedAt == nil {
				active[row.Slug] = row
				current = append(current, row)
			}
		}
		if err := checkOrderSet(slugs, seen, active); err != nil {
			return nil, err
		}
		// The current order is the list order: position, then slug.
		slices.SortFunc(current, func(x, y db.LockInstructionsForOrderRow) int {
			return cmp.Or(cmp.Compare(x.Position, y.Position), strings.Compare(x.Slug, y.Slug))
		})
		same := true
		for i, row := range current {
			if row.Slug != slugs[i] {
				same = false
				break
			}
		}
		if same {
			return listActiveInstructions(ctx, q, a.OwnerID)
		}

		positions := orderPositions(current)
		var ids []uuid.UUID
		var newPositions []int32
		moved := make([]map[string]any, 0)
		newPos := make(map[uuid.UUID]int, len(slugs))
		for i, slug := range slugs {
			row := active[slug]
			newPos[row.ID] = positions[i]
			if int(row.Position) != positions[i] {
				ids = append(ids, row.ID)
				newPositions = append(newPositions, int32Of(positions[i]))
				moved = append(moved, map[string]any{"slug": slug, "position": positions[i]})
			}
		}
		bump, err := profilesReorderChanges(ctx, q, a.OwnerID, ids, newPos)
		if err != nil {
			return nil, err
		}
		if err := q.SetInstructionPositions(ctx, db.SetInstructionPositionsParams{
			Now: now, OwnerID: a.OwnerID, Ids: ids, Positions: newPositions,
		}); err != nil {
			return nil, apperr.Internal(err)
		}
		if len(bump) > 0 {
			if err := q.BumpProfileRevisions(ctx, db.BumpProfileRevisionsParams{Now: now, OwnerID: a.OwnerID, Ids: bump}); err != nil {
				return nil, apperr.Internal(err)
			}
		}
		if err := s.emit(ctx, tx, a, EventInstructionsReordered, "instruction_order", uuid.UUID{}, map[string]any{
			"slugs":    slugs,
			"moved":    moved,
			"profiles": len(bump),
		}); err != nil {
			return nil, err
		}
		return listActiveInstructions(ctx, q, a.OwnerID)
	})
}

// checkOrderSet answers 409 stale_order unless slugs (already free of repeats, seen is their set) name exactly the
// active fragments.
func checkOrderSet(slugs []string, seen map[string]struct{}, active map[string]db.LockInstructionsForOrderRow) error {
	var missing, unknown []string
	for slug := range active {
		if _, ok := seen[slug]; !ok {
			missing = append(missing, slug)
		}
	}
	for _, slug := range slugs {
		if _, ok := active[slug]; !ok {
			unknown = append(unknown, slug)
		}
	}
	if len(missing) == 0 && len(unknown) == 0 {
		return nil
	}
	slices.Sort(missing)
	var parts []string
	if len(missing) > 0 {
		parts = append(parts, "missing "+quoteList(missing))
	}
	if len(unknown) > 0 {
		parts = append(parts, "not an active fragment: "+quoteList(unknown))
	}
	return apperr.Conflict(CodeStaleOrder, "the instruction fragments changed since the list was read ("+
		strings.Join(parts, "; ")+"); reload it and try again")
}

// quoteList quotes up to five slugs, then counts the rest.
func quoteList(slugs []string) string {
	const shown = 5
	quoted := make([]string, 0, min(len(slugs), shown))
	for _, s := range slugs[:min(len(slugs), shown)] {
		quoted = append(quoted, fmt.Sprintf("%q", s))
	}
	out := strings.Join(quoted, ", ")
	if len(slugs) > shown {
		out += fmt.Sprintf(" and %d more", len(slugs)-shown)
	}
	return out
}

// orderPositions returns the positions for the fragments of current (in their current order) to take in the new
// order. When their positions are distinct, those same values are reused (sorted), so a fragment whose place
// doesn't change keeps its position. Otherwise they are renumbered 0, 1000, 2000, …, or spread evenly between
// MinPosition and MaxPosition when that doesn't fit.
func orderPositions(current []db.LockInstructionsForOrderRow) []int {
	out := make([]int, len(current))
	distinct := true
	for i, row := range current {
		out[i] = int(row.Position)
		if i > 0 && current[i-1].Position == row.Position {
			distinct = false
		}
	}
	if distinct {
		return out
	}
	first, step := 0, orderStep
	if n := len(current); n > 1 && (n-1)*orderStep > MaxPosition {
		first, step = MinPosition, (MaxPosition-MinPosition)/(n-1)
	}
	for i := range out {
		out[i] = first + i*step
	}
	return out
}

// profilesReorderChanges returns, locked, the profiles whose manifest changes when the fragments moved take their
// positions in newPos: the candidates are the profiles with an item for a moved fragment and their children, and
// each one's manifest is resolved with the old and the new positions. A profile deleted before it could be locked is
// skipped. One that resolves only one way counts as changed; one that resolves neither way doesn't.
func profilesReorderChanges(ctx context.Context, q *db.Queries, ownerID uuid.UUID, moved []uuid.UUID, newPos map[uuid.UUID]int) ([]uuid.UUID, error) {
	if len(moved) == 0 {
		return nil, nil
	}
	direct, err := q.ListProfilesWithFragments(ctx, db.ListProfilesWithFragmentsParams{OwnerID: ownerID, FragmentIds: moved})
	if err != nil {
		return nil, apperr.Internal(err)
	}
	if len(direct) == 0 {
		return nil, nil
	}
	candidates := func() ([]uuid.UUID, error) {
		children, err := q.ListChildProfileIDsFor(ctx, db.ListChildProfileIDsForParams{OwnerID: ownerID, ParentIds: direct})
		if err != nil {
			return nil, apperr.Internal(err)
		}
		set := append(slices.Clone(direct), children...)
		slices.SortFunc(set, func(x, y uuid.UUID) int { return bytes.Compare(x[:], y[:]) })
		return slices.Compact(set), nil
	}
	ids, err := candidates()
	if err != nil {
		return nil, err
	}
	// The candidates were read before they were locked, and deleting a profile locks no fragment, so some may be
	// gone: only the rows the lock returns are used. A locked profile can't be deleted until we commit.
	locked, err := lockExistingProfiles(ctx, q, ownerID, ids)
	if err != nil {
		return nil, err
	}
	// As in touchProfilesForRef: attaching a child locks its parent, which we hold now, so a second read sees every
	// child; one attached between the two reads is locked here, out of ID order. Items for the moved fragments can't
	// change meanwhile: adding one reads the fragment FOR SHARE, and we hold every fragment FOR UPDATE.
	all, err := candidates()
	if err != nil {
		return nil, err
	}
	late, err := lockExistingProfiles(ctx, q, ownerID, missingIDs(all, ids))
	if err != nil {
		return nil, err
	}
	locked = append(locked, late...)

	before, err := loadCatalogQ(ctx, q, ownerID)
	if err != nil {
		return nil, err
	}
	after := manifest.Catalog{Skills: before.Skills, Fragments: maps.Clone(before.Fragments)}
	for id, pos := range newPos {
		if f, ok := after.Fragments[id]; ok {
			f.Position = pos
			after.Fragments[id] = f
		}
	}
	var changed []uuid.UUID
	for _, id := range locked {
		row, err := q.GetProfileByID(ctx, db.GetProfileByIDParams{OwnerID: ownerID, ID: id})
		if err != nil {
			return nil, apperr.Internal(err)
		}
		tree, err := profileTreeQ(ctx, q, ownerID, db.Profile{
			ID: row.ID, OwnerID: row.OwnerID, Slug: row.Slug, ParentID: row.ParentID, Targets: row.Targets, Revision: row.Revision,
		})
		if err != nil {
			return nil, err
		}
		old, errOld := manifest.Resolve(tree, before)
		fresh, errNew := manifest.Resolve(tree, after)
		switch {
		case errOld != nil && errNew != nil:
			// It resolves neither way, so what machines on it get doesn't change.
		case (errOld == nil) != (errNew == nil),
			!maps.EqualFunc(old.Instructions, fresh.Instructions, slices.Equal[[]string]):
			changed = append(changed, id)
		}
	}
	return changed, nil
}

func listActiveInstructions(ctx context.Context, q *db.Queries, ownerID uuid.UUID) ([]Instruction, error) {
	rows, err := q.ListInstructions(ctx, db.ListInstructionsParams{OwnerID: ownerID, IncludeArchived: false})
	if err != nil {
		return nil, apperr.Internal(err)
	}
	out := make([]Instruction, 0, len(rows))
	for _, row := range rows {
		out = append(out, instructionFromListRow(row))
	}
	return out, nil
}

// lockExistingProfiles locks the owner's profiles with the given IDs FOR UPDATE, in ID order, and returns the IDs of
// those that still exist.
func lockExistingProfiles(ctx context.Context, q *db.Queries, ownerID uuid.UUID, ids []uuid.UUID) ([]uuid.UUID, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	locked, err := q.LockProfilesByIDs(ctx, db.LockProfilesByIDsParams{OwnerID: ownerID, Ids: ids})
	if err != nil {
		return nil, apperr.Internal(err)
	}
	return locked, nil
}
