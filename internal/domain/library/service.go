// Package library is the domain layer of the library: content-addressed blobs, skills with versions,
// instruction fragments and profiles, plus manifest resolution for a profile
// (docs/03-data-model.md#content, #skills, #instructions, #profiles).
//
// Every method takes the caller's actor.Actor and checks what that kind of actor may do (docs/04-api.md#authentication):
// users (and the system) may read and change their library; personal access tokens need the library:read or
// library:write scope; machine tokens may never change the library and may only read their own manifest and the
// blobs it reaches (machines.go). Queries only touch rows whose owner_id is actor.OwnerID, and the database
// enforces the same with composite foreign keys. Every change appends an event in the same transaction
// (docs/02-architecture.md#events). Blobs belong to one owner too: they are deduplicated per owner and count
// against that owner's storage quota.
package library

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zeyrie/gokit/clock"
	"github.com/zeyrie/gokit/ids"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/content"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// Event kinds written by this package.
const (
	EventSkillCreated          = "skill.created"
	EventSkillUpdated          = "skill.updated"
	EventSkillArchived         = "skill.archived"
	EventSkillUnarchived       = "skill.unarchived"
	EventSkillVersion          = "skill.version_created"
	EventSkillRestored         = "skill.restored"
	EventInstructionCreated    = "instruction.created"
	EventInstructionUpdated    = "instruction.updated"
	EventInstructionVersion    = "instruction.version_created"
	EventInstructionArchived   = "instruction.archived"
	EventInstructionUnarchived = "instruction.unarchived"
	EventProfileCreated        = "profile.created"
	EventProfileChanged        = "profile.changed"
	EventProfileDeleted        = "profile.deleted"
)

// Values for skill_versions.created_from.
const (
	FromConsole    = "console"
	FromCLIPush    = "cli-push"
	FromImport     = "import"
	FromSourceSync = "source-sync"
)

var slugPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Service is the library's domain service.
type Service struct {
	store  *store.Store
	events *events.Recorder
	ids    ids.Source
	clock  clock.Clock
	quota  int64 // blob bytes per owner; 0 means DefaultBlobQuota
	reach  reachCache
}

// Option changes a Service at construction.
type Option func(*Service)

// WithBlobQuota overrides the per-user blob storage quota (bytes). Intended for tests and for configuration
// later.
func WithBlobQuota(bytes int64) Option {
	return func(s *Service) { s.quota = bytes }
}

// New returns a Service. Recorder, idSource and clock are required.
func New(st *store.Store, recorder *events.Recorder, idSource ids.Source, c clock.Clock, opts ...Option) *Service {
	s := &Service{store: st, events: recorder, ids: idSource, clock: c}
	for _, o := range opts {
		o(s)
	}
	return s
}

// PAT scopes for the library (docs/04-api.md#authentication). library:write implies library:read.
const (
	ScopeLibraryRead  = "library:read"
	ScopeLibraryWrite = "library:write"
	// ScopeLibraryImport is a machine grant's scope (`quiver import`, docs/04-api.md#machine-grants): every read,
	// and only adding to the library (blobs, new skills and skill versions, new instruction fragments), creating
	// the grant's one profile and replacing that profile's items. Nothing that changes or removes what exists.
	ScopeLibraryImport = "library:import"
)

func requireActor(a actor.Actor) error {
	if a.IsZero() || a.OwnerID == (uuid.UUID{}) {
		return apperr.Unauthorized("sign in first")
	}
	return nil
}

func hasScope(a actor.Actor, scope string) bool {
	return slices.Contains(a.Scopes, scope)
}

// requireReader allows actors that may read the library: users, the system, and tokens with library:read or
// library:write. Machines are refused: they read only their own manifest and the blobs it reaches (see
// authorizeBlob).
func requireReader(a actor.Actor) error {
	if err := requireActor(a); err != nil {
		return err
	}
	switch a.Kind {
	case actor.User, actor.System:
		return nil
	case actor.Token:
		if hasScope(a, ScopeLibraryRead) || hasScope(a, ScopeLibraryWrite) || hasScope(a, ScopeLibraryImport) {
			return nil
		}
		return apperr.Forbidden("", "this token needs the library:read scope")
	case actor.Machine:
		return apperr.Forbidden("", "machine tokens can't read the library; they get their manifest instead")
	default:
		return apperr.Unauthorized("sign in first")
	}
}

// requireWriter allows actors that may change the library and profiles: users, the system, and tokens with
// library:write. Machine tokens never may (docs/04-api.md#authentication).
func requireWriter(a actor.Actor) error {
	if err := requireActor(a); err != nil {
		return err
	}
	switch a.Kind {
	case actor.User, actor.System:
		return nil
	case actor.Token:
		if hasScope(a, ScopeLibraryWrite) {
			return nil
		}
		return apperr.Forbidden("", "this token needs the library:write scope")
	case actor.Machine:
		return apperr.Forbidden("", "machine tokens can't change the library or profiles")
	default:
		return apperr.Unauthorized("sign in first")
	}
}

// isImportToken reports whether a is a machine grant's token (scope library:import without library:write).
func isImportToken(a actor.Actor) bool {
	return a.Kind == actor.Token && hasScope(a, ScopeLibraryImport) && !hasScope(a, ScopeLibraryWrite)
}

// grantMade reports whether a profile was created by a grant of the machine behind import token a.
func grantMade(a actor.Actor, createdBy *uuid.UUID) bool {
	return createdBy != nil && a.GrantMachine != (uuid.UUID{}) && *createdBy == a.GrantMachine
}

// requireAdder allows the writers of requireWriter, and import grants: the changes that only add to the library
// (a blob, a new skill or skill version, a new instruction fragment).
func requireAdder(a actor.Actor) error {
	if isImportToken(a) {
		return requireActor(a)
	}
	return requireWriter(a)
}

// requireProfileWriter allows the writers of requireWriter on any profile, and an import grant only on the
// profile it names (creating it and replacing its items).
func requireProfileWriter(a actor.Actor, slug string) error {
	if isImportToken(a) {
		if err := requireActor(a); err != nil {
			return err
		}
		if a.GrantProfile == "" || slug != a.GrantProfile {
			return apperr.Forbidden("", fmt.Sprintf("this import token may only create and fill the profile %q", a.GrantProfile))
		}
		return nil
	}
	return requireWriter(a)
}

// authorizeBlob allows readers to fetch any of their owner's blobs, and machines only the blobs reachable from
// their current manifest (checkMachineReach). Both see the same not-found error for anything they may not have.
func (s *Service) authorizeBlob(ctx context.Context, a actor.Actor, h content.Hash) error {
	if err := requireActor(a); err != nil {
		return err
	}
	if a.Kind == actor.Machine {
		return s.checkMachineReach(ctx, a, h)
	}
	return requireReader(a)
}

// inTx runs fn in a transaction. A deadlock or serialization failure (which the lock ordering in this package
// should prevent) is answered with 409 conflict_retry instead of a 500, so clients know to retry.
func (s *Service) inTx(ctx context.Context, fn func(tx store.Tx) error) error {
	return retryable(s.store.InTx(ctx, fn))
}

func inTxValue[T any](ctx context.Context, s *Service, fn func(tx store.Tx) (T, error)) (T, error) {
	v, err := store.InTxValue(ctx, s.store, fn)
	return v, retryable(err)
}

// inReadTx runs fn in one REPEATABLE READ, READ ONLY transaction, so everything it reads is one snapshot.
func inReadTx[T any](ctx context.Context, s *Service, fn func(q *db.Queries) (T, error)) (T, error) {
	var value T
	err := s.store.InReadTx(ctx, func(q *db.Queries) error {
		var err error
		value, err = fn(q)
		return err
	})
	if err != nil {
		var zero T
		return zero, retryable(err)
	}
	return value, nil
}

func retryable(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "40P01" || pgErr.Code == "40001") {
		return &apperr.Error{
			Kind:    apperr.KindConflict,
			Code:    "conflict_retry",
			Message: "another change got in the way; try again",
			Err:     err,
		}
	}
	return err
}

func eventActor(a actor.Actor) (events.Actor, error) {
	switch a.Kind {
	case actor.User:
		return events.Actor{Type: events.ActorUser, ID: a.ID}, nil
	case actor.Machine:
		return events.Actor{Type: events.ActorMachine, ID: a.ID}, nil
	case actor.Token:
		return events.Actor{Type: events.ActorToken, ID: a.ID}, nil
	case actor.System:
		return events.System, nil
	default:
		return events.Actor{}, apperr.Unauthorized("sign in first")
	}
}

// emit appends one event to tx. Every mutation calls it before returning.
func (s *Service) emit(ctx context.Context, tx store.Tx, a actor.Actor, kind, subjectType string, subjectID uuid.UUID, data any) error {
	ea, err := eventActor(a)
	if err != nil {
		return err
	}
	if _, err := s.events.Append(ctx, tx, events.Event{
		OwnerID:     a.OwnerID,
		Actor:       ea,
		Kind:        kind,
		SubjectType: subjectType,
		SubjectID:   subjectID,
		Data:        data,
	}); err != nil {
		return apperr.Internal(err)
	}
	return nil
}

// authorID is the user who authored a version, or nil when the actor isn't a user (machine, token, system)
// because author_id references users.
func authorID(a actor.Actor) *uuid.UUID {
	if a.Kind == actor.User && a.ID != (uuid.UUID{}) {
		id := a.ID
		return &id
	}
	return nil
}

func validateSlug(field, slug string) error {
	if len(slug) == 0 || len(slug) > 64 || !slugPattern.MatchString(slug) {
		return apperr.Invalid(field, "must be lowercase letters, digits and single hyphens (a-z0-9-), at most 64 characters, e.g. swiftui-specialist")
	}
	return nil
}

func validateCreatedFrom(from string) (string, error) {
	if from == "" {
		return FromConsole, nil
	}
	switch from {
	case FromConsole, FromCLIPush, FromImport, FromSourceSync:
		return from, nil
	default:
		return "", apperr.Invalid("created_from", fmt.Sprintf("unknown created_from %q", from))
	}
}

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// Positions of instruction fragments are limited so they fit the database's integer column.
const (
	MinPosition = -1_000_000
	MaxPosition = 1_000_000
)

func validatePosition(p int) error {
	if p < MinPosition || p > MaxPosition {
		return apperr.Invalid("position", fmt.Sprintf("position must be between %d and %d", MinPosition, MaxPosition))
	}
	return nil
}

// int32Of converts a value the caller has already bounded (file sizes up to content.MaxFileSize, versions and
// positions checked against their limits) to int32.
func int32Of(n int) int32 { return int32(n) } //nolint:gosec // callers bound n well inside int32

// blobStore writes blobs for one owner inside a transaction and enforces the owner's storage quota. It holds
// the owner's write lock and the usage so far, counting only bytes that aren't stored yet (deduplicated within
// the owner).
type blobStore struct {
	ctx     context.Context
	q       *db.Queries
	ownerID uuid.UUID
	now     time.Time
	quota   int64
	usage   int64
}

// newBlobStore locks the owner and reads its current blob usage. Call it before storing any blob in tx.
func (s *Service) newBlobStore(ctx context.Context, tx store.Tx, ownerID uuid.UUID, now time.Time) (*blobStore, error) {
	q := tx.Queries()
	if err := lockOwnerBlobs(ctx, q, ownerID); err != nil {
		return nil, err
	}
	usage, err := q.BlobUsage(ctx, ownerID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	return &blobStore{ctx: ctx, q: q, ownerID: ownerID, now: now, quota: s.blobQuota(), usage: usage}, nil
}

// put stores data under its hash unless the owner already has it, charging the quota only for new content.
func (b *blobStore) put(h content.Hash, data []byte) error {
	if _, err := b.q.GetBlobMeta(b.ctx, db.GetBlobMetaParams{OwnerID: b.ownerID, Sha256: h.Bytes()}); err == nil {
		return nil
	} else if !noRows(err) {
		return apperr.Internal(err)
	}
	if err := checkQuota(b.quota, b.usage, int64(len(data))); err != nil {
		return err
	}
	if err := insertBlob(b.ctx, b.q, b.ownerID, h, data, b.now); err != nil {
		return err
	}
	b.usage += int64(len(data))
	return nil
}

// insertBlob stores data under h for owner, without a quota check (the caller checked it).
func insertBlob(ctx context.Context, q *db.Queries, ownerID uuid.UUID, h content.Hash, data []byte, now time.Time) error {
	if err := q.InsertBlob(ctx, db.InsertBlobParams{
		OwnerID:   ownerID,
		Sha256:    h.Bytes(),
		Size:      int32Of(len(data)),
		Data:      data,
		CreatedAt: now,
	}); err != nil {
		return apperr.Internal(fmt.Errorf("store blob %s: %w", h, err))
	}
	return nil
}

// storeContent stores the files and the tree of a skill as blobs and returns the tree, its hash and the raw
// SKILL.md bytes. It validates the files first (limits, safety, SKILL.md present) and checks the owner's quota.
func (s *Service) storeContent(ctx context.Context, tx store.Tx, ownerID uuid.UUID, files []content.File, now time.Time) (content.Tree, content.Hash, []byte, error) {
	tree, err := content.BuildTree(files)
	if err != nil {
		return nil, content.Hash{}, nil, err
	}
	blobs, err := s.newBlobStore(ctx, tx, ownerID, now)
	if err != nil {
		return nil, content.Hash{}, nil, err
	}
	seen := make(map[content.Hash]struct{}, len(files))
	for _, f := range files {
		h := content.HashBytes(f.Data)
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		if err := blobs.put(h, f.Data); err != nil {
			return nil, content.Hash{}, nil, err
		}
	}
	canonical, err := tree.CanonicalJSON()
	if err != nil {
		return nil, content.Hash{}, nil, err
	}
	treeHash := content.HashBytes(canonical)
	if err := blobs.put(treeHash, canonical); err != nil {
		return nil, content.Hash{}, nil, err
	}
	skillMD, ok := content.SkillMD(files)
	if !ok {
		return nil, content.Hash{}, nil, apperr.Invalid("files", "a skill must contain SKILL.md at its root")
	}
	return tree, treeHash, skillMD, nil
}

// putInstructionBody stores an instruction fragment body as a blob for owner, enforcing the quota.
func (s *Service) putInstructionBody(ctx context.Context, tx store.Tx, ownerID uuid.UUID, body []byte, now time.Time) (content.Hash, error) {
	blobs, err := s.newBlobStore(ctx, tx, ownerID, now)
	if err != nil {
		return content.Hash{}, err
	}
	hash := content.HashBytes(body)
	if err := blobs.put(hash, body); err != nil {
		return content.Hash{}, err
	}
	return hash, nil
}

// filesFromInput resolves either explicit files or a tar.gz archive into files.
func filesFromInput(files []content.File, tarGz []byte) ([]content.File, error) {
	if len(tarGz) > 0 && len(files) > 0 {
		return nil, apperr.Invalid("files", "send either files or a tar.gz archive, not both")
	}
	if len(tarGz) > 0 {
		imported, err := content.ImportTarGz(bytesReader(tarGz))
		if err != nil {
			return nil, err
		}
		return imported, nil
	}
	return files, nil
}
