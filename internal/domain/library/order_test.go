package library_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/manifest"
)

func (e *env) slugsOf(a actor.Actor) string {
	e.t.Helper()
	list, err := e.svc.ListInstructions(context.Background(), a, false)
	if err != nil {
		e.t.Fatal(err)
	}
	var slugs []string
	for _, i := range list {
		slugs = append(slugs, i.Slug)
	}
	return strings.Join(slugs, ",")
}

func (e *env) positionsOf(a actor.Actor) map[string]int {
	e.t.Helper()
	list, err := e.svc.ListInstructions(context.Background(), a, true)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]int{}
	for _, i := range list {
		out[i.Slug] = i.Position
	}
	return out
}

func (e *env) revisions(slugs ...string) map[string]int64 {
	e.t.Helper()
	out := map[string]int64{}
	for _, s := range slugs {
		out[s] = e.profileRev(s)
	}
	return out
}

// A reorder moves only what changed, in one transaction: one event, one new revision for each profile whose
// rendered instructions change, none for the others.
func TestReorderInstructions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.createInstruction(e.a, "a", 0, nil, "A body")
	b := e.createInstruction(e.a, "b", 1000, nil, "B body")
	c := e.createInstruction(e.a, "c", 2000, nil, "C body")
	e.createInstruction(e.a, "d", 500, nil, "D body")
	if _, err := e.svc.ArchiveInstruction(ctx, e.a, "d"); err != nil {
		t.Fatal(err)
	}
	e.createInstruction(e.b, "x", 0, nil, "Bob's")

	ab := e.createProfile(e.a, "ab", "AB", "", nil)
	e.createProfile(e.a, "child", "Child", "ab", nil)
	excl := e.createProfile(e.a, "excl", "Excl", "ab", nil)
	aonly := e.createProfile(e.a, "aonly", "A only", "", nil)
	conly := e.createProfile(e.a, "conly", "C only", "", nil)
	e.createProfile(e.a, "unrelated", "Unrelated", "", nil)
	inc := func(id uuid.UUID) library.ItemInput {
		return library.ItemInput{Kind: manifest.KindInstructionFragment, RefID: id, Mode: manifest.ModeInclude}
	}
	e.setItems(ab, []library.ItemInput{inc(a.ID), inc(b.ID)})
	e.setItems(excl, []library.ItemInput{{Kind: manifest.KindInstructionFragment, RefID: a.ID, Mode: manifest.ModeExclude}})
	e.setItems(aonly, []library.ItemInput{inc(a.ID)})
	e.setItems(conly, []library.ItemInput{inc(c.ID)})
	profiles := []string{"ab", "child", "excl", "aonly", "conly", "unrelated"}
	before := e.revisions(profiles...)
	eventsBefore := len(e.events(e.ownerA))

	// Swap a and b: they trade positions, c keeps its own, the archived d isn't touched.
	e.clock.Advance(time.Minute)
	list, err := e.svc.ReorderInstructions(ctx, e.a, []string{"b", "a", "c"})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].Slug != "b" || list[1].Slug != "a" || list[2].Slug != "c" {
		t.Fatalf("returned order = %+v", list)
	}
	if !list[1].UpdatedAt.Equal(start.Add(time.Minute)) || list[2].UpdatedAt.Equal(start.Add(time.Minute)) {
		t.Errorf("updated_at: a %v, c %v; only moved fragments change", list[1].UpdatedAt, list[2].UpdatedAt)
	}
	if got := e.slugsOf(e.a); got != "b,a,c" {
		t.Errorf("list order = %s", got)
	}
	pos := e.positionsOf(e.a)
	if pos["b"] != 0 || pos["a"] != 1000 || pos["c"] != 2000 || pos["d"] != 500 {
		t.Errorf("positions = %v", pos)
	}
	evs := e.events(e.ownerA)
	if len(evs) != eventsBefore+1 {
		t.Fatalf("events: %d new, want 1: %v", len(evs)-eventsBefore, e.eventKinds(e.ownerA))
	}
	ev := evs[len(evs)-1]
	if ev.Kind != library.EventInstructionsReordered || ev.SubjectType != "instruction_order" || ev.SubjectID != nil {
		t.Errorf("event = %+v", ev)
	}
	if moved, _ := ev.Data["moved"].([]any); len(moved) != 2 || ev.Data["profiles"] != float64(2) {
		t.Errorf("event data = %v", ev.Data)
	}
	// ab and child render a and b in a new order. excl (a excluded) and aonly render one of them, conly and
	// unrelated neither: their rendered instructions don't change, so neither does their revision.
	want := map[string]int64{"ab": 1, "child": 1}
	after := e.revisions(profiles...)
	for _, slug := range profiles {
		if after[slug] != before[slug]+want[slug] {
			t.Errorf("%s revision %d -> %d, want +%d", slug, before[slug], after[slug], want[slug])
		}
	}
	m, err := e.svc.ResolveManifest(ctx, e.a, "child")
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Instructions["opencode"]; len(got) != 2 || got[0] != b.BodySHA256.Prefixed() || got[1] != a.BodySHA256.Prefixed() {
		t.Errorf("child manifest order = %v", got)
	}

	// The same order again changes nothing: no event, no revision, no updated_at.
	e.clock.Advance(time.Minute)
	if list, err := e.svc.ReorderInstructions(ctx, e.a, []string{"b", "a", "c"}); err != nil || len(list) != 3 {
		t.Fatalf("no-op reorder = %v %v", list, err)
	}
	if n := len(e.events(e.ownerA)); n != eventsBefore+1 {
		t.Errorf("a no-op reorder wrote %d events", n-eventsBefore-1)
	}
	for slug, rev := range e.revisions(profiles...) {
		if rev != after[slug] {
			t.Errorf("a no-op reorder changed %s's revision %d -> %d", slug, after[slug], rev)
		}
	}
	if list, _ := e.svc.ListInstructions(ctx, e.a, false); list[0].UpdatedAt.After(start.Add(time.Minute)) {
		t.Errorf("a no-op reorder touched updated_at: %v", list[0].UpdatedAt)
	}

	// Lists that aren't exactly the active set: 409 stale_order. Malformed ones: 422. Nothing changes.
	for _, slugs := range [][]string{
		{"b", "a"},                   // c missing
		{"b", "a", "c", "d"},         // d archived
		{"b", "a", "c", "x"},         // bob's
		{"b", "a", "c", "nope"},      // unknown
		{"a", "b", "nope"},           // one missing, one unknown
		{},                           // all missing
		{"c", "nope", "b", "a", "z"}, // two unknown
	} {
		_, err := e.svc.ReorderInstructions(ctx, e.a, slugs)
		wantCode(t, err, library.CodeStaleOrder)
		wantKind(t, err, apperr.KindConflict)
	}
	for _, slugs := range [][]string{
		{"b", "a", "a", "c"},
		{"b", "a", "c", "Bad"},
		{"b", "a", "c", ""},
		make([]string, library.MaxOrderSlugs+1),
	} {
		_, err := e.svc.ReorderInstructions(ctx, e.a, slugs)
		wantKind(t, err, apperr.KindInvalid)
	}
	if got := e.slugsOf(e.a); got != "b,a,c" || len(e.events(e.ownerA)) != eventsBefore+1 {
		t.Errorf("refused reorders changed something: order %s", got)
	}

	// Bob sees only his own fragments: alice's slugs are stale for him.
	_, err = e.svc.ReorderInstructions(ctx, e.b, []string{"x", "a"})
	wantCode(t, err, library.CodeStaleOrder)
	if list, err := e.svc.ReorderInstructions(ctx, e.b, []string{"x"}); err != nil || len(list) != 1 || list[0].Slug != "x" {
		t.Errorf("bob's reorder = %v %v", list, err)
	}
	// An owner with no active fragments may send the empty list.
	carol := actor.Actor{Kind: actor.User, ID: uuid.NewV7(), OwnerID: uuid.NewV7()}
	if list, err := e.svc.ReorderInstructions(ctx, carol, []string{}); err != nil || len(list) != 0 {
		t.Errorf("empty reorder = %v %v", list, err)
	}
	if got := e.slugsOf(e.a); got != "b,a,c" {
		t.Errorf("bob's reorders changed alice's order: %s", got)
	}
}

// Fragments sharing a position are renumbered 0, 1000, 2000, … in the new order.
func TestReorderInstructionsRenumbersTies(t *testing.T) {
	e := newEnv(t)
	for _, slug := range []string{"x", "y", "z"} {
		e.createInstruction(e.a, slug, 7, nil, slug)
	}
	if _, err := e.svc.ReorderInstructions(context.Background(), e.a, []string{"z", "x", "y"}); err != nil {
		t.Fatal(err)
	}
	pos := e.positionsOf(e.a)
	if pos["z"] != 0 || pos["x"] != 1000 || pos["y"] != 2000 || e.slugsOf(e.a) != "z,x,y" {
		t.Errorf("positions = %v, order %s", pos, e.slugsOf(e.a))
	}
}

// A profile whose targets each render only one of the swapped fragments keeps its revision; one that renders both
// for a target gets one new revision.
func TestReorderInstructionsBumpsOnlyChangedRenders(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	oc := e.createInstruction(e.a, "oc", 0, []string{"opencode"}, "for opencode")
	cc := e.createInstruction(e.a, "cc", 1000, []string{"claude-code"}, "for claude code")
	all := e.createInstruction(e.a, "all", 2000, nil, "for everyone")
	inc := func(id uuid.UUID) library.ItemInput {
		return library.ItemInput{Kind: manifest.KindInstructionFragment, RefID: id, Mode: manifest.ModeInclude}
	}
	split := e.createProfile(e.a, "split", "Split", "", []string{"opencode", "claude-code"})
	e.setItems(split, []library.ItemInput{inc(oc.ID), inc(cc.ID)})
	mixed := e.createProfile(e.a, "mixed", "Mixed", "", []string{"claude-code"})
	e.setItems(mixed, []library.ItemInput{inc(cc.ID), inc(all.ID)})
	before := e.revisions("split", "mixed")

	// oc and cc swap: split renders one of them per target, so nothing it renders changes.
	if _, err := e.svc.ReorderInstructions(ctx, e.a, []string{"cc", "oc", "all"}); err != nil {
		t.Fatal(err)
	}
	if got := e.revisions("split", "mixed"); got["split"] != before["split"] || got["mixed"] != before["mixed"] {
		t.Errorf("revisions %v -> %v, want unchanged", before, got)
	}
	// all moves before cc: mixed renders both for claude-code.
	if _, err := e.svc.ReorderInstructions(ctx, e.a, []string{"all", "cc", "oc"}); err != nil {
		t.Fatal(err)
	}
	if got := e.revisions("split", "mixed"); got["split"] != before["split"] || got["mixed"] != before["mixed"]+1 {
		t.Errorf("revisions %v -> %v, want mixed +1", before, got)
	}
}

// Only users and library:write tokens may reorder; readers, import tokens and machines get 403.
func TestReorderInstructionsAccess(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.createInstruction(e.a, "a", 0, nil, "A")
	e.createInstruction(e.a, "b", 1000, nil, "B")
	for name, who := range map[string]actor.Actor{
		"machine": {Kind: actor.Machine, ID: uuid.NewV7(), OwnerID: e.ownerA},
		"reader":  {Kind: actor.Token, ID: uuid.NewV7(), OwnerID: e.ownerA, Scopes: []string{library.ScopeLibraryRead}},
		"import": {Kind: actor.Token, ID: uuid.NewV7(), OwnerID: e.ownerA, Scopes: []string{library.ScopeLibraryImport},
			GrantProfile: "imported", GrantMachine: uuid.NewV7()},
		"no scope": {Kind: actor.Token, ID: uuid.NewV7(), OwnerID: e.ownerA},
	} {
		_, err := e.svc.ReorderInstructions(ctx, who, []string{"b", "a"})
		if !apperr.IsKind(err, apperr.KindForbidden) {
			t.Errorf("%s: err = %v, want forbidden", name, err)
		}
	}
	_, err := e.svc.ReorderInstructions(ctx, actor.Actor{}, []string{"b", "a"})
	wantKind(t, err, apperr.KindUnauthorized)
	if got := e.slugsOf(e.a); got != "a,b" {
		t.Fatalf("refused reorders changed the order: %s", got)
	}
	writer := actor.Actor{Kind: actor.Token, ID: uuid.NewV7(), OwnerID: e.ownerA, Scopes: []string{library.ScopeLibraryWrite}}
	if _, err := e.svc.ReorderInstructions(ctx, writer, []string{"b", "a"}); err != nil {
		t.Fatal(err)
	}
	if got := e.slugsOf(e.a); got != "b,a" {
		t.Errorf("writer's reorder: order %s", got)
	}
	if evs := e.events(e.ownerA); evs[len(evs)-1].ActorType != "token" {
		t.Errorf("event actor = %s", evs[len(evs)-1].ActorType)
	}
}

// Reorders racing archives, unarchives, fragment versions, position changes, profile item changes and profile
// deletes never fail with anything but stale_order, and leave a consistent list. Every one of them locks fragments
// before profiles (or locks no fragment), so conflict_retry would mean a deadlock: it fails the test.
func TestReorderInstructionsConcurrent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.createInstruction(e.a, "a", 0, nil, "A")
	b := e.createInstruction(e.a, "b", 1000, nil, "B")
	e.createInstruction(e.a, "c", 2000, nil, "C")
	p := e.createProfile(e.a, "p", "P", "", nil)
	e.createProfile(e.a, "kid", "Kid", "p", nil)
	inc := func(id uuid.UUID) library.ItemInput {
		return library.ItemInput{Kind: manifest.KindInstructionFragment, RefID: id, Mode: manifest.ModeInclude}
	}
	e.setItems(p, []library.ItemInput{inc(a.ID), inc(b.ID)})
	allowed := func(err error) bool {
		if err == nil {
			return true
		}
		ae, ok := apperr.As(err)
		return ok && ae.Code == library.CodeStaleOrder
	}
	codes := map[string]int{}
	for round := range 15 {
		// A profile to delete during the round, including both moved fragments.
		doomed := e.createProfile(e.a, fmt.Sprintf("doomed-%d", round), "Doomed", "", nil)
		e.setItems(doomed, []library.ItemInput{inc(a.ID), inc(b.ID)})
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		order := []string{"a", "b", "c"}
		if round%2 == 0 {
			order = []string{"c", "b", "a"}
		}
		wg.Go(func() {
			_, err := e.svc.ReorderInstructions(ctx, e.a, order)
			errs <- err
		})
		wg.Go(func() {
			_, err := e.svc.ReorderInstructions(ctx, e.a, []string{order[1], order[0], order[2]})
			errs <- err
		})
		wg.Go(func() {
			var err error
			if round%2 == 0 {
				_, err = e.svc.ArchiveInstruction(ctx, e.a, "c")
			} else {
				_, err = e.svc.UnarchiveInstruction(ctx, e.a, "c")
			}
			errs <- err
		})
		wg.Go(func() {
			cur, err := e.svc.GetInstruction(ctx, e.a, "b")
			if err == nil {
				_, err = e.svc.AddInstructionVersion(ctx, e.a, "b", library.AddInstructionVersionInput{
					Body: []byte("B v" + time.Now().String()), BaseVersion: cur.Instruction.CurrentVersion,
				})
				if ae, ok := apperr.As(err); ok && ae.Code == "stale_version" {
					err = nil
				}
			}
			errs <- err
		})
		wg.Go(func() {
			items, err := e.svc.GetProfileItems(ctx, e.a, "p")
			if err == nil {
				_, err = e.svc.ReplaceProfileItems(ctx, e.a, "p", items.Revision, []library.ItemInput{inc(a.ID), inc(b.ID)})
				if ae, ok := apperr.As(err); ok && ae.Code == "stale_revision" {
					err = nil
				}
			}
			errs <- err
		})
		wg.Go(func() {
			errs <- e.svc.DeleteProfile(ctx, e.a, doomed.Slug)
		})
		wg.Go(func() {
			pos := 500 + round
			_, err := e.svc.UpdateInstruction(ctx, e.a, "a", library.UpdateInstructionInput{Position: &pos})
			errs <- err
		})
		wg.Wait()
		close(errs)
		for err := range errs {
			if ae, ok := apperr.As(err); ok {
				codes[ae.Code]++
			}
			if !allowed(err) {
				t.Fatalf("round %d: %v", round, err)
			}
		}
	}
	t.Logf("refusals: %v", codes)
	if got := e.slugsOf(e.a); len(strings.Split(got, ",")) < 2 {
		t.Errorf("list after the race = %s", got)
	}
}

// A reorder while profiles that include the moved fragments are deleted: the reorder reads the candidate profiles
// before locking them, and DeleteProfile locks no fragment, so some are gone by the time they are locked. The
// reorder skips those and succeeds; every delete succeeds too.
func TestReorderInstructionsWhileProfilesAreDeleted(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.createInstruction(e.a, "a", 0, nil, "A")
	b := e.createInstruction(e.a, "b", 1000, nil, "B")
	inc := func(id uuid.UUID) library.ItemInput {
		return library.ItemInput{Kind: manifest.KindInstructionFragment, RefID: id, Mode: manifest.ModeInclude}
	}
	for round := range 20 {
		var slugs []string
		for i := range 5 {
			p := e.createProfile(e.a, fmt.Sprintf("p-%d-%d", round, i), "P", "", nil)
			e.setItems(p, []library.ItemInput{inc(a.ID), inc(b.ID)})
			slugs = append(slugs, p.Slug)
		}
		order := []string{"b", "a"}
		if round%2 == 1 {
			order = []string{"a", "b"}
		}
		var wg sync.WaitGroup
		errs := make(chan error, 6)
		wg.Go(func() {
			_, err := e.svc.ReorderInstructions(ctx, e.a, order)
			errs <- err
		})
		for _, slug := range slugs {
			wg.Go(func() { errs <- e.svc.DeleteProfile(ctx, e.a, slug) })
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if got := e.slugsOf(e.a); got != strings.Join(order, ",") {
			t.Fatalf("round %d: order %s, want %v", round, got, order)
		}
	}
}
