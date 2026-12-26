package library_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/zeyrie/gokit/clock"
	"github.com/zeyrie/gokit/ids"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/content"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/manifest"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/storetest"
)

var start = time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)

type env struct {
	t      *testing.T
	st     *store.Store
	svc    *library.Service
	clock  *clock.Fake
	ids    *ids.Sequence
	a      actor.Actor
	b      actor.Actor
	ownerA uuid.UUID
	ownerB uuid.UUID
}

func newEnv(t *testing.T, opts ...library.Option) *env {
	t.Helper()
	st := storetest.New(t)
	c := clock.NewFake(start)
	idSource := &ids.Sequence{}
	svc := library.New(st, events.NewRecorder(c), idSource, c, opts...)
	ownerA, ownerB := uuid.NewV7(), uuid.NewV7()
	for i, pair := range []struct {
		id   uuid.UUID
		name string
	}{{ownerA, "alice"}, {ownerB, "bob"}} {
		if _, err := st.Pool.Exec(context.Background(),
			`INSERT INTO users (id, username, email, created_at, updated_at) VALUES ($1, $2, $3, $4, $4)`,
			pair.id, pair.name, fmt.Sprintf("%s-%d@example.com", pair.name, i), start); err != nil {
			t.Fatalf("create user: %v", err)
		}
	}
	return &env{
		t:      t,
		st:     st,
		svc:    svc,
		clock:  c,
		ids:    idSource,
		a:      actor.Actor{Kind: actor.User, ID: ownerA, OwnerID: ownerA},
		b:      actor.Actor{Kind: actor.User, ID: ownerB, OwnerID: ownerB},
		ownerA: ownerA,
		ownerB: ownerB,
	}
}

type eventRow struct {
	Kind        string
	ActorType   string
	SubjectType string
	SubjectID   *uuid.UUID
	Data        map[string]any
}

func (e *env) events(owner uuid.UUID) []eventRow {
	e.t.Helper()
	rows, err := e.st.Pool.Query(context.Background(),
		`SELECT kind, actor_type, subject_type, subject_id, data FROM events WHERE owner_id = $1 ORDER BY id`, owner)
	if err != nil {
		e.t.Fatalf("list events: %v", err)
	}
	defer rows.Close()
	var out []eventRow
	for rows.Next() {
		var r eventRow
		var data []byte
		if err := rows.Scan(&r.Kind, &r.ActorType, &r.SubjectType, &r.SubjectID, &data); err != nil {
			e.t.Fatal(err)
		}
		if err := json.Unmarshal(data, &r.Data); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) eventKinds(owner uuid.UUID) []string {
	e.t.Helper()
	var kinds []string
	for _, ev := range e.events(owner) {
		kinds = append(kinds, ev.Kind)
	}
	return kinds
}

func mdFor(slug, description string) []byte {
	return []byte(fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n# %s\n", slug, description, slug))
}

func filesFor(slug, description string, extra ...content.File) []content.File {
	files := []content.File{{Path: "SKILL.md", Data: mdFor(slug, description)}}
	return append(files, extra...)
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want error with code %q, got nil", code)
	}
	e, ok := apperr.As(err)
	if !ok {
		t.Fatalf("err = %v, want an apperr with code %q", err, code)
	}
	if e.Code != code {
		t.Fatalf("err code = %q (%v), want %q", e.Code, err, code)
	}
}

func wantKind(t *testing.T, err error, kind apperr.Kind) {
	t.Helper()
	if err == nil {
		t.Fatalf("want error of kind %v, got nil", kind)
	}
	if !apperr.IsKind(err, kind) {
		t.Fatalf("err = %v, want kind %v", err, kind)
	}
}

func (e *env) createSkill(a actor.Actor, slug string, extra ...content.File) (library.Skill, library.SkillVersion) {
	e.t.Helper()
	skill, version, _, err := e.svc.CreateSkill(context.Background(), a, library.CreateSkillInput{
		Slug:    slug,
		Message: "first",
		Files:   filesFor(slug, "Description of "+slug, extra...),
	})
	if err != nil {
		e.t.Fatalf("create skill %q: %v", slug, err)
	}
	return skill, version
}

func (e *env) createInstruction(a actor.Actor, slug string, position int, targets []string, body string) library.Instruction {
	e.t.Helper()
	instr, _, err := e.svc.CreateInstruction(context.Background(), a, library.CreateInstructionInput{
		Slug:     slug,
		Title:    "Title " + slug,
		Targets:  targets,
		Position: position,
		Body:     []byte(body),
	})
	if err != nil {
		e.t.Fatalf("create instruction %q: %v", slug, err)
	}
	return instr
}

func (e *env) createProfile(a actor.Actor, slug, name, parent string, targets []string) library.Profile {
	e.t.Helper()
	p, err := e.svc.CreateProfile(context.Background(), a, library.CreateProfileInput{
		Slug:       slug,
		Name:       name,
		ParentSlug: parent,
		Targets:    targets,
	})
	if err != nil {
		e.t.Fatalf("create profile %q: %v", slug, err)
	}
	return p
}

func TestActorRequired(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	cases := []struct {
		name string
		call func() error
	}{
		{"missing blobs", func() error { _, err := e.svc.MissingBlobs(ctx, actor.Actor{}, nil); return err }},
		{"put blob", func() error { return e.svc.PutBlob(ctx, actor.Actor{}, content.HashBytes([]byte("x")), []byte("x")) }},
		{"get blob", func() error { _, err := e.svc.GetBlob(ctx, actor.Actor{}, content.HashBytes([]byte("x"))); return err }},
		{"create skill", func() error {
			_, _, _, err := e.svc.CreateSkill(ctx, actor.Actor{}, library.CreateSkillInput{Slug: "x", Files: filesFor("x", "x")})
			return err
		}},
		{"list skills", func() error { _, err := e.svc.ListSkills(ctx, actor.Actor{}, false); return err }},
		{"create instruction", func() error {
			_, _, err := e.svc.CreateInstruction(ctx, actor.Actor{}, library.CreateInstructionInput{Slug: "x", Title: "x", Body: []byte("b")})
			return err
		}},
		{"create profile", func() error {
			_, err := e.svc.CreateProfile(ctx, actor.Actor{}, library.CreateProfileInput{Slug: "x", Name: "x"})
			return err
		}},
		{"resolve manifest", func() error { _, err := e.svc.ResolveManifest(ctx, actor.Actor{}, "x"); return err }},
		{"render", func() error { _, err := e.svc.RenderInstructions(ctx, actor.Actor{}, "x", "opencode"); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantKind(t, tc.call(), apperr.KindUnauthorized)
		})
	}
}

func TestBlobsOwnerScoped(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	data := []byte("shared bytes")
	h := content.HashBytes(data)

	if err := e.svc.PutBlob(ctx, e.a, h, data); err != nil {
		t.Fatal(err)
	}

	// The owner gets their blob back.
	got, err := e.svc.GetBlob(ctx, e.a, h)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("GetBlob(A) = %q, %v", got, err)
	}
	missing, err := e.svc.MissingBlobs(ctx, e.a, []content.Hash{h, content.HashBytes([]byte("other"))})
	if err != nil || len(missing) != 1 || missing[0] != content.HashBytes([]byte("other")) {
		t.Errorf("MissingBlobs(A) = %v, %v", missing, err)
	}

	// Another user doesn't have it: missing, not found on GET, and its own copy is stored separately.
	missing, err = e.svc.MissingBlobs(ctx, e.b, []content.Hash{h})
	if err != nil || len(missing) != 1 || missing[0] != h {
		t.Errorf("MissingBlobs(B) = %v, %v; want [%s]", missing, err, h)
	}
	_, err = e.svc.GetBlob(ctx, e.b, h)
	wantCode(t, err, apperr.CodeNotFound)
	// A hash that nobody has gives the same not_found problem.
	_, errNone := e.svc.GetBlob(ctx, e.b, content.HashBytes([]byte("nobody")))
	if err == nil || errNone == nil || err.Error() != errNone.Error() || !apperr.IsCode(errNone, apperr.CodeNotFound) {
		t.Errorf("another user's hash and an unknown hash differ: %v vs %v", err, errNone)
	}

	if err := e.svc.PutBlob(ctx, e.b, h, data); err != nil {
		t.Fatalf("PutBlob(B): %v", err)
	}
	if usage, err := e.svc.BlobUsage(ctx, e.a); err != nil || usage != int64(len(data)) {
		t.Errorf("usage A = %d, %v", usage, err)
	}
	if usage, err := e.svc.BlobUsage(ctx, e.b); err != nil || usage != int64(len(data)) {
		t.Errorf("usage B = %d, %v", usage, err)
	}
	var rows int
	if err := e.st.Pool.QueryRow(ctx, `SELECT count(*) FROM blobs WHERE sha256 = $1`, h.Bytes()).Scan(&rows); err != nil || rows != 2 {
		t.Errorf("blob rows for shared hash = %d, %v; want 2 (one per owner)", rows, err)
	}
}

func TestBlobPutChecks(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	h := content.HashBytes([]byte("payload"))

	// A wrong hash is rejected.
	wantCode(t, e.svc.PutBlob(ctx, e.a, h, []byte("different")), "hash_mismatch")
	// More than 5 MB is rejected.
	big := make([]byte, content.MaxFileSize+1)
	wantCode(t, e.svc.PutBlob(ctx, e.a, content.HashBytes(big), big), content.CodeFileTooLarge)
	// Unknown blob is not found.
	_, err := e.svc.GetBlob(ctx, e.a, h)
	wantCode(t, err, apperr.CodeNotFound)
	// Missing with an empty list returns a non-nil empty list.
	missing, err := e.svc.MissingBlobs(ctx, e.a, nil)
	if err != nil || missing == nil || len(missing) != 0 {
		t.Errorf("MissingBlobs(nil) = %#v, %v", missing, err)
	}
}

func TestBlobQuota(t *testing.T) {
	e := newEnv(t, library.WithBlobQuota(10))
	ctx := context.Background()
	first := []byte("123456")
	second := []byte("78901") // 6 + 5 = 11 > 10
	h1, h2 := content.HashBytes(first), content.HashBytes(second)

	if err := e.svc.PutBlob(ctx, e.a, h1, first); err != nil {
		t.Fatal(err)
	}
	err := e.svc.PutBlob(ctx, e.a, h2, second)
	wantKind(t, err, apperr.KindTooLarge)
	wantCode(t, err, "quota_exceeded")

	// Re-uploading bytes already stored is a no-op and isn't charged again.
	if err := e.svc.PutBlob(ctx, e.a, h1, first); err != nil {
		t.Errorf("re-upload charged again: %v", err)
	}
	if usage, _ := e.svc.BlobUsage(ctx, e.a); usage != 6 {
		t.Errorf("usage = %d, want 6", usage)
	}
	// Another user has their own quota.
	if err := e.svc.PutBlob(ctx, e.b, h2, second); err != nil {
		t.Errorf("B's upload affected by A's quota: %v", err)
	}

	// A skill push that would pass the quota is rolled back completely.
	_, _, _, err = e.svc.CreateSkill(ctx, e.a, library.CreateSkillInput{
		Slug:  "big",
		Files: filesFor("big", "Too big", content.File{Path: "a.txt", Data: []byte("abcde")}, content.File{Path: "b.txt", Data: []byte("fghij")}),
	})
	wantKind(t, err, apperr.KindTooLarge)
	wantCode(t, err, "quota_exceeded")
	if _, _, err := e.svc.GetSkill(ctx, e.a, "big"); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Errorf("rolled-back skill is visible: %v", err)
	}
	if kinds := e.eventKinds(e.ownerA); len(kinds) != 0 {
		t.Errorf("events written for rolled-back push: %v", kinds)
	}
	if usage, _ := e.svc.BlobUsage(ctx, e.a); usage != 6 {
		t.Errorf("usage after rollback = %d, want 6", usage)
	}
}

func TestCreateSkill(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	files := filesFor("demo", "A demo skill",
		content.File{Path: "scripts/run.sh", Data: []byte("#!/bin/sh\n"), Mode: content.ModeExecutable})
	skill, version, warnings, err := e.svc.CreateSkill(ctx, e.a, library.CreateSkillInput{
		Slug:        "demo",
		Message:     "initial push",
		Files:       files,
		CreatedFrom: library.FromCLIPush,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v", warnings)
	}
	if skill.Slug != "demo" || skill.Origin != "own" || skill.Description != "A demo skill" || skill.CurrentVersion != 1 {
		t.Errorf("skill = %+v", skill)
	}
	if version.Version != 1 || version.Message != "initial push" || version.CreatedFrom != library.FromCLIPush {
		t.Errorf("version = %+v", version)
	}
	if version.AuthorID == nil || *version.AuthorID != e.ownerA {
		t.Errorf("author = %v", version.AuthorID)
	}
	tree, err := content.BuildTree(files)
	if err != nil {
		t.Fatal(err)
	}
	treeHash, _ := tree.Hash()
	if version.TreeSHA256 != treeHash {
		t.Errorf("tree hash = %s, want %s", version.TreeSHA256, treeHash)
	}
	var fm map[string]any
	if err := json.Unmarshal(version.Frontmatter, &fm); err != nil || fm["name"] != "demo" || fm["description"] != "A demo skill" {
		t.Errorf("frontmatter = %s, %v", version.Frontmatter, err)
	}
	// Every blob (files and tree) is readable for the owner, and the tree blob is canonical JSON.
	body, err := e.svc.GetBlob(ctx, e.a, treeHash)
	if err != nil {
		t.Fatalf("get tree blob: %v", err)
	}
	if parsed, err := content.ParseTree(body); err != nil || len(parsed) != 2 {
		t.Errorf("tree blob = %s, %v", body, err)
	}
	for _, f := range files {
		if _, err := e.svc.GetBlob(ctx, e.a, content.HashBytes(f.Data)); err != nil {
			t.Errorf("file blob %s missing: %v", f.Path, err)
		}
	}
	// Events: one skill.created with the version and tree.
	evs := e.events(e.ownerA)
	if len(evs) != 1 || evs[0].Kind != library.EventSkillCreated || evs[0].SubjectType != "skill" || evs[0].ActorType != "user" {
		t.Fatalf("events = %+v", evs)
	}
	if evs[0].SubjectID == nil || *evs[0].SubjectID != skill.ID || evs[0].Data["version"] != float64(1) {
		t.Errorf("event = %+v", evs[0])
	}
	// Current version matches.
	_, current, err := e.svc.GetSkill(ctx, e.a, "demo")
	if err != nil || current.ID != version.ID {
		t.Errorf("current = %+v, %v", current, err)
	}
}

func TestCreateSkillValidationAndWarnings(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	// Rule-breaking slugs are rejected.
	for _, slug := range []string{"", "Upper", "-lead", "trail-", "double--hyphen", "has space", strings.Repeat("a", 65)} {
		_, _, _, err := e.svc.CreateSkill(ctx, e.a, library.CreateSkillInput{Slug: slug, Files: filesFor("x", "x")})
		wantKind(t, err, apperr.KindInvalid)
	}
	// Missing SKILL.md and unsafe paths are rejected, and nothing is stored.
	_, _, _, err := e.svc.CreateSkill(ctx, e.a, library.CreateSkillInput{Slug: "nope", Files: []content.File{{Path: "README.md", Data: []byte("x")}}})
	wantCode(t, err, content.CodeMissingSkillMD)
	_, _, _, err = e.svc.CreateSkill(ctx, e.a, library.CreateSkillInput{
		Slug:  "escape",
		Files: filesFor("escape", "x", content.File{Path: "../outside", Data: []byte("x")}),
	})
	wantCode(t, err, content.CodeUnsafePath)
	// File over 5 MB.
	big := content.File{Path: "big.bin", Data: make([]byte, content.MaxFileSize+1)}
	_, _, _, err = e.svc.CreateSkill(ctx, e.a, library.CreateSkillInput{Slug: "big", Files: filesFor("big", "x", big)})
	wantCode(t, err, content.CodeFileTooLarge)
	// Nothing left behind.
	if list, _ := e.svc.ListSkills(ctx, e.a, true); len(list) != 0 {
		t.Errorf("rejected pushes left skills: %+v", list)
	}
	if len(e.events(e.ownerA)) != 0 {
		t.Errorf("rejected pushes wrote events: %v", e.eventKinds(e.ownerA))
	}

	// Warnings don't block the push; SKILL.md is stored byte-for-byte.
	md := []byte("---\nname: other\ndescription: " + strings.Repeat("a", 1537) + "\n---\n# Exact  \n")
	_, version, warnings, err := e.svc.CreateSkill(ctx, e.a, library.CreateSkillInput{
		Slug:  "warned",
		Files: []content.File{{Path: "SKILL.md", Data: md}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, w := range warnings {
		codes = append(codes, w.Code)
	}
	if strings.Join(codes, ",") != "description_too_long,name_mismatch" {
		t.Errorf("warnings = %v", codes)
	}
	storedMD, err := e.svc.GetBlob(ctx, e.a, content.HashBytes(md))
	if err != nil || !bytes.Equal(storedMD, md) {
		t.Errorf("SKILL.md was not stored byte-for-byte: %q, %v", storedMD, err)
	}
	if version.TreeSHA256.IsZero() {
		t.Error("no tree hash")
	}
	// Missing description warns but is stored too.
	_, _, warnings, err = e.svc.CreateSkill(ctx, e.a, library.CreateSkillInput{
		Slug:  "nodesc",
		Files: []content.File{{Path: "SKILL.md", Data: []byte("# No frontmatter\n")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 || warnings[0].Code != content.WarnMissingDescription {
		t.Errorf("warnings = %+v", warnings)
	}

	// Duplicate slug conflicts.
	_, _, _, err = e.svc.CreateSkill(ctx, e.a, library.CreateSkillInput{Slug: "warned", Files: filesFor("warned", "x")})
	wantCode(t, err, "slug_taken")
	// Another user can use the same slug.
	if _, _, _, err := e.svc.CreateSkill(ctx, e.b, library.CreateSkillInput{Slug: "warned", Files: filesFor("warned", "Bob's")}); err != nil {
		t.Errorf("other owner couldn't reuse slug: %v", err)
	}

	// Tar.gz pushes work too and mark created_from.
	var tarBuf bytes.Buffer
	tree, _ := content.BuildTree(filesFor("fromtar", "From a tar"))
	// Export needs blobs; use a map from the files.
	blobs := map[content.Hash][]byte{}
	for _, f := range filesFor("fromtar", "From a tar") {
		blobs[content.HashBytes(f.Data)] = f.Data
	}
	if err := content.ExportTarGz(&tarBuf, tree, func(h content.Hash) ([]byte, error) { return blobs[h], nil }); err != nil {
		t.Fatal(err)
	}
	_, v, _, err := e.svc.CreateSkill(ctx, e.a, library.CreateSkillInput{Slug: "fromtar", TarGz: tarBuf.Bytes(), CreatedFrom: library.FromCLIPush})
	if err != nil || v.CreatedFrom != library.FromCLIPush {
		t.Errorf("tar push = %+v, %v", v, err)
	}
	// Both files and tar is invalid.
	_, _, _, err = e.svc.CreateSkill(ctx, e.a, library.CreateSkillInput{Slug: "both", Files: filesFor("both", "x"), TarGz: tarBuf.Bytes()})
	wantKind(t, err, apperr.KindInvalid)
}

func TestSkillVersionsRestoreAndArchive(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	skill, _ := e.createSkill(e.a, "demo")
	e.clock.Advance(time.Minute)

	v2, warnings, err := e.svc.AddSkillVersion(ctx, e.a, "demo", library.AddSkillVersionInput{
		Message: "second",
		Files:   filesFor("demo", "Second description", content.File{Path: "new.md", Data: []byte("new")}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 || v2.Version != 2 || v2.SkillID != skill.ID {
		t.Errorf("v2 = %+v, warnings %v", v2, warnings)
	}
	got, _, _ := e.svc.GetSkill(ctx, e.a, "demo")
	if got.CurrentVersion != 2 || got.Description != "Second description" {
		t.Errorf("skill after v2 = %+v", got)
	}
	versions, err := e.svc.ListSkillVersions(ctx, e.a, "demo")
	if err != nil || len(versions) != 2 || versions[0].Version != 2 || versions[1].Version != 1 {
		t.Fatalf("versions = %+v, %v", versions, err)
	}

	// Restore v1 creates v3 with v1's tree, frontmatter and description.
	e.clock.Advance(time.Minute)
	v3, err := e.svc.RestoreSkillVersion(ctx, e.a, "demo", library.RestoreSkillInput{Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if v3.Version != 3 || v3.TreeSHA256 != versions[1].TreeSHA256 {
		t.Errorf("restored = %+v; v1 tree %s", v3, versions[1].TreeSHA256)
	}
	if v3.Message != "Restored from version 1" {
		t.Errorf("message = %q", v3.Message)
	}
	got, _, _ = e.svc.GetSkill(ctx, e.a, "demo")
	if got.CurrentVersion != 3 || got.Description != "Description of demo" {
		t.Errorf("skill after restore = %+v", got)
	}
	if _, err := e.svc.RestoreSkillVersion(ctx, e.a, "demo", library.RestoreSkillInput{Version: 99}); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Errorf("restore unknown version err = %v", err)
	}
	if _, err := e.svc.RestoreSkillVersion(ctx, e.a, "demo", library.RestoreSkillInput{Version: 0}); !apperr.IsKind(err, apperr.KindInvalid) {
		t.Errorf("restore version 0 err = %v", err)
	}

	// Update description emits an event.
	if _, err := e.svc.UpdateSkillDescription(ctx, e.a, "demo", "Edited listing"); err != nil {
		t.Fatal(err)
	}
	got, _, _ = e.svc.GetSkill(ctx, e.a, "demo")
	if got.Description != "Edited listing" {
		t.Errorf("description = %q", got.Description)
	}

	// Archive leaves the list but versions stay; archiving twice is a no-op.
	e.clock.Advance(time.Minute)
	archived, err := e.svc.ArchiveSkill(ctx, e.a, "demo")
	if err != nil || archived.ArchivedAt == nil {
		t.Fatalf("archive = %+v, %v", archived, err)
	}
	eventsAfterArchive := len(e.events(e.ownerA))
	if _, err := e.svc.ArchiveSkill(ctx, e.a, "demo"); err != nil {
		t.Errorf("second archive: %v", err)
	}
	if len(e.events(e.ownerA)) != eventsAfterArchive {
		t.Error("second archive wrote another event")
	}
	list, _ := e.svc.ListSkills(ctx, e.a, false)
	if len(list) != 0 {
		t.Errorf("archived skill in default list: %+v", list)
	}
	list, _ = e.svc.ListSkills(ctx, e.a, true)
	if len(list) != 1 {
		t.Errorf("include archived list = %+v", list)
	}
	if _, _, err := e.svc.GetSkill(ctx, e.a, "demo"); err != nil {
		t.Errorf("archived skill should still be gettable: %v", err)
	}
	if _, err := e.svc.ListSkillVersions(ctx, e.a, "demo"); err != nil {
		t.Errorf("archived versions: %v", err)
	}
	// A new version or restore on an archived skill conflicts.
	_, _, err = e.svc.AddSkillVersion(ctx, e.a, "demo", library.AddSkillVersionInput{Files: filesFor("demo", "x")})
	wantCode(t, err, "skill_archived")
	_, err = e.svc.RestoreSkillVersion(ctx, e.a, "demo", library.RestoreSkillInput{Version: 1})
	wantCode(t, err, "skill_archived")

	want := []string{
		library.EventSkillCreated,
		library.EventSkillVersion,
		library.EventSkillRestored,
		library.EventSkillUpdated,
		library.EventSkillArchived,
	}
	if got := e.eventKinds(e.ownerA); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("events = %v, want %v", got, want)
	}
}

func TestSkillOwnerIsolation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.createSkill(e.a, "alice-skill")

	for name, call := range map[string]func() error{
		"get": func() error { _, _, err := e.svc.GetSkill(ctx, e.b, "alice-skill"); return err },
		"versions": func() error {
			_, err := e.svc.ListSkillVersions(ctx, e.b, "alice-skill")
			return err
		},
		"add version": func() error {
			_, _, err := e.svc.AddSkillVersion(ctx, e.b, "alice-skill", library.AddSkillVersionInput{Files: filesFor("alice-skill", "x")})
			return err
		},
		"restore": func() error {
			_, err := e.svc.RestoreSkillVersion(ctx, e.b, "alice-skill", library.RestoreSkillInput{Version: 1})
			return err
		},
		"patch": func() error {
			_, err := e.svc.UpdateSkillDescription(ctx, e.b, "alice-skill", "hijacked")
			return err
		},
		"archive": func() error { _, err := e.svc.ArchiveSkill(ctx, e.b, "alice-skill"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			wantCode(t, call(), apperr.CodeNotFound)
		})
	}
	if list, _ := e.svc.ListSkills(ctx, e.b, true); len(list) != 0 {
		t.Errorf("B sees A's skills: %+v", list)
	}
	// A's skill is untouched and B's failed writes wrote no events for A.
	got, _, _ := e.svc.GetSkill(ctx, e.a, "alice-skill")
	if got.ArchivedAt != nil || got.Description != "Description of alice-skill" {
		t.Errorf("A's skill changed: %+v", got)
	}
	if len(e.eventKinds(e.ownerA)) != 1 {
		t.Errorf("A's events = %v", e.eventKinds(e.ownerA))
	}
	if len(e.events(e.ownerB)) != 0 {
		t.Errorf("B's events = %v", e.eventKinds(e.ownerB))
	}
}

func TestSkillBaseVersionAndUnarchive(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	skill, _ := e.createSkill(e.a, "demo")
	v2, _, err := e.svc.AddSkillVersion(ctx, e.a, "demo", library.AddSkillVersionInput{
		Message: "second", Files: filesFor("demo", "Second"), BaseVersion: 1,
	})
	if err != nil || v2.Version != 2 {
		t.Fatalf("current base version = %+v, %v", v2, err)
	}
	// A stale base is 409 stale_version and writes no version (and no event).
	eventsBefore := len(e.events(e.ownerA))
	_, _, err = e.svc.AddSkillVersion(ctx, e.a, "demo", library.AddSkillVersionInput{
		Message: "lost", Files: filesFor("demo", "Lost"), BaseVersion: 1,
	})
	wantCode(t, err, "stale_version")
	if versions, _ := e.svc.ListSkillVersions(ctx, e.a, "demo"); len(versions) != 2 {
		t.Errorf("stale push wrote a version: %d versions", len(versions))
	}
	if len(e.events(e.ownerA)) != eventsBefore {
		t.Errorf("stale push wrote events: %v", e.eventKinds(e.ownerA))
	}
	// Base 0 skips the check.
	if v3, _, err := e.svc.AddSkillVersion(ctx, e.a, "demo", library.AddSkillVersionInput{Files: filesFor("demo", "Third")}); err != nil || v3.Version != 3 {
		t.Fatalf("unchecked push = %+v, %v", v3, err)
	}
	// A negative base is invalid before anything is read or written.
	_, _, err = e.svc.AddSkillVersion(ctx, e.a, "demo", library.AddSkillVersionInput{Files: filesFor("demo", "x"), BaseVersion: -1})
	wantKind(t, err, apperr.KindInvalid)

	// A profile includes the skill: the manifest lists it.
	base := e.createProfile(e.a, "base", "Base", "", []string{"opencode"})
	e.setItems(base, []library.ItemInput{{Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeInclude}})
	m, err := e.svc.ResolveManifest(ctx, e.a, "base")
	if err != nil || len(m.Skills) != 1 || m.Skills[0].ID != "demo" || m.Skills[0].Version != 3 {
		t.Fatalf("manifest before archive = %+v, %v", m, err)
	}
	revBefore := e.profileRev("base")

	// Archive drops it from the manifest and bumps the revision; unarchive brings it back with a new revision.
	if _, err := e.svc.ArchiveSkill(ctx, e.a, "demo"); err != nil {
		t.Fatal(err)
	}
	if m, _ := e.svc.ResolveManifest(ctx, e.a, "base"); len(m.Skills) != 0 {
		t.Errorf("manifest after archive = %+v", m.Skills)
	}
	if got := e.profileRev("base"); got != revBefore+1 {
		t.Errorf("archive revision = %d, want %d", got, revBefore+1)
	}
	eventsBefore = len(e.events(e.ownerA))
	restored, err := e.svc.UnarchiveSkill(ctx, e.a, "demo")
	if err != nil || restored.ArchivedAt != nil {
		t.Fatalf("unarchive = %+v, %v", restored, err)
	}
	evs := e.events(e.ownerA)[eventsBefore:]
	if len(evs) != 1 || evs[0].Kind != library.EventSkillUnarchived || evs[0].Data["slug"] != "demo" {
		t.Errorf("unarchive events = %+v", evs)
	}
	if list, _ := e.svc.ListSkills(ctx, e.a, false); len(list) != 1 || list[0].Slug != "demo" {
		t.Errorf("list after unarchive = %+v", list)
	}
	if m, _ := e.svc.ResolveManifest(ctx, e.a, "base"); len(m.Skills) != 1 || m.Skills[0].ID != "demo" {
		t.Errorf("manifest after unarchive = %+v", m.Skills)
	}
	if got := e.profileRev("base"); got != revBefore+2 {
		t.Errorf("unarchive revision = %d, want %d", got, revBefore+2)
	}
	// Unarchiving a skill that isn't archived is a no-op that writes nothing.
	eventsBefore = len(e.events(e.ownerA))
	if again, err := e.svc.UnarchiveSkill(ctx, e.a, "demo"); err != nil || again.ArchivedAt != nil {
		t.Errorf("second unarchive = %+v, %v", again, err)
	}
	if len(e.events(e.ownerA)) != eventsBefore {
		t.Error("second unarchive wrote an event")
	}
	if got := e.profileRev("base"); got != revBefore+2 {
		t.Errorf("second unarchive bumped the revision to %d", got)
	}
	// Unarchive needs a writer and the owner's slug.
	if _, err := e.svc.UnarchiveSkill(ctx, e.b, "demo"); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Errorf("bob unarchive = %v", err)
	}
}

func TestInstructionLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	frag, v1, err := e.svc.CreateInstruction(ctx, e.a, library.CreateInstructionInput{
		Slug:     "house-rules",
		Title:    "House rules",
		Targets:  []string{"agents", "claude-code"},
		Position: 20,
		Body:     []byte("Be kind."),
		Message:  "first",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Targets are canonicalized.
	if strings.Join(frag.Targets, ",") != "claude-code,agents" || frag.Position != 20 || frag.CurrentVersion != 1 {
		t.Errorf("fragment = %+v", frag)
	}
	if v1.Version != 1 || v1.BodySHA256 != content.HashBytes([]byte("Be kind.")) {
		t.Errorf("v1 = %+v", v1)
	}
	if frag.BodySHA256 != content.HashBytes([]byte("Be kind.")) {
		t.Errorf("created fragment's body hash = %s, want the hash of the first body", frag.BodySHA256.Prefixed())
	}
	detail, err := e.svc.GetInstruction(ctx, e.a, "house-rules")
	if err != nil || string(detail.Body) != "Be kind." || detail.Version.ID != v1.ID {
		t.Errorf("detail = %+v, %v", detail, err)
	}
	// The detail and the list both carry the current version's body hash.
	if detail.Instruction.BodySHA256 != content.HashBytes([]byte("Be kind.")) {
		t.Errorf("detail body hash = %s, want the current body's", detail.Instruction.BodySHA256.Prefixed())
	}
	if listed, err := e.svc.ListInstructions(ctx, e.a, false); err != nil || len(listed) != 1 ||
		listed[0].BodySHA256 != content.HashBytes([]byte("Be kind.")) {
		t.Errorf("listed = %+v, %v", listed, err)
	}

	// Validation.
	_, _, err = e.svc.CreateInstruction(ctx, e.a, library.CreateInstructionInput{Slug: "Bad", Title: "x", Body: []byte("x")})
	wantKind(t, err, apperr.KindInvalid)
	_, _, err = e.svc.CreateInstruction(ctx, e.a, library.CreateInstructionInput{Slug: "ok", Title: " ", Body: []byte("x")})
	wantKind(t, err, apperr.KindInvalid)
	_, _, err = e.svc.CreateInstruction(ctx, e.a, library.CreateInstructionInput{Slug: "ok", Title: "x", Targets: []string{"vim"}, Body: []byte("x")})
	wantKind(t, err, apperr.KindInvalid)
	_, _, err = e.svc.CreateInstruction(ctx, e.a, library.CreateInstructionInput{Slug: "house-rules", Title: "x", Body: []byte("x")})
	wantCode(t, err, "slug_taken")

	// A version with the current base_version succeeds; a stale one conflicts.
	before := e.clock.Now()
	e.clock.Advance(time.Minute)
	v2, err := e.svc.AddInstructionVersion(ctx, e.a, "house-rules", library.AddInstructionVersionInput{
		Body: []byte("Be kind, and clear."), Message: "second", BaseVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if v2.Version != 2 {
		t.Errorf("v2 = %+v", v2)
	}
	// Old base conflicts and leaves everything unchanged.
	_, err = e.svc.AddInstructionVersion(ctx, e.a, "house-rules", library.AddInstructionVersionInput{
		Body: []byte("lost edit"), Message: "stale", BaseVersion: 1,
	})
	wantKind(t, err, apperr.KindConflict)
	wantCode(t, err, "stale_version")
	detail, _ = e.svc.GetInstruction(ctx, e.a, "house-rules")
	if string(detail.Body) != "Be kind, and clear." || detail.Version.Version != 2 {
		t.Errorf("stale edit changed the fragment: %+v", detail)
	}
	// The body hash follows the new current version, in the detail and in the list.
	wantV2 := content.HashBytes([]byte("Be kind, and clear."))
	if detail.Instruction.BodySHA256 != wantV2 || detail.Instruction.BodySHA256 == frag.BodySHA256 {
		t.Errorf("detail body hash after v2 = %s, want %s", detail.Instruction.BodySHA256.Prefixed(), wantV2.Prefixed())
	}
	if listed, err := e.svc.ListInstructions(ctx, e.a, false); err != nil || len(listed) != 1 || listed[0].BodySHA256 != wantV2 {
		t.Errorf("listed after v2 = %+v, %v", listed, err)
	}
	// base_version 0 skips the check (for imports).
	v3, err := e.svc.AddInstructionVersion(ctx, e.a, "house-rules", library.AddInstructionVersionInput{Body: []byte("third")})
	if err != nil || v3.Version != 3 {
		t.Errorf("v3 = %+v, %v", v3, err)
	}
	if !e.clock.Now().After(before) {
		t.Fatal("clock didn't advance")
	}

	// Update title, targets and position; title-only doesn't bump profiles (checked elsewhere).
	newTitle := "House rules, revised"
	updated, err := e.svc.UpdateInstruction(ctx, e.a, "house-rules", library.UpdateInstructionInput{Title: &newTitle})
	if err != nil || updated.Title != newTitle || strings.Join(updated.Targets, ",") != "claude-code,agents" {
		t.Errorf("updated = %+v, %v", updated, err)
	}
	all := []string{}
	updated, err = e.svc.UpdateInstruction(ctx, e.a, "house-rules", library.UpdateInstructionInput{Targets: &all})
	if err != nil || updated.Targets != nil {
		t.Errorf("targets cleared = %+v, %v", updated.Targets, err)
	}
	pos := 5
	updated, err = e.svc.UpdateInstruction(ctx, e.a, "house-rules", library.UpdateInstructionInput{Position: &pos})
	if err != nil || updated.Position != 5 {
		t.Errorf("position = %+v, %v", updated, err)
	}
	badTitle := " "
	if _, err := e.svc.UpdateInstruction(ctx, e.a, "house-rules", library.UpdateInstructionInput{Title: &badTitle}); !apperr.IsKind(err, apperr.KindInvalid) {
		t.Errorf("empty title err = %v", err)
	}
	// Unknown fragment.
	if _, err := e.svc.GetInstruction(ctx, e.a, "nope"); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Errorf("unknown fragment err = %v", err)
	}

	// Listing is ordered by position then slug.
	e.createInstruction(e.a, "alpha", 1, nil, "alpha body")
	e.createInstruction(e.a, "zeta", 5, nil, "zeta body")
	list, err := e.svc.ListInstructions(ctx, e.a, false)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, i := range list {
		order = append(order, i.Slug)
	}
	if strings.Join(order, ",") != "alpha,house-rules,zeta" {
		t.Errorf("instruction order = %v", order)
	}

	want := []string{
		library.EventInstructionCreated,
		library.EventInstructionVersion,
		library.EventInstructionVersion,
		library.EventInstructionUpdated,
		library.EventInstructionUpdated,
		library.EventInstructionUpdated,
		library.EventInstructionCreated,
		library.EventInstructionCreated,
	}
	if got := e.eventKinds(e.ownerA); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("events = %v, want %v", got, want)
	}
}

func TestInstructionOwnerIsolation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.createInstruction(e.a, "rules", 0, nil, "A's rules")

	for name, call := range map[string]func() error{
		"get": func() error { _, err := e.svc.GetInstruction(ctx, e.b, "rules"); return err },
		"list": func() error {
			list, err := e.svc.ListInstructions(ctx, e.b, false)
			if err == nil && len(list) != 0 {
				t.Errorf("B sees A's instructions: %+v", list)
			}
			return nil
		},
		"update": func() error {
			title := "hijack"
			_, err := e.svc.UpdateInstruction(ctx, e.b, "rules", library.UpdateInstructionInput{Title: &title})
			return err
		},
		"version": func() error {
			_, err := e.svc.AddInstructionVersion(ctx, e.b, "rules", library.AddInstructionVersionInput{Body: []byte("x"), BaseVersion: 1})
			return err
		},
		"versions": func() error { _, err := e.svc.ListInstructionVersions(ctx, e.b, "rules"); return err },
		"archive":  func() error { _, err := e.svc.ArchiveInstruction(ctx, e.b, "rules"); return err },
		"unarchive": func() error {
			_, err := e.svc.UnarchiveInstruction(ctx, e.b, "rules")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "list" {
				if err := call(); err != nil {
					t.Fatal(err)
				}
				return
			}
			wantCode(t, call(), apperr.CodeNotFound)
		})
	}
	detail, _ := e.svc.GetInstruction(ctx, e.a, "rules")
	if string(detail.Body) != "A's rules" || detail.Instruction.Title != "Title rules" {
		t.Errorf("A's fragment changed: %+v", detail)
	}
	if len(e.eventKinds(e.ownerB)) != 0 {
		t.Errorf("B wrote events: %v", e.eventKinds(e.ownerB))
	}
}

func TestInstructionArchive(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	frag := e.createInstruction(e.a, "rules", 10, nil, "Be kind.\r\n")
	if v, err := e.svc.AddInstructionVersion(ctx, e.a, "rules", library.AddInstructionVersionInput{Body: []byte("Be kind.\r\nv2"), BaseVersion: 1}); err != nil || v.Version != 2 {
		t.Fatalf("v2 = %+v, %v", v, err)
	}

	// The list reports the current body's byte size, and the detail does too.
	list, err := e.svc.ListInstructions(ctx, e.a, false)
	if err != nil || len(list) != 1 || list[0].Size != int64(len("Be kind.\r\nv2")) {
		t.Fatalf("list = %+v, %v", list, err)
	}
	detail, err := e.svc.GetInstruction(ctx, e.a, "rules")
	if err != nil || detail.Instruction.Size != int64(len("Be kind.\r\nv2")) || string(detail.Body) != "Be kind.\r\nv2" {
		t.Fatalf("detail = %+v, %v", detail, err)
	}

	// Versions are newest first.
	versions, err := e.svc.ListInstructionVersions(ctx, e.a, "rules")
	if err != nil || len(versions) != 2 || versions[0].Version != 2 || versions[1].Version != 1 || versions[1].Message != "" {
		t.Fatalf("versions = %+v, %v", versions, err)
	}
	if _, err := e.svc.ListInstructionVersions(ctx, e.a, "nope"); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Errorf("versions of an unknown fragment: %v", err)
	}

	// A profile includes the fragment; its manifest and render list the fragment.
	base := e.createProfile(e.a, "base", "Base", "", []string{"opencode", "codex"})
	e.setItems(base, []library.ItemInput{{Kind: manifest.KindInstructionFragment, RefID: frag.ID, Mode: manifest.ModeInclude}})
	m, err := e.svc.ResolveManifest(ctx, e.a, "base")
	if err != nil || len(m.Instructions["opencode"]) != 1 {
		t.Fatalf("manifest before archive = %+v, %v", m, err)
	}
	revBefore := e.profileRev("base")

	// Archive: it leaves the default list and manifests, and profiles that include it get a new revision.
	eventsBefore := len(e.events(e.ownerA))
	e.clock.Advance(time.Minute)
	archived, err := e.svc.ArchiveInstruction(ctx, e.a, "rules")
	if err != nil || archived.ArchivedAt == nil || !archived.ArchivedAt.Equal(e.clock.Now()) || archived.Size != int64(len("Be kind.\r\nv2")) {
		t.Fatalf("archive = %+v, %v", archived, err)
	}
	if got := e.eventKinds(e.ownerA); len(got) != eventsBefore+1 || got[len(got)-1] != library.EventInstructionArchived {
		t.Errorf("archive events = %v", got)
	}
	lastEvent := e.events(e.ownerA)[len(e.events(e.ownerA))-1]
	if lastEvent.SubjectType != "instruction_fragment" || lastEvent.SubjectID == nil || *lastEvent.SubjectID != frag.ID || lastEvent.Data["slug"] != "rules" {
		t.Errorf("archive event = %+v", lastEvent)
	}
	if list, err := e.svc.ListInstructions(ctx, e.a, false); err != nil || len(list) != 0 {
		t.Errorf("archived fragment in default list: %+v, %v", list, err)
	}
	if list, err := e.svc.ListInstructions(ctx, e.a, true); err != nil || len(list) != 1 || list[0].ArchivedAt == nil {
		t.Errorf("include_archived list = %+v, %v", list, err)
	}
	if got := e.profileRev("base"); got != revBefore+1 {
		t.Errorf("archive revision = %d, want %d", got, revBefore+1)
	}
	m, err = e.svc.ResolveManifest(ctx, e.a, "base")
	if err != nil || len(m.Instructions["opencode"]) != 0 || len(m.Instructions["codex"]) != 0 {
		t.Errorf("manifest after archive = %+v, %v", m, err)
	}
	rendered, err := e.svc.RenderInstructions(ctx, e.a, "base", "opencode")
	if err != nil || strings.Contains(string(rendered.Content), "Be kind.") {
		t.Errorf("render after archive = %q, %v", rendered.Content, err)
	}

	// Archiving twice is a no-op: no event, no revision bump.
	eventsAfterArchive := len(e.events(e.ownerA))
	revAfterArchive := e.profileRev("base")
	again, err := e.svc.ArchiveInstruction(ctx, e.a, "rules")
	if err != nil || again.ArchivedAt == nil || !again.ArchivedAt.Equal(*archived.ArchivedAt) {
		t.Errorf("second archive = %+v, %v", again, err)
	}
	if len(e.events(e.ownerA)) != eventsAfterArchive || e.profileRev("base") != revAfterArchive {
		t.Error("second archive wrote an event or bumped a revision")
	}

	// An archived fragment keeps its versions readable, but a new version or a PATCH is 409 instruction_archived.
	if _, err := e.svc.ListInstructionVersions(ctx, e.a, "rules"); err != nil {
		t.Errorf("versions of an archived fragment: %v", err)
	}
	if _, err := e.svc.GetInstruction(ctx, e.a, "rules"); err != nil {
		t.Errorf("archived fragment should still be gettable: %v", err)
	}
	_, err = e.svc.AddInstructionVersion(ctx, e.a, "rules", library.AddInstructionVersionInput{Body: []byte("nope"), BaseVersion: 2})
	wantCode(t, err, "instruction_archived")
	title := "Renamed"
	_, err = e.svc.UpdateInstruction(ctx, e.a, "rules", library.UpdateInstructionInput{Title: &title})
	wantCode(t, err, "instruction_archived")
	pos := 20
	_, err = e.svc.UpdateInstruction(ctx, e.a, "rules", library.UpdateInstructionInput{Position: &pos})
	wantCode(t, err, "instruction_archived")
	if len(e.events(e.ownerA)) != eventsAfterArchive || e.profileRev("base") != revAfterArchive {
		t.Error("refused writes wrote an event or bumped a revision")
	}

	// Including an archived fragment is invalid for a profile that doesn't already include it; a profile that
	// already includes it can keep it (its items stay saveable), and excluding one is allowed (removes an
	// inherited fragment).
	current := e.getItems(base)
	if _, err := e.svc.ReplaceProfileItems(ctx, e.a, "base", current.Revision, []library.ItemInput{
		{Kind: manifest.KindInstructionFragment, RefID: frag.ID, Mode: manifest.ModeInclude},
	}); err != nil {
		t.Errorf("keeping an archived fragment the profile already includes: %v", err)
	}
	other := e.createProfile(e.a, "other", "Other", "", nil)
	otherItems := e.getItems(other)
	_, err = e.svc.ReplaceProfileItems(ctx, e.a, "other", otherItems.Revision, []library.ItemInput{
		{Kind: manifest.KindInstructionFragment, RefID: frag.ID, Mode: manifest.ModeInclude},
	})
	wantKind(t, err, apperr.KindInvalid)
	child := e.createProfile(e.a, "child", "Child", "base", nil)
	childItems := e.getItems(child)
	if _, err := e.svc.ReplaceProfileItems(ctx, e.a, "child", childItems.Revision, []library.ItemInput{
		{Kind: manifest.KindInstructionFragment, RefID: frag.ID, Mode: manifest.ModeExclude},
	}); err != nil {
		t.Errorf("excluding an archived fragment: %v", err)
	}

	// Unarchive: it comes back into the list, manifest and render, and bumps the revision again.
	e.clock.Advance(time.Minute)
	revBeforeUnarchive := e.profileRev("base")
	restored, err := e.svc.UnarchiveInstruction(ctx, e.a, "rules")
	if err != nil || restored.ArchivedAt != nil {
		t.Fatalf("unarchive = %+v, %v", restored, err)
	}
	if got := e.eventKinds(e.ownerA); got[len(got)-1] != library.EventInstructionUnarchived {
		t.Errorf("unarchive event = %v", got)
	}
	if list, err := e.svc.ListInstructions(ctx, e.a, false); err != nil || len(list) != 1 || list[0].ArchivedAt != nil {
		t.Errorf("list after unarchive = %+v, %v", list, err)
	}
	if got := e.profileRev("base"); got != revBeforeUnarchive+1 {
		t.Errorf("unarchive revision = %d, want %d", got, revBeforeUnarchive+1)
	}
	if m, err := e.svc.ResolveManifest(ctx, e.a, "base"); err != nil || len(m.Instructions["opencode"]) != 1 {
		t.Errorf("manifest after unarchive = %+v, %v", m, err)
	}
	if rendered, err := e.svc.RenderInstructions(ctx, e.a, "base", "opencode"); err != nil || !strings.Contains(string(rendered.Content), "Be kind.") {
		t.Errorf("render after unarchive = %q, %v", rendered.Content, err)
	}
	// Unarchiving one that isn't archived is a no-op.
	eventsAfterUnarchive := len(e.events(e.ownerA))
	revAfterUnarchive := e.profileRev("base")
	if again, err := e.svc.UnarchiveInstruction(ctx, e.a, "rules"); err != nil || again.ArchivedAt != nil {
		t.Errorf("second unarchive = %+v, %v", again, err)
	}
	if len(e.events(e.ownerA)) != eventsAfterUnarchive || e.profileRev("base") != revAfterUnarchive {
		t.Error("second unarchive wrote an event or bumped a revision")
	}

	// Unknown fragment and another owner's fragment.
	if _, err := e.svc.ArchiveInstruction(ctx, e.a, "nope"); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Errorf("archive unknown: %v", err)
	}
	if _, err := e.svc.UnarchiveInstruction(ctx, e.a, "nope"); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Errorf("unarchive unknown: %v", err)
	}
	if _, err := e.svc.ArchiveInstruction(ctx, e.b, "rules"); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Errorf("archive another owner's fragment: %v", err)
	}
	if list, _ := e.svc.ListInstructions(ctx, e.b, true); len(list) != 0 {
		t.Errorf("B sees A's fragments: %+v", list)
	}
}

func TestProfileLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	// Root profile without targets gets all four, in canonical order.
	root := e.createProfile(e.a, "base", "Base", "", nil)
	if strings.Join(root.Targets, ",") != "opencode,claude-code,codex,agents" || root.Revision != 1 || root.ParentSlug != nil {
		t.Errorf("root = %+v", root)
	}
	// Child without targets inherits the parent's targets.
	e.clock.Advance(time.Minute)
	child := e.createProfile(e.a, "child", "Child", "base", nil)
	if child.ParentSlug == nil || *child.ParentSlug != "base" || len(child.Targets) != 4 {
		t.Errorf("child = %+v", child)
	}
	// Explicit targets are validated and canonicalized.
	work := e.createProfile(e.a, "work", "Work", "", []string{"codex", "opencode", "codex"})
	if strings.Join(work.Targets, ",") != "opencode,codex" {
		t.Errorf("work targets = %v", work.Targets)
	}

	// Validation.
	if _, err := e.svc.CreateProfile(ctx, e.a, library.CreateProfileInput{Slug: "Bad", Name: "x"}); !apperr.IsKind(err, apperr.KindInvalid) {
		t.Errorf("bad slug err = %v", err)
	}
	if _, err := e.svc.CreateProfile(ctx, e.a, library.CreateProfileInput{Slug: "ok", Name: " "}); !apperr.IsKind(err, apperr.KindInvalid) {
		t.Errorf("empty name err = %v", err)
	}
	if _, err := e.svc.CreateProfile(ctx, e.a, library.CreateProfileInput{Slug: "ok", Name: "x", Targets: []string{"vim"}}); !apperr.IsKind(err, apperr.KindInvalid) {
		t.Errorf("bad targets err = %v", err)
	}
	if _, err := e.svc.CreateProfile(ctx, e.a, library.CreateProfileInput{Slug: "base", Name: "x"}); !apperr.IsCode(err, "slug_taken") {
		t.Errorf("duplicate slug err = %v", err)
	}
	if _, err := e.svc.CreateProfile(ctx, e.a, library.CreateProfileInput{Slug: "orphan", Name: "x", ParentSlug: "nope"}); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Errorf("unknown parent err = %v", err)
	}
	// One level of inheritance only: a parent can't itself have a parent.
	_, err := e.svc.CreateProfile(ctx, e.a, library.CreateProfileInput{Slug: "grandchild", Name: "x", ParentSlug: "child"})
	wantKind(t, err, apperr.KindInvalid)

	// Update name bumps revision and emits profile.changed.
	e.clock.Advance(time.Minute)
	name := "Child renamed"
	updated, err := e.svc.UpdateProfile(ctx, e.a, "child", library.UpdateProfileInput{Name: &name})
	if err != nil || updated.Name != name || updated.Revision != child.Revision+1 || updated.ParentSlug == nil {
		t.Errorf("updated = %+v, %v", updated, err)
	}
	// No-op update keeps the revision and writes no event.
	eventsBefore := len(e.events(e.ownerA))
	same, err := e.svc.UpdateProfile(ctx, e.a, "child", library.UpdateProfileInput{Name: &name})
	if err != nil || same.Revision != updated.Revision || len(e.events(e.ownerA)) != eventsBefore {
		t.Errorf("no-op update = %+v, %v; events %d -> %d", same, err, eventsBefore, len(e.events(e.ownerA)))
	}
	// Changing targets bumps revision.
	targets := []string{"claude-code"}
	updated, err = e.svc.UpdateProfile(ctx, e.a, "child", library.UpdateProfileInput{Targets: &targets})
	if err != nil || strings.Join(updated.Targets, ",") != "claude-code" || updated.Revision != same.Revision+1 {
		t.Errorf("targets update = %+v, %v", updated, err)
	}
	// Parent changes: self is invalid, setting a parent on a profile with children is invalid, clearing works.
	if _, err := e.svc.UpdateProfile(ctx, e.a, "base", library.UpdateProfileInput{ParentSlug: ptr("base")}); !apperr.IsKind(err, apperr.KindInvalid) {
		t.Errorf("self parent err = %v", err)
	}
	if _, err := e.svc.UpdateProfile(ctx, e.a, "base", library.UpdateProfileInput{ParentSlug: ptr("work")}); !apperr.IsKind(err, apperr.KindInvalid) {
		t.Errorf("parent with children err = %v", err)
	}
	noParent := ""
	updated, err = e.svc.UpdateProfile(ctx, e.a, "child", library.UpdateProfileInput{ParentSlug: &noParent})
	if err != nil || updated.ParentSlug != nil || updated.ParentID != nil {
		t.Errorf("clear parent = %+v, %v", updated, err)
	}
	updated, err = e.svc.UpdateProfile(ctx, e.a, "child", library.UpdateProfileInput{ParentSlug: ptr("base")})
	if err != nil || updated.ParentSlug == nil || *updated.ParentSlug != "base" {
		t.Errorf("set parent = %+v, %v", updated, err)
	}
	// A profile that has a parent can't be a parent itself (child already has parent "base"; add grandchild).
	if _, err := e.svc.CreateProfile(ctx, e.a, library.CreateProfileInput{Slug: "grand", Name: "x", ParentSlug: "child"}); !apperr.IsKind(err, apperr.KindInvalid) {
		t.Errorf("grandchild err = %v", err)
	}

	// Delete: a parent with children conflicts; a leaf deletes with its items and emits profile.deleted.
	if err := e.svc.DeleteProfile(ctx, e.a, "base"); !apperr.IsCode(err, "has_children") {
		t.Errorf("delete parent err = %v", err)
	}
	if err := e.svc.DeleteProfile(ctx, e.a, "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.GetProfile(ctx, e.a, "work"); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Errorf("deleted profile still there: %v", err)
	}

	list, err := e.svc.ListProfiles(ctx, e.a)
	if err != nil {
		t.Fatal(err)
	}
	var slugs []string
	for _, p := range list {
		slugs = append(slugs, p.Slug)
	}
	if strings.Join(slugs, ",") != "base,child" {
		t.Errorf("profile list = %v", slugs)
	}

	want := []string{
		library.EventProfileCreated, library.EventProfileCreated, library.EventProfileCreated,
		library.EventProfileChanged, library.EventProfileChanged, library.EventProfileChanged,
		library.EventProfileChanged, library.EventProfileDeleted,
	}
	if got := e.eventKinds(e.ownerA); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("events = %v\n want %v", got, want)
	}
}

func ptr[T any](v T) *T { return &v }

// Every new account starts with the empty profile "main", created in the same transaction as the account.
func TestCreateAccountProfile(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := uuid.NewV7()
	if _, err := e.st.Pool.Exec(ctx,
		`INSERT INTO users (id, username, email, created_at, updated_at) VALUES ($1, 'carol', 'carol@example.com', $2, $2)`,
		owner, start); err != nil {
		t.Fatalf("create user: %v", err)
	}
	// CreateAccountProfile takes the caller's transaction, so it commits or rolls back with the rest of account creation.
	if err := e.st.InTx(ctx, func(tx store.Tx) error { return e.svc.CreateAccountProfile(ctx, tx, owner) }); err != nil {
		t.Fatal(err)
	}
	carol := actor.Actor{Kind: actor.User, ID: owner, OwnerID: owner}
	p, err := e.svc.GetProfile(ctx, carol, library.MainProfileSlug)
	if err != nil {
		t.Fatal(err)
	}
	if p.Slug != "main" || p.Name != library.MainProfileName || p.Revision != 1 || p.ParentSlug != nil || p.ParentID != nil {
		t.Errorf("profile = %+v", p)
	}
	if strings.Join(p.Targets, ",") != "opencode,claude-code,codex,agents" {
		t.Errorf("targets = %v", p.Targets)
	}
	if items, err := e.svc.GetProfileItems(ctx, carol, library.MainProfileSlug); err != nil || len(items.Items) != 0 || items.Revision != 1 {
		t.Errorf("items = %+v, %v", items, err)
	}
	// One profile.created event, actor system, with the same fields CreateProfile writes plus the reason.
	evs := e.events(owner)
	if len(evs) != 1 {
		t.Fatalf("events = %+v, want one", evs)
	}
	ev := evs[0]
	if ev.Kind != library.EventProfileCreated || ev.ActorType != string(events.ActorSystem) || ev.SubjectType != "profile" ||
		ev.SubjectID == nil || *ev.SubjectID != p.ID {
		t.Errorf("event = %+v", ev)
	}
	want := map[string]any{
		"slug": "main", "name": "Main", "parent": "", "revision": float64(1), "reason": "account_created",
		"targets": []any{"opencode", "claude-code", "codex", "agents"},
	}
	if fmt.Sprint(ev.Data) != fmt.Sprint(want) {
		t.Errorf("event data = %v\n want %v", ev.Data, want)
	}
	// A rolled-back account-creation transaction leaves no profile and no event.
	other := uuid.NewV7()
	if _, err := e.st.Pool.Exec(ctx,
		`INSERT INTO users (id, username, email, created_at, updated_at) VALUES ($1, 'dave', 'dave@example.com', $2, $2)`,
		other, start); err != nil {
		t.Fatalf("create user: %v", err)
	}
	boom := errors.New("account creation failed")
	if err := e.st.InTx(ctx, func(tx store.Tx) error {
		if err := e.svc.CreateAccountProfile(ctx, tx, other); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if _, err := e.svc.GetProfile(ctx, actor.Actor{Kind: actor.User, ID: other, OwnerID: other}, "main"); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Errorf("profile after rollback: %v", err)
	}
	if got := e.eventKinds(other); len(got) != 0 {
		t.Errorf("events after rollback = %v", got)
	}
}

func TestProfileOwnerIsolation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.createProfile(e.a, "alice", "Alice", "", nil)

	for name, call := range map[string]func() error{
		"get": func() error { _, err := e.svc.GetProfile(ctx, e.b, "alice"); return err },
		"list": func() error {
			list, err := e.svc.ListProfiles(ctx, e.b)
			if err == nil && len(list) != 0 {
				t.Errorf("B sees A's profiles: %+v", list)
			}
			return nil
		},
		"update": func() error {
			n := "hijack"
			_, err := e.svc.UpdateProfile(ctx, e.b, "alice", library.UpdateProfileInput{Name: &n})
			return err
		},
		"delete": func() error { return e.svc.DeleteProfile(ctx, e.b, "alice") },
		"items":  func() error { _, err := e.svc.GetProfileItems(ctx, e.b, "alice"); return err },
		"replace items": func() error {
			_, err := e.svc.ReplaceProfileItems(ctx, e.b, "alice", 1, nil)
			return err
		},
		"manifest": func() error { _, err := e.svc.ResolveManifest(ctx, e.b, "alice"); return err },
		"render": func() error {
			_, err := e.svc.RenderInstructions(ctx, e.b, "alice", "opencode")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "list" {
				if err := call(); err != nil {
					t.Fatal(err)
				}
				return
			}
			wantCode(t, call(), apperr.CodeNotFound)
		})
	}
	got, err := e.svc.GetProfile(ctx, e.a, "alice")
	if err != nil || got.Name != "Alice" || got.Revision != p.Revision {
		t.Errorf("A's profile changed: %+v, %v", got, err)
	}
	if len(e.eventKinds(e.ownerB)) != 0 {
		t.Errorf("B wrote events: %v", e.eventKinds(e.ownerB))
	}
	// B can't include A's skill or fragment in B's own profile.
	aliceSkill, _ := e.createSkill(e.a, "alice-skill")
	aliceFrag := e.createInstruction(e.a, "alice-frag", 0, nil, "A's")
	e.createProfile(e.b, "bob", "Bob", "", nil)
	_, err = e.svc.ReplaceProfileItems(ctx, e.b, "bob", 1, []library.ItemInput{
		{Kind: manifest.KindSkill, RefID: aliceSkill.ID, Mode: manifest.ModeInclude},
	})
	if !apperr.IsKind(err, apperr.KindInvalid) {
		t.Errorf("B included A's skill: %v", err)
	}
	_, err = e.svc.ReplaceProfileItems(ctx, e.b, "bob", 1, []library.ItemInput{
		{Kind: manifest.KindInstructionFragment, RefID: aliceFrag.ID, Mode: manifest.ModeInclude},
	})
	if !apperr.IsKind(err, apperr.KindInvalid) {
		t.Errorf("B included A's fragment: %v", err)
	}
}

func TestProfileItemsAndRevisions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	skill, _ := e.createSkill(e.a, "demo")
	frag := e.createInstruction(e.a, "rules", 0, nil, "Rules")
	base := e.createProfile(e.a, "base", "Base", "", nil)
	child := e.createProfile(e.a, "child", "Child", "base", nil)

	// Child excludes the skill inherited from base.
	result, err := e.svc.ReplaceProfileItems(ctx, e.a, "base", base.Revision, []library.ItemInput{
		{Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeInclude},
		{Kind: manifest.KindInstructionFragment, RefID: frag.ID, Mode: manifest.ModeInclude},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Revision != base.Revision+1 || len(result.Items) != 2 {
		t.Errorf("base items = %+v", result)
	}
	// The child's revision increased because its parent's items changed.
	childNow, _ := e.svc.GetProfile(ctx, e.a, "child")
	if childNow.Revision != child.Revision+1 {
		t.Errorf("child revision = %d, want %d", childNow.Revision, child.Revision+1)
	}
	// Stale base_revision conflicts.
	_, err = e.svc.ReplaceProfileItems(ctx, e.a, "base", base.Revision, nil)
	wantKind(t, err, apperr.KindConflict)
	wantCode(t, err, "stale_revision")
	childItems, _ := e.svc.GetProfileItems(ctx, e.a, "child")
	if childItems.Revision != child.Revision+1 || len(childItems.Items) != 0 {
		t.Errorf("child items = %+v", childItems)
	}
	_, err = e.svc.ReplaceProfileItems(ctx, e.a, "child", childItems.Revision, []library.ItemInput{
		{Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeExclude},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Exclusion is in the child's items; ref_slug is filled in.
	childItems, _ = e.svc.GetProfileItems(ctx, e.a, "child")
	if len(childItems.Items) != 1 || childItems.Items[0].Mode != manifest.ModeExclude || childItems.Items[0].RefSlug != "demo" {
		t.Errorf("child items = %+v", childItems)
	}

	// A pinned item resolves to the pinned version; invalid pin conflicts validation.
	baseItems, _ := e.svc.GetProfileItems(ctx, e.a, "base")
	_, err = e.svc.ReplaceProfileItems(ctx, e.a, "base", baseItems.Revision, []library.ItemInput{
		{Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeInclude, Pin: &manifest.Pin{Version: 9}},
	})
	wantKind(t, err, apperr.KindInvalid)

	// Validation of items.
	baseItems, _ = e.svc.GetProfileItems(ctx, e.a, "base")
	invalid := map[string][]library.ItemInput{
		"bad kind":      {{Kind: "secret", RefID: skill.ID, Mode: manifest.ModeInclude}},
		"bad mode":      {{Kind: manifest.KindSkill, RefID: skill.ID, Mode: "maybe"}},
		"bad pin":       {{Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeInclude, Pin: &manifest.Pin{}}},
		"missing ref":   {{Kind: manifest.KindSkill, RefID: uuid.NewV7(), Mode: manifest.ModeInclude}},
		"duplicate ref": {{Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeInclude}, {Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeExclude}},
	}
	for name, items := range invalid {
		t.Run(name, func(t *testing.T) {
			_, err := e.svc.ReplaceProfileItems(ctx, e.a, "base", baseItems.Revision, items)
			wantKind(t, err, apperr.KindInvalid)
		})
	}
	// Nothing changed by the rejected replaces.
	after, _ := e.svc.GetProfileItems(ctx, e.a, "base")
	if after.Revision != baseItems.Revision || len(after.Items) != len(baseItems.Items) {
		t.Errorf("rejected replaces changed items: %+v", after)
	}

	// Replacing with pins works and returns pin and settings.
	_, err = e.svc.ReplaceProfileItems(ctx, e.a, "base", after.Revision, []library.ItemInput{
		{Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeInclude, Pin: &manifest.Pin{Version: 1}, Settings: map[string]any{"editable": true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := e.svc.GetProfileItems(ctx, e.a, "base")
	if len(got.Items) != 1 || got.Items[0].Pin == nil || got.Items[0].Pin.Version != 1 || got.Items[0].Settings["editable"] != true {
		t.Errorf("pinned item = %+v", got.Items)
	}
}

// Archiving a skill or fragment a profile already includes doesn't make the profile unsaveable: a PUT keeping the
// archived item (plus another change) succeeds, while adding a different archived item is still 422 invalid.
func TestProfileItemsKeepArchivedIncludes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	keptSkill, _ := e.createSkill(e.a, "kept-skill")
	otherSkill, _ := e.createSkill(e.a, "other-skill")
	keptFrag := e.createInstruction(e.a, "kept-frag", 0, nil, "Kept")
	otherFrag := e.createInstruction(e.a, "other-frag", 1000, nil, "Other")
	fresh, _ := e.createSkill(e.a, "fresh-skill")
	p := e.createProfile(e.a, "personal", "Personal", "", nil)
	items := e.setItems(p, []library.ItemInput{
		{Kind: manifest.KindSkill, RefID: keptSkill.ID, Mode: manifest.ModeInclude},
		{Kind: manifest.KindInstructionFragment, RefID: keptFrag.ID, Mode: manifest.ModeInclude},
	})
	// Archive both included references.
	if _, err := e.svc.ArchiveSkill(ctx, e.a, "kept-skill"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ArchiveSkill(ctx, e.a, "other-skill"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ArchiveInstruction(ctx, e.a, "kept-frag"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ArchiveInstruction(ctx, e.a, "other-frag"); err != nil {
		t.Fatal(err)
	}
	// Archiving bumped the profile's revision.
	cur := e.getItems(p)
	if cur.Revision == items.Revision {
		t.Fatalf("archiving didn't bump the revision: still %d", cur.Revision)
	}

	// Keeping the archived skill and fragment (plus adding a fresh skill) succeeds.
	kept := []library.ItemInput{
		{Kind: manifest.KindSkill, RefID: keptSkill.ID, Mode: manifest.ModeInclude},
		{Kind: manifest.KindInstructionFragment, RefID: keptFrag.ID, Mode: manifest.ModeInclude},
		{Kind: manifest.KindSkill, RefID: fresh.ID, Mode: manifest.ModeInclude},
	}
	after, err := e.svc.ReplaceProfileItems(ctx, e.a, "personal", cur.Revision, kept)
	if err != nil {
		t.Fatalf("replace keeping archived includes: %v", err)
	}
	if len(after.Items) != 3 {
		t.Errorf("items after replace = %+v", after.Items)
	}
	// The manifest still leaves the archived ones out.
	m, err := e.svc.ResolveManifest(ctx, e.a, "personal")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Skills) != 1 || m.Skills[0].ID != "fresh-skill" || len(m.Instructions["opencode"]) != 0 {
		t.Errorf("manifest = %+v", m)
	}

	// Adding a different archived skill is refused, even when the archived-included ones stay.
	for name, extra := range map[string]library.ItemInput{
		"archived skill":    {Kind: manifest.KindSkill, RefID: otherSkill.ID, Mode: manifest.ModeInclude},
		"archived fragment": {Kind: manifest.KindInstructionFragment, RefID: otherFrag.ID, Mode: manifest.ModeInclude},
	} {
		t.Run(name, func(t *testing.T) {
			cur := e.getItems(p)
			_, err := e.svc.ReplaceProfileItems(ctx, e.a, "personal", cur.Revision, append(append([]library.ItemInput{}, kept...), extra))
			wantKind(t, err, apperr.KindInvalid)
			if err == nil || !strings.Contains(err.Error(), "is archived") {
				t.Errorf("err = %v, want archived", err)
			}
		})
	}
	// A profile that includes an archived item can also drop it.
	cur = e.getItems(p)
	dropped, err := e.svc.ReplaceProfileItems(ctx, e.a, "personal", cur.Revision, []library.ItemInput{
		{Kind: manifest.KindSkill, RefID: fresh.ID, Mode: manifest.ModeInclude},
	})
	if err != nil || len(dropped.Items) != 1 {
		t.Errorf("dropping the archived include: %+v, %v", dropped, err)
	}
}

func TestRevisionBumpsOnLibraryChanges(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	skill, _ := e.createSkill(e.a, "demo")
	frag := e.createInstruction(e.a, "rules", 0, nil, "Rules")

	base := e.createProfile(e.a, "base", "Base", "", nil)
	e.createProfile(e.a, "child", "Child", "base", nil)
	excluded := e.createProfile(e.a, "excluded", "Excluded", "base", nil)
	e.createProfile(e.a, "unrelated", "Unrelated", "", nil)

	// base includes skill and fragment; child inherits; excluded excludes skill; unrelated has nothing.
	b := e.setItems(base, []library.ItemInput{
		{Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeInclude},
		{Kind: manifest.KindInstructionFragment, RefID: frag.ID, Mode: manifest.ModeInclude},
	})
	// Creating the items bumped child and excluded too; capture their revisions now.
	childRev := e.profileRev("child")
	unrelatedRev := e.profileRev("unrelated")
	ci := e.getItems(excluded)
	excludedRev := e.setItems2(excluded, ci.Revision, []library.ItemInput{
		{Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeExclude},
	}).Revision

	// A new skill version bumps base and inherited child, but not the excluding child or unrelated.
	e.clock.Advance(time.Minute)
	if _, _, err := e.svc.AddSkillVersion(ctx, e.a, "demo", library.AddSkillVersionInput{Files: filesFor("demo", "v2")}); err != nil {
		t.Fatal(err)
	}
	if got := e.profileRev("base"); got != b.Revision+1 {
		t.Errorf("base revision = %d, want %d", got, b.Revision+1)
	}
	if got := e.profileRev("child"); got != childRev+1 {
		t.Errorf("child revision = %d, want %d (parent includes skill)", got, childRev+1)
	}
	if got := e.profileRev("excluded"); got != excludedRev {
		t.Errorf("excluding child revision = %d, want unchanged %d", got, excludedRev)
	}
	if got := e.profileRev("unrelated"); got != unrelatedRev {
		t.Errorf("unrelated revision = %d, want unchanged %d", got, unrelatedRev)
	}

	// A new fragment version bumps base and both children (excluded only excludes the skill).
	before := map[string]int64{
		"base":     e.profileRev("base"),
		"child":    e.profileRev("child"),
		"excluded": e.profileRev("excluded"),
	}
	e.clock.Advance(time.Minute)
	if _, err := e.svc.AddInstructionVersion(ctx, e.a, "rules", library.AddInstructionVersionInput{
		Body: []byte("Rules v2"), BaseVersion: 1,
	}); err != nil {
		t.Fatal(err)
	}
	for slug, rev := range before {
		if got := e.profileRev(slug); got != rev+1 {
			t.Errorf("%s revision after fragment version = %d, want %d", slug, got, rev+1)
		}
	}
	// Title-only update does not bump revisions; position does.
	title := "Renamed"
	if _, err := e.svc.UpdateInstruction(ctx, e.a, "rules", library.UpdateInstructionInput{Title: &title}); err != nil {
		t.Fatal(err)
	}
	afterTitle := e.profileRev("base")
	if afterTitle != before["base"]+1 {
		t.Errorf("title-only update bumped revision to %d", afterTitle)
	}
	pos := 3
	if _, err := e.svc.UpdateInstruction(ctx, e.a, "rules", library.UpdateInstructionInput{Position: &pos}); err != nil {
		t.Fatal(err)
	}
	if got := e.profileRev("base"); got != afterTitle+1 {
		t.Errorf("position update revision = %d, want %d", got, afterTitle+1)
	}
	// Archiving the skill bumps base and child, not the excluding child.
	baseRev, childRev2 := e.profileRev("base"), e.profileRev("child")
	exclRev := e.profileRev("excluded")
	if _, err := e.svc.ArchiveSkill(ctx, e.a, "demo"); err != nil {
		t.Fatal(err)
	}
	if e.profileRev("base") != baseRev+1 || e.profileRev("child") != childRev2+1 || e.profileRev("excluded") != exclRev {
		t.Errorf("archive revisions: base %d->%d child %d->%d excluded %d->%d",
			baseRev, e.profileRev("base"), childRev2, e.profileRev("child"), exclRev, e.profileRev("excluded"))
	}
	// A profile that doesn't include the archived skill can't start including it; one that already includes it
	// can keep it.
	baseNow := e.getItems(base)
	if _, err := e.svc.ReplaceProfileItems(ctx, e.a, "base", baseNow.Revision, []library.ItemInput{
		{Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeInclude},
	}); err != nil {
		t.Errorf("keeping an archived skill the profile already includes: %v", err)
	}
	fresh := e.createProfile(e.a, "fresh", "Fresh", "", nil)
	freshNow := e.getItems(fresh)
	_, err := e.svc.ReplaceProfileItems(ctx, e.a, "fresh", freshNow.Revision, []library.ItemInput{
		{Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeInclude},
	})
	wantKind(t, err, apperr.KindInvalid)
}

// setItems reads the current revision and replaces a profile's items.
func (e *env) setItems(p library.Profile, items []library.ItemInput) library.ProfileItems {
	e.t.Helper()
	current, err := e.svc.GetProfileItems(context.Background(), e.a, p.Slug)
	if err != nil {
		e.t.Fatal(err)
	}
	out, err := e.svc.ReplaceProfileItems(context.Background(), e.a, p.Slug, current.Revision, items)
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) setItems2(p library.Profile, baseRevision int64, items []library.ItemInput) library.ProfileItems {
	e.t.Helper()
	out, err := e.svc.ReplaceProfileItems(context.Background(), e.a, p.Slug, baseRevision, items)
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) getItems(p library.Profile) library.ProfileItems {
	e.t.Helper()
	out, err := e.svc.GetProfileItems(context.Background(), e.a, p.Slug)
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) profileRev(slug string) int64 {
	e.t.Helper()
	p, err := e.svc.GetProfile(context.Background(), e.a, slug)
	if err != nil {
		e.t.Fatal(err)
	}
	return p.Revision
}

func TestResolveManifestEndToEnd(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	skill, v1 := e.createSkill(e.a, "demo")
	e.clock.Advance(time.Minute)
	if _, _, err := e.svc.AddSkillVersion(ctx, e.a, "demo", library.AddSkillVersionInput{Files: filesFor("demo", "Second")}); err != nil {
		t.Fatal(err)
	}
	old, _ := e.createSkill(e.a, "old")
	fragBase := e.createInstruction(e.a, "base-rules", 10, nil, "Base")
	fragClaude := e.createInstruction(e.a, "claude-rules", 20, []string{"claude-code"}, "Claude only")

	base := e.createProfile(e.a, "base", "Base", "", nil)
	e.createProfile(e.a, "personal", "Personal", "base", []string{"opencode", "claude-code"})
	e.setItems(base, []library.ItemInput{
		{Kind: manifest.KindSkill, RefID: skill.ID, Mode: manifest.ModeInclude, Pin: &manifest.Pin{Version: 1}},
		{Kind: manifest.KindSkill, RefID: old.ID, Mode: manifest.ModeInclude},
		{Kind: manifest.KindInstructionFragment, RefID: fragBase.ID, Mode: manifest.ModeInclude},
		{Kind: manifest.KindInstructionFragment, RefID: fragClaude.ID, Mode: manifest.ModeInclude},
	})
	// Archiving a skill drops it from the manifest.
	if _, err := e.svc.ArchiveSkill(ctx, e.a, "old"); err != nil {
		t.Fatal(err)
	}
	m, err := e.svc.ResolveManifest(ctx, e.a, "personal")
	if err != nil {
		t.Fatal(err)
	}
	personal, _ := e.svc.GetProfile(ctx, e.a, "personal")
	if m.Revision != personal.Revision || m.Profile != "personal" {
		t.Errorf("manifest head = %+v", m)
	}
	if strings.Join(m.Targets, ",") != "opencode,claude-code" {
		t.Errorf("targets = %v", m.Targets)
	}
	if len(m.Skills) != 1 || m.Skills[0].ID != "demo" || m.Skills[0].Version != 1 || m.Skills[0].Tree != v1.TreeSHA256.Prefixed() {
		t.Errorf("skills = %+v", m.Skills)
	}
	baseHash := content.HashBytes([]byte("Base")).Prefixed()
	claudeHash := content.HashBytes([]byte("Claude only")).Prefixed()
	if got := strings.Join(m.Instructions["opencode"], ","); got != baseHash {
		t.Errorf("opencode instructions = %v, want [%s]", m.Instructions["opencode"], baseHash)
	}
	if got := strings.Join(m.Instructions["claude-code"], ","); got != baseHash+","+claudeHash {
		t.Errorf("claude-code instructions = %v", m.Instructions["claude-code"])
	}
	if m.MCP == nil || len(m.MCP) != 0 || m.Secrets == nil || len(m.Secrets) != 0 {
		t.Errorf("mcp/secrets = %v / %v, want empty arrays", m.MCP, m.Secrets)
	}

	// The manifest blob hashes are fetchable blobs for the owner.
	treeHash, err := content.ParsePrefixed(m.Skills[0].Tree)
	if err != nil {
		t.Fatal(err)
	}
	treeData, err := e.svc.GetBlob(ctx, e.a, treeHash)
	if err != nil {
		t.Fatalf("tree blob: %v", err)
	}
	tree, err := content.ParseTree(treeData)
	if err != nil || len(tree) != 1 {
		t.Errorf("tree = %v, %v", tree, err)
	}
	// Another user can't read those blobs or the manifest.
	if _, err := e.svc.GetBlob(ctx, e.b, treeHash); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Errorf("B read A's tree blob: %v", err)
	}
	if _, err := e.svc.ResolveManifest(ctx, e.b, "personal"); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Errorf("B resolved A's profile: %v", err)
	}
}

func TestRenderInstructions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	fragB := e.createInstruction(e.a, "b-rules", 20, nil, "B body without newline")
	fragA := e.createInstruction(e.a, "a-rules", 10, []string{"claude-code"}, "A body\n")
	e.createInstruction(e.a, "unincluded", 1, nil, "Not in the profile")
	e.createProfile(e.a, "personal", "Personal", "", []string{"opencode", "claude-code"})
	p, _ := e.svc.GetProfile(ctx, e.a, "personal")
	e.setItems(p, []library.ItemInput{
		{Kind: manifest.KindInstructionFragment, RefID: fragB.ID, Mode: manifest.ModeInclude},
		{Kind: manifest.KindInstructionFragment, RefID: fragA.ID, Mode: manifest.ModeInclude},
	})

	rendered, err := e.svc.RenderInstructions(ctx, e.a, "personal", "opencode")
	if err != nil {
		t.Fatal(err)
	}
	profile, _ := e.svc.GetProfile(ctx, e.a, "personal")
	want := fmt.Sprintf("<!-- Managed by quiver (profile: personal, revision %d). Edit it in the Quiver console. -->\n\nB body without newline\n", profile.Revision)
	if string(rendered.Content) != want {
		t.Errorf("rendered opencode:\n%q\nwant:\n%q", rendered.Content, want)
	}
	if rendered.SHA256 != content.HashBytes(rendered.Content) || rendered.Revision != profile.Revision || rendered.Target != "opencode" {
		t.Errorf("rendered meta = %+v", rendered)
	}
	// claude-code gets a-rules (position 10) before b-rules (position 20).
	renderedClaude, err := e.svc.RenderInstructions(ctx, e.a, "personal", "claude-code")
	if err != nil {
		t.Fatal(err)
	}
	wantClaude := fmt.Sprintf("<!-- Managed by quiver (profile: personal, revision %d). Edit it in the Quiver console. -->\n\nA body\n\nB body without newline\n", profile.Revision)
	if string(renderedClaude.Content) != wantClaude {
		t.Errorf("rendered claude-code:\n%q\nwant:\n%q", renderedClaude.Content, wantClaude)
	}
	// A target the profile doesn't enable is invalid; an unknown target too.
	if _, err := e.svc.RenderInstructions(ctx, e.a, "personal", "codex"); !apperr.IsKind(err, apperr.KindInvalid) {
		t.Errorf("disabled target err = %v", err)
	}
	if _, err := e.svc.RenderInstructions(ctx, e.a, "personal", "vim"); !apperr.IsKind(err, apperr.KindInvalid) {
		t.Errorf("unknown target err = %v", err)
	}
	// A profile with no fragments renders the header only.
	e.createProfile(e.a, "empty", "Empty", "", []string{"opencode"})
	empty, err := e.svc.RenderInstructions(ctx, e.a, "empty", "opencode")
	if err != nil {
		t.Fatal(err)
	}
	if string(empty.Content) != "<!-- Managed by quiver (profile: empty, revision 1). Edit it in the Quiver console. -->\n" {
		t.Errorf("empty render = %q", empty.Content)
	}
	// Editing a fragment changes the rendered content's hash.
	if _, err := e.svc.AddInstructionVersion(ctx, e.a, "b-rules", library.AddInstructionVersionInput{Body: []byte("B body v2"), BaseVersion: 1}); err != nil {
		t.Fatal(err)
	}
	rendered2, err := e.svc.RenderInstructions(ctx, e.a, "personal", "opencode")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rendered2.Content), "B body v2") || rendered2.SHA256 == rendered.SHA256 {
		t.Errorf("render after edit = %q", rendered2.Content)
	}
}
