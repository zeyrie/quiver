package library

import (
	"context"
	"fmt"
	"sync"
	"uuid"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/content"
	"github.com/zeyrie/quiver/internal/manifest"
	"github.com/zeyrie/quiver/internal/store/db"
)

// A machine reads its own manifest and only the blobs reachable from it (docs/04-api.md#authentication): the tree
// of every skill in the manifest, every file those trees list, and every instruction body. Everything else,
// including blobs its owner has but the manifest doesn't reach, is not found, exactly like another user's blob.

func requireMachineActor(a actor.Actor) error {
	if err := requireActor(a); err != nil {
		return err
	}
	if a.Kind != actor.Machine || a.ID == (uuid.UUID{}) {
		return apperr.Forbidden("", "only an enrolled machine has a manifest of its own")
	}
	return nil
}

// machineProfileQ returns the profile an active machine is on.
func machineProfileQ(ctx context.Context, q *db.Queries, a actor.Actor) (db.Profile, error) {
	p, err := q.GetActiveMachineProfile(ctx, db.GetActiveMachineProfileParams{OwnerID: a.OwnerID, ID: a.ID})
	if err != nil {
		if noRows(err) {
			// Revoked meanwhile (the guard checked it a moment ago), or the row is gone.
			return db.Profile{}, &apperr.Error{Kind: apperr.KindUnauthorized, Code: "machine_revoked",
				Message: "this machine's token is revoked or unknown; enroll the machine again"}
		}
		return db.Profile{}, apperr.Internal(err)
	}
	return p, nil
}

// MachineManifestRevision returns the revision of the calling machine's profile, which is its manifest's ETag. It
// is cheap: conditional requests check it before resolving anything.
func (s *Service) MachineManifestRevision(ctx context.Context, a actor.Actor) (int64, error) {
	if err := requireMachineActor(a); err != nil {
		return 0, err
	}
	p, err := machineProfileQ(ctx, s.store.Q, a)
	if err != nil {
		return 0, err
	}
	return p.Revision, nil
}

// MachineManifest resolves the calling machine's profile into its manifest, in one consistent snapshot.
func (s *Service) MachineManifest(ctx context.Context, a actor.Actor) (manifest.Manifest, error) {
	if err := requireMachineActor(a); err != nil {
		return manifest.Manifest{}, err
	}
	return inReadTx(ctx, s, func(q *db.Queries) (manifest.Manifest, error) {
		p, err := machineProfileQ(ctx, q, a)
		if err != nil {
			return manifest.Manifest{}, err
		}
		return resolveProfileQ(ctx, q, a.OwnerID, p)
	})
}

// checkMachineReach returns nil when h is reachable from the calling machine's current manifest, and the same
// not-found error as a missing blob otherwise.
func (s *Service) checkMachineReach(ctx context.Context, a actor.Actor, h content.Hash) error {
	reachable, err := inReadTx(ctx, s, func(q *db.Queries) (bool, error) {
		p, err := machineProfileQ(ctx, q, a)
		if err != nil {
			return false, err
		}
		if set, ok := s.reach.get(a.ID, p.ID, p.Revision); ok {
			_, found := set[h]
			return found, nil
		}
		m, err := resolveProfileQ(ctx, q, a.OwnerID, p)
		if err != nil {
			return false, err
		}
		set, err := reachableBlobsQ(ctx, q, a.OwnerID, m)
		if err != nil {
			return false, err
		}
		// The manifest's revision is the snapshot's; the profile row was read in the same snapshot.
		s.reach.put(a.ID, p.ID, m.Revision, set)
		_, found := set[h]
		return found, nil
	})
	if err != nil {
		return err
	}
	if !reachable {
		return apperr.NotFound("no such blob")
	}
	return nil
}

// reachableBlobsQ lists every blob a manifest reaches: skill trees and their files, and instruction bodies.
func reachableBlobsQ(ctx context.Context, q *db.Queries, ownerID uuid.UUID, m manifest.Manifest) (map[content.Hash]struct{}, error) {
	set := map[content.Hash]struct{}{}
	for _, sk := range m.Skills {
		treeHash, err := content.ParsePrefixed(sk.Tree)
		if err != nil {
			return nil, apperr.Internal(fmt.Errorf("skill %s: %w", sk.ID, err))
		}
		set[treeHash] = struct{}{}
		blob, err := q.GetBlob(ctx, db.GetBlobParams{OwnerID: ownerID, Sha256: treeHash.Bytes()})
		if err != nil {
			return nil, apperr.Internal(fmt.Errorf("read tree of skill %s: %w", sk.ID, err))
		}
		tree, err := content.ParseTree(blob.Data)
		if err != nil {
			return nil, apperr.Internal(fmt.Errorf("parse tree of skill %s: %w", sk.ID, err))
		}
		files, err := tree.BlobHashes()
		if err != nil {
			return nil, apperr.Internal(fmt.Errorf("tree of skill %s: %w", sk.ID, err))
		}
		for _, f := range files {
			set[f] = struct{}{}
		}
	}
	for _, bodies := range m.Instructions {
		for _, prefixed := range bodies {
			h, err := content.ParsePrefixed(prefixed)
			if err != nil {
				return nil, apperr.Internal(err)
			}
			set[h] = struct{}{}
		}
	}
	return set, nil
}

// reachCache remembers, per machine, the blobs its manifest reaches at one profile revision. The revision
// increases whenever anything resolved into the profile changes (docs/04-api.md#profiles), and trees are
// immutable, so an entry for the same profile and revision is exact. It saves resolving the manifest for every
// blob of a sync.
type reachCache struct {
	mu      sync.Mutex
	entries map[uuid.UUID]reachEntry
}

type reachEntry struct {
	profileID uuid.UUID
	revision  int64
	blobs     map[content.Hash]struct{}
}

// maxReachEntries bounds the cache; when full, an arbitrary entry makes room.
const maxReachEntries = 256

func (c *reachCache) get(machineID, profileID uuid.UUID, revision int64) (map[content.Hash]struct{}, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[machineID]
	if !ok || e.profileID != profileID || e.revision != revision {
		return nil, false
	}
	return e.blobs, true
}

func (c *reachCache) put(machineID, profileID uuid.UUID, revision int64, blobs map[content.Hash]struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[uuid.UUID]reachEntry{}
	}
	if _, ok := c.entries[machineID]; !ok && len(c.entries) >= maxReachEntries {
		for k := range c.entries {
			delete(c.entries, k)
			break
		}
	}
	c.entries[machineID] = reachEntry{profileID: profileID, revision: revision, blobs: blobs}
}
