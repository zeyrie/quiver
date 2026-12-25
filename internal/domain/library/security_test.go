package library_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"uuid"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/content"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/manifest"
)

// Machines can never change the library and, until machines are linked to profiles (QVR-5), may only fetch
// blobs. Tokens need library:read to read and library:write to change anything.
func TestActorKinds(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	skill, _ := e.createSkill(e.a, "demo")
	e.createInstruction(e.a, "rules", 0, nil, "Rules")
	e.createProfile(e.a, "base", "Base", "", nil)
	blob := []byte("a blob")
	blobHash := content.HashBytes(blob)
	if err := e.svc.PutBlob(ctx, e.a, blobHash, blob); err != nil {
		t.Fatal(err)
	}

	machine := actor.Actor{Kind: actor.Machine, ID: uuid.NewV7(), OwnerID: e.ownerA}
	tokenNone := actor.Actor{Kind: actor.Token, ID: uuid.NewV7(), OwnerID: e.ownerA}
	tokenOther := actor.Actor{Kind: actor.Token, ID: uuid.NewV7(), OwnerID: e.ownerA, Scopes: []string{"secrets:read"}}
	tokenRead := actor.Actor{Kind: actor.Token, ID: uuid.NewV7(), OwnerID: e.ownerA, Scopes: []string{library.ScopeLibraryRead}}
	tokenWrite := actor.Actor{Kind: actor.Token, ID: uuid.NewV7(), OwnerID: e.ownerA, Scopes: []string{library.ScopeLibraryWrite}}

	n := 0
	reads := map[string]func(a actor.Actor) error{
		"list skills":    func(a actor.Actor) error { _, err := e.svc.ListSkills(ctx, a, false); return err },
		"get skill":      func(a actor.Actor) error { _, _, err := e.svc.GetSkill(ctx, a, "demo"); return err },
		"skill versions": func(a actor.Actor) error { _, err := e.svc.ListSkillVersions(ctx, a, "demo"); return err },
		"list fragments": func(a actor.Actor) error { _, err := e.svc.ListInstructions(ctx, a, false); return err },
		"get fragment":   func(a actor.Actor) error { _, err := e.svc.GetInstruction(ctx, a, "rules"); return err },
		"fragment versions": func(a actor.Actor) error {
			_, err := e.svc.ListInstructionVersions(ctx, a, "rules")
			return err
		},
		"list profiles": func(a actor.Actor) error { _, err := e.svc.ListProfiles(ctx, a); return err },
		"get profile":   func(a actor.Actor) error { _, err := e.svc.GetProfile(ctx, a, "base"); return err },
		"profile items": func(a actor.Actor) error { _, err := e.svc.GetProfileItems(ctx, a, "base"); return err },
		"manifest":      func(a actor.Actor) error { _, err := e.svc.ResolveManifest(ctx, a, "base"); return err },
		"render": func(a actor.Actor) error {
			_, err := e.svc.RenderInstructions(ctx, a, "base", "opencode")
			return err
		},
		"blob usage": func(a actor.Actor) error { _, err := e.svc.BlobUsage(ctx, a); return err },
	}
	writes := map[string]func(a actor.Actor) error{
		"create skill": func(a actor.Actor) error {
			n++
			slug := fmt.Sprintf("new-%d", n)
			_, _, _, err := e.svc.CreateSkill(ctx, a, library.CreateSkillInput{Slug: slug, Files: filesFor(slug, "d")})
			return err
		},
		"push version": func(a actor.Actor) error {
			_, _, err := e.svc.AddSkillVersion(ctx, a, "demo", library.AddSkillVersionInput{Files: filesFor("demo", "v")})
			return err
		},
		"restore": func(a actor.Actor) error {
			_, err := e.svc.RestoreSkillVersion(ctx, a, "demo", library.RestoreSkillInput{Version: 1})
			return err
		},
		"describe": func(a actor.Actor) error {
			_, err := e.svc.UpdateSkillDescription(ctx, a, "demo", "x")
			return err
		},
		"missing blobs": func(a actor.Actor) error {
			_, err := e.svc.MissingBlobs(ctx, a, []content.Hash{blobHash})
			return err
		},
		"put blob": func(a actor.Actor) error { return e.svc.PutBlob(ctx, a, blobHash, blob) },
		"create fragment": func(a actor.Actor) error {
			n++
			_, _, err := e.svc.CreateInstruction(ctx, a, library.CreateInstructionInput{Slug: fmt.Sprintf("f-%d", n), Title: "t", Body: []byte("b")})
			return err
		},
		"update fragment": func(a actor.Actor) error {
			_, err := e.svc.UpdateInstruction(ctx, a, "rules", library.UpdateInstructionInput{Title: ptr("T")})
			return err
		},
		"fragment version": func(a actor.Actor) error {
			_, err := e.svc.AddInstructionVersion(ctx, a, "rules", library.AddInstructionVersionInput{Body: []byte(fmt.Sprint(n))})
			n++
			return err
		},
		"create profile": func(a actor.Actor) error {
			n++
			_, err := e.svc.CreateProfile(ctx, a, library.CreateProfileInput{Slug: fmt.Sprintf("p-%d", n), Name: "P"})
			return err
		},
		"update profile": func(a actor.Actor) error {
			n++
			_, err := e.svc.UpdateProfile(ctx, a, "base", library.UpdateProfileInput{Name: ptr(fmt.Sprint("Base ", n))})
			return err
		},
		"replace items": func(a actor.Actor) error {
			p, err := e.svc.GetProfile(ctx, e.a, "base")
			if err != nil {
				return err
			}
			_, err = e.svc.ReplaceProfileItems(ctx, a, "base", p.Revision, []library.ItemInput{
				{Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeInclude},
			})
			return err
		},
		"delete profile": func(a actor.Actor) error { return e.svc.DeleteProfile(ctx, a, "does-not-exist") },
		"archive":        func(a actor.Actor) error { _, err := e.svc.ArchiveSkill(ctx, a, "does-not-exist"); return err },
		"archive fragment": func(a actor.Actor) error {
			_, err := e.svc.ArchiveInstruction(ctx, a, "does-not-exist")
			return err
		},
		"unarchive fragment": func(a actor.Actor) error {
			_, err := e.svc.UnarchiveInstruction(ctx, a, "does-not-exist")
			return err
		},
	}
	getBlob := func(a actor.Actor) error { _, err := e.svc.GetBlob(ctx, a, blobHash); return err }

	forbidden := func(t *testing.T, err error) {
		t.Helper()
		wantKind(t, err, apperr.KindForbidden)
		wantCode(t, err, apperr.CodeForbidden)
	}
	allowed := func(t *testing.T, err error) {
		t.Helper()
		if apperr.IsKind(err, apperr.KindForbidden) || apperr.IsKind(err, apperr.KindUnauthorized) {
			t.Fatalf("refused: %v", err)
		}
	}

	t.Run("machine", func(t *testing.T) {
		for name, call := range reads {
			t.Run("read "+name, func(t *testing.T) { forbidden(t, call(machine)) })
		}
		for name, call := range writes {
			t.Run("write "+name, func(t *testing.T) { forbidden(t, call(machine)) })
		}
		// This machine has no row, so no profile and nothing reachable: it's treated as revoked. Reachability with
		// real machines is tested in machines_test.go.
		t.Run("get blob", func(t *testing.T) {
			wantCode(t, getBlob(machine), "machine_revoked")
			wantCode(t, e.svc.HasBlob(ctx, machine, blobHash), "machine_revoked")
		})
	})
	for _, tok := range []struct {
		name string
		a    actor.Actor
	}{{"token without scopes", tokenNone}, {"token with other scopes", tokenOther}} {
		t.Run(tok.name, func(t *testing.T) {
			for name, call := range reads {
				t.Run("read "+name, func(t *testing.T) { forbidden(t, call(tok.a)) })
			}
			for name, call := range writes {
				t.Run("write "+name, func(t *testing.T) { forbidden(t, call(tok.a)) })
			}
			t.Run("get blob", func(t *testing.T) { forbidden(t, getBlob(tok.a)) })
		})
	}
	t.Run("token library:read", func(t *testing.T) {
		for name, call := range reads {
			t.Run("read "+name, func(t *testing.T) { allowed(t, call(tokenRead)) })
		}
		for name, call := range writes {
			t.Run("write "+name, func(t *testing.T) { forbidden(t, call(tokenRead)) })
		}
		t.Run("get blob", func(t *testing.T) { allowed(t, getBlob(tokenRead)) })
	})
	t.Run("token library:write", func(t *testing.T) {
		for name, call := range reads {
			t.Run("read "+name, func(t *testing.T) { allowed(t, call(tokenWrite)) })
		}
		for name, call := range writes {
			t.Run("write "+name, func(t *testing.T) { allowed(t, call(tokenWrite)) })
		}
		t.Run("get blob", func(t *testing.T) { allowed(t, getBlob(tokenWrite)) })
	})
	// A token's versions have no author (author_id references users), and its events name the token.
	v, _, err := e.svc.AddSkillVersion(ctx, tokenWrite, "demo", library.AddSkillVersionInput{Files: filesFor("demo", "by token")})
	if err != nil {
		t.Fatal(err)
	}
	if v.AuthorID != nil {
		t.Errorf("token version author = %v, want nil", v.AuthorID)
	}
	evs := e.events(e.ownerA)
	if last := evs[len(evs)-1]; last.ActorType != "token" {
		t.Errorf("last event actor = %q, want token", last.ActorType)
	}
}

// sameShape compares two errors for "doesn't exist" and "belongs to someone else": same kind, code and field,
// and the same message once the identifier the caller sent is replaced.
func sameShape(t *testing.T, missing, foreign error, missingID, foreignID string) {
	t.Helper()
	m, ok1 := apperr.As(missing)
	f, ok2 := apperr.As(foreign)
	if !ok1 || !ok2 {
		t.Fatalf("errors aren't apperr: missing=%v foreign=%v", missing, foreign)
	}
	fm := strings.ReplaceAll(f.Message, foreignID, "<id>")
	mm := strings.ReplaceAll(m.Message, missingID, "<id>")
	if m.Kind != f.Kind || m.Code != f.Code || m.Field != f.Field || mm != fm {
		t.Fatalf("missing and foreign differ:\n missing: %+v\n foreign: %+v", m, f)
	}
}

func TestCrossOwnerReferences(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	aliceSkill, _ := e.createSkill(e.a, "alice-skill")
	if _, _, err := e.svc.AddSkillVersion(ctx, e.a, "alice-skill", library.AddSkillVersionInput{Files: filesFor("alice-skill", "v2")}); err != nil {
		t.Fatal(err)
	}
	aliceFrag := e.createInstruction(e.a, "alice-frag", 0, nil, "A's")
	e.createProfile(e.a, "alice-root", "Alice", "", nil)
	bob := e.createProfile(e.b, "bob", "Bob", "", nil)
	bobChild := e.createProfile(e.b, "bob-child", "Bob child", "bob", nil)
	unknown := uuid.NewV7()

	t.Run("create with another user's parent", func(t *testing.T) {
		_, foreign := e.svc.CreateProfile(ctx, e.b, library.CreateProfileInput{Slug: "x", Name: "X", ParentSlug: "alice-root"})
		_, missing := e.svc.CreateProfile(ctx, e.b, library.CreateProfileInput{Slug: "x", Name: "X", ParentSlug: "nobody"})
		wantCode(t, foreign, apperr.CodeNotFound)
		sameShape(t, missing, foreign, "nobody", "alice-root")
	})
	t.Run("update to another user's parent", func(t *testing.T) {
		_, foreign := e.svc.UpdateProfile(ctx, e.b, "bob", library.UpdateProfileInput{ParentSlug: ptr("alice-root")})
		_, missing := e.svc.UpdateProfile(ctx, e.b, "bob", library.UpdateProfileInput{ParentSlug: ptr("nobody")})
		wantCode(t, foreign, apperr.CodeNotFound)
		sameShape(t, missing, foreign, "nobody", "alice-root")
	})
	for _, tc := range []struct {
		name string
		item func(ref uuid.UUID) library.ItemInput
	}{
		{"include skill", func(ref uuid.UUID) library.ItemInput {
			return library.ItemInput{Kind: manifest.KindSkill, RefID: ref, Mode: manifest.ModeInclude}
		}},
		{"pin skill version", func(ref uuid.UUID) library.ItemInput {
			return library.ItemInput{Kind: manifest.KindSkill, RefID: ref, Mode: manifest.ModeInclude, Pin: &manifest.Pin{Version: 2}}
		}},
		{"exclude skill", func(ref uuid.UUID) library.ItemInput {
			return library.ItemInput{Kind: manifest.KindSkill, RefID: ref, Mode: manifest.ModeExclude}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, foreign := e.svc.ReplaceProfileItems(ctx, e.b, "bob-child", bobChild.Revision, []library.ItemInput{tc.item(aliceSkill.ID)})
			_, missing := e.svc.ReplaceProfileItems(ctx, e.b, "bob-child", bobChild.Revision, []library.ItemInput{tc.item(unknown)})
			wantKind(t, foreign, apperr.KindInvalid)
			sameShape(t, missing, foreign, unknown.String(), aliceSkill.ID.String())
		})
	}
	for _, mode := range []string{manifest.ModeInclude, manifest.ModeExclude} {
		t.Run(mode+" fragment", func(t *testing.T) {
			item := func(ref uuid.UUID) []library.ItemInput {
				return []library.ItemInput{{Kind: manifest.KindInstructionFragment, RefID: ref, Mode: mode, Pin: &manifest.Pin{Version: 1}}}
			}
			_, foreign := e.svc.ReplaceProfileItems(ctx, e.b, "bob", bob.Revision, item(aliceFrag.ID))
			_, missing := e.svc.ReplaceProfileItems(ctx, e.b, "bob", bob.Revision, item(unknown))
			wantKind(t, foreign, apperr.KindInvalid)
			sameShape(t, missing, foreign, unknown.String(), aliceFrag.ID.String())
		})
	}
	t.Run("restore another user's skill version", func(t *testing.T) {
		_, foreign := e.svc.RestoreSkillVersion(ctx, e.b, "alice-skill", library.RestoreSkillInput{Version: 1})
		_, missing := e.svc.RestoreSkillVersion(ctx, e.b, "nobody", library.RestoreSkillInput{Version: 1})
		wantCode(t, foreign, apperr.CodeNotFound)
		sameShape(t, missing, foreign, "nobody", "alice-skill")
	})
	// Nothing of B's changed and B wrote no events beyond creating its profiles.
	if got := e.profileRevOf(e.b, "bob-child"); got != bobChild.Revision {
		t.Errorf("bob-child revision = %d, want %d", got, bobChild.Revision)
	}
	if kinds := e.eventKinds(e.ownerB); len(kinds) != 2 {
		t.Errorf("B events = %v", kinds)
	}
}

func (e *env) profileRevOf(a actor.Actor, slug string) int64 {
	e.t.Helper()
	p, err := e.svc.GetProfile(context.Background(), a, slug)
	if err != nil {
		e.t.Fatal(err)
	}
	return p.Revision
}

// The database refuses rows that point at another user's rows, whatever the application does.
func TestDatabaseEnforcesOwnerIsolation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	aliceSkill, aliceVersion := e.createSkill(e.a, "alice-skill")
	aliceFrag := e.createInstruction(e.a, "alice-frag", 0, nil, "A's")
	aliceProfile := e.createProfile(e.a, "alice", "Alice", "", nil)
	aliceSkill2, _ := e.createSkill(e.a, "alice-skill-2")
	aliceFrag2 := e.createInstruction(e.a, "alice-frag-2", 0, nil, "A's second")
	bobSkill, _ := e.createSkill(e.b, "bob-skill")
	bobProfile := e.createProfile(e.b, "bob", "Bob", "", nil)
	var aliceFragVersion uuid.UUID
	if err := e.st.Pool.QueryRow(ctx, `SELECT current_version_id FROM instruction_fragments WHERE id = $1`, aliceFrag.ID).Scan(&aliceFragVersion); err != nil {
		t.Fatal(err)
	}
	var bobTree []byte
	if err := e.st.Pool.QueryRow(ctx, `SELECT tree_sha256 FROM skill_versions WHERE skill_id = $1`, bobSkill.ID).Scan(&bobTree); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		sql  string
		args []any
		code string // SQLSTATE
	}{
		{"version of another user's skill", `INSERT INTO skill_versions (id, owner_id, skill_id, version, tree_sha256, created_from, created_at)
			VALUES ($1, $2, $3, 99, $4, 'console', now())`, []any{uuid.NewV7(), e.ownerB, aliceSkill.ID, bobTree}, "23503"},
		{"current version from another user", `UPDATE skills SET current_version_id = $1 WHERE id = $2`,
			[]any{aliceVersion.ID, bobSkill.ID}, "23503"},
		{"current version of another skill", `UPDATE skills SET current_version_id = $1 WHERE id = $2`,
			[]any{aliceVersion.ID, aliceSkill2.ID}, "23503"},
		{"current version of another fragment", `UPDATE instruction_fragments SET current_version_id = $1 WHERE id = $2`,
			[]any{aliceFragVersion, aliceFrag2.ID}, "23503"},
		{"fragment version of another user's fragment", `INSERT INTO instruction_versions (id, owner_id, fragment_id, version, body_sha256, created_at)
			VALUES ($1, $2, $3, 99, $4, now())`, []any{uuid.NewV7(), e.ownerB, aliceFrag.ID, bobTree}, "23503"},
		{"another user's parent", `UPDATE profiles SET parent_id = $1 WHERE id = $2`,
			[]any{aliceProfile.ID, bobProfile.ID}, "23503"},
		{"item in another user's profile", `INSERT INTO profile_items (id, owner_id, profile_id, kind, skill_id, mode, created_at, updated_at)
			VALUES ($1, $2, $3, 'skill', $4, 'include', now(), now())`, []any{uuid.NewV7(), e.ownerB, aliceProfile.ID, bobSkill.ID}, "23503"},
		{"item for another user's skill", `INSERT INTO profile_items (id, owner_id, profile_id, kind, skill_id, mode, created_at, updated_at)
			VALUES ($1, $2, $3, 'skill', $4, 'include', now(), now())`, []any{uuid.NewV7(), e.ownerB, bobProfile.ID, aliceSkill.ID}, "23503"},
		{"item for another user's fragment", `INSERT INTO profile_items (id, owner_id, profile_id, kind, fragment_id, mode, created_at, updated_at)
			VALUES ($1, $2, $3, 'instruction_fragment', $4, 'include', now(), now())`, []any{uuid.NewV7(), e.ownerB, bobProfile.ID, aliceFrag.ID}, "23503"},
		{"item with two refs", `INSERT INTO profile_items (id, owner_id, profile_id, kind, skill_id, fragment_id, mode, created_at, updated_at)
			VALUES ($1, $2, $3, 'skill', $4, $5, 'include', now(), now())`, []any{uuid.NewV7(), e.ownerA, aliceProfile.ID, aliceSkill.ID, aliceFrag.ID}, "23514"},
		{"item with no ref", `INSERT INTO profile_items (id, owner_id, profile_id, kind, mode, created_at, updated_at)
			VALUES ($1, $2, $3, 'skill', 'include', now(), now())`, []any{uuid.NewV7(), e.ownerA, aliceProfile.ID}, "23514"},
		{"item whose ref doesn't match its kind", `INSERT INTO profile_items (id, owner_id, profile_id, kind, fragment_id, mode, created_at, updated_at)
			VALUES ($1, $2, $3, 'skill', $4, 'include', now(), now())`, []any{uuid.NewV7(), e.ownerA, aliceProfile.ID, aliceFrag.ID}, "23514"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.st.Pool.Exec(ctx, tc.sql, tc.args...)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != tc.code {
				t.Fatalf("err = %v, want SQLSTATE %s", err, tc.code)
			}
		})
	}
	// The same rows within one owner are fine.
	if _, err := e.st.Pool.Exec(ctx, `INSERT INTO profile_items (id, owner_id, profile_id, kind, fragment_id, mode, created_at, updated_at)
		VALUES ($1, $2, $3, 'instruction_fragment', $4, 'include', now(), now())`, uuid.NewV7(), e.ownerA, aliceProfile.ID, aliceFrag.ID); err != nil {
		t.Fatalf("same-owner item: %v", err)
	}
}

// Concurrent parent changes never produce a two-level chain or a cycle.
func TestConcurrentParentChanges(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	acceptable := func(err error) bool {
		return err == nil || apperr.IsKind(err, apperr.KindInvalid) || apperr.IsCode(err, "conflict_retry")
	}
	for round := range 15 {
		// Child-to-be first, so its ID is lower than the parent's (locks must still be taken in ID order).
		x := fmt.Sprintf("x%d", round)
		y := fmt.Sprintf("y%d", round)
		z := fmt.Sprintf("z%d", round)
		for _, slug := range []string{y, x, z} {
			e.createProfile(e.a, slug, slug, "", nil)
		}
		var wg sync.WaitGroup
		errs := make([]error, 4)
		ops := []func() error{
			// y → x while x → z: both succeeding would be the chain y → x → z.
			func() error {
				_, err := e.svc.UpdateProfile(ctx, e.a, y, library.UpdateProfileInput{ParentSlug: ptr(x)})
				return err
			},
			func() error {
				_, err := e.svc.UpdateProfile(ctx, e.a, x, library.UpdateProfileInput{ParentSlug: ptr(z)})
				return err
			},
			// z → y: with the above, a cycle y → x → z → y.
			func() error {
				_, err := e.svc.UpdateProfile(ctx, e.a, z, library.UpdateProfileInput{ParentSlug: ptr(y)})
				return err
			},
			// A new child of x while x may be getting a parent.
			func() error {
				_, err := e.svc.CreateProfile(ctx, e.a, library.CreateProfileInput{Slug: fmt.Sprintf("c%d", round), Name: "c", ParentSlug: x})
				return err
			},
		}
		for i, op := range ops {
			wg.Go(func() { errs[i] = op() })
		}
		wg.Wait()
		for i, err := range errs {
			if !acceptable(err) {
				t.Fatalf("round %d op %d: %v", round, i, err)
			}
		}
	}
	var chains int
	if err := e.st.Pool.QueryRow(ctx, `SELECT count(*) FROM profiles p JOIN profiles parent ON parent.id = p.parent_id
		WHERE parent.parent_id IS NOT NULL`).Scan(&chains); err != nil {
		t.Fatal(err)
	}
	if chains != 0 {
		t.Fatalf("%d profiles have a parent with a parent", chains)
	}
}

// Whatever runs concurrently, a profile's revision changes whenever its resolved manifest changes: no reader
// ever sees two different manifests under one revision.
func TestConcurrentChangesNeverMissARevisionBump(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for round := range 10 {
		child := fmt.Sprintf("child%d", round)
		parent := fmt.Sprintf("parent%d", round)
		skillSlug := fmt.Sprintf("skill%d", round)
		e.createProfile(e.a, child, "Child", "", nil) // lower ID than its parent-to-be
		p := e.createProfile(e.a, parent, "Parent", "", nil)
		skill, _ := e.createSkill(e.a, skillSlug)
		frag := e.createInstruction(e.a, fmt.Sprintf("frag%d", round), 0, nil, "v1")

		seen := map[string]map[int64]string{child: {}, parent: {}}
		var mu sync.Mutex
		var violation error
		stop := make(chan struct{})
		var readers sync.WaitGroup
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				for _, slug := range []string{child, parent} {
					m, err := e.svc.ResolveManifest(ctx, e.a, slug)
					if err != nil {
						continue
					}
					rev := m.Revision
					m.Revision = 0
					b, _ := json.Marshal(m)
					mu.Lock()
					if prev, ok := seen[slug][rev]; ok && prev != string(b) && violation == nil {
						violation = fmt.Errorf("%s revision %d has two manifests:\n %s\n %s", slug, rev, prev, b)
					}
					seen[slug][rev] = string(b)
					mu.Unlock()
				}
			}
		})

		var wg sync.WaitGroup
		errs := make([]error, 3)
		wg.Go(func() {
			_, errs[0] = e.svc.ReplaceProfileItems(ctx, e.a, parent, p.Revision, []library.ItemInput{
				{Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeInclude},
				{Kind: manifest.KindInstructionFragment, RefID: frag.ID, Mode: manifest.ModeInclude},
			})
		})
		wg.Go(func() {
			_, errs[1] = e.svc.UpdateProfile(ctx, e.a, child, library.UpdateProfileInput{ParentSlug: ptr(parent)})
		})
		wg.Go(func() {
			_, _, errs[2] = e.svc.AddSkillVersion(ctx, e.a, skillSlug, library.AddSkillVersionInput{Files: filesFor(skillSlug, "v2")})
			if errs[2] == nil {
				_, errs[2] = e.svc.AddInstructionVersion(ctx, e.a, fmt.Sprintf("frag%d", round), library.AddInstructionVersionInput{Body: []byte("v2")})
			}
		})
		wg.Wait()
		close(stop)
		readers.Wait()
		for i, err := range errs {
			if err != nil && !apperr.IsCode(err, "conflict_retry") {
				t.Fatalf("round %d op %d: %v", round, i, err)
			}
		}
		// One final read of each, after everything committed, joins the comparison.
		for _, slug := range []string{child, parent} {
			m, err := e.svc.ResolveManifest(ctx, e.a, slug)
			if err != nil {
				t.Fatal(err)
			}
			rev := m.Revision
			m.Revision = 0
			b, _ := json.Marshal(m)
			if prev, ok := seen[slug][rev]; ok && prev != string(b) && violation == nil {
				violation = fmt.Errorf("%s revision %d has two manifests:\n %s\n %s", slug, rev, prev, b)
			}
		}
		if violation != nil {
			t.Fatalf("round %d: %v", round, violation)
		}
	}
}

func TestPositionLimits(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for _, pos := range []int{library.MinPosition - 1, library.MaxPosition + 1, 1 << 40} {
		_, _, err := e.svc.CreateInstruction(ctx, e.a, library.CreateInstructionInput{Slug: "x", Title: "x", Position: pos, Body: []byte("b")})
		wantCode(t, err, apperr.CodeInvalid)
	}
	e.createInstruction(e.a, "ok", library.MaxPosition, nil, "b")
	_, err := e.svc.UpdateInstruction(ctx, e.a, "ok", library.UpdateInstructionInput{Position: ptr(library.MinPosition - 1)})
	wantCode(t, err, apperr.CodeInvalid)
	if _, err := e.svc.RestoreSkillVersion(ctx, e.a, "nope", library.RestoreSkillInput{Version: 1 << 40}); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Errorf("huge restore version: %v", err)
	}
}
