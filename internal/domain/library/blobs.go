package library

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"uuid"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/content"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }

// DefaultBlobQuota is how many blob bytes one user may store in total (1 GiB). Configuration arrives later;
// tests lower it with WithBlobQuota.
const DefaultBlobQuota int64 = 1 << 30

// Blob is the metadata of a stored blob.
type Blob struct {
	Hash content.Hash
	Size int
}

// MissingBlobs returns the hashes among hashes that the actor's owner doesn't have, in the order they were
// given and without duplicates. A blob that exists only for another user counts as missing. Pushes call it
// first to learn what to upload, so it needs a writer.
func (s *Service) MissingBlobs(ctx context.Context, a actor.Actor, hashes []content.Hash) ([]content.Hash, error) {
	if err := requireWriter(a); err != nil {
		return nil, err
	}
	missing := make([]content.Hash, 0, len(hashes))
	if len(hashes) == 0 {
		return missing, nil
	}
	raw := make([][]byte, 0, len(hashes))
	for _, h := range hashes {
		raw = append(raw, h.Bytes())
	}
	existing, err := s.store.Q.ExistingBlobs(ctx, db.ExistingBlobsParams{OwnerID: a.OwnerID, Hashes: raw})
	if err != nil {
		return nil, apperr.Internal(err)
	}
	have := make(map[content.Hash]struct{}, len(existing))
	for _, b := range existing {
		h, err := content.HashFromBytes(b)
		if err != nil {
			return nil, apperr.Internal(err)
		}
		have[h] = struct{}{}
	}
	seen := make(map[content.Hash]struct{}, len(hashes))
	for _, h := range hashes {
		if _, ok := have[h]; ok {
			continue
		}
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		missing = append(missing, h)
	}
	return missing, nil
}

// PutBlob stores one blob for the actor's owner after checking that its bytes hash to h. Storing bytes the
// owner already has is a no-op and doesn't count against the quota again. A blob that would take the owner
// past the quota is refused with apperr.TooLarge and code "quota_exceeded" (HTTP 413).
//
// PutBlob writes no event: a blob on its own changes nothing a user or machine sees. The event comes with the
// skill or instruction version that references it.
func (s *Service) PutBlob(ctx context.Context, a actor.Actor, h content.Hash, data []byte) error {
	if err := requireWriter(a); err != nil {
		return err
	}
	if content.HashBytes(data) != h {
		return &apperr.Error{
			Kind:    apperr.KindInvalid,
			Code:    "hash_mismatch",
			Field:   "sha256",
			Message: "the uploaded bytes don't hash to the sha256 in the path",
		}
	}
	if len(data) > content.MaxFileSize {
		return &apperr.Error{
			Kind:    apperr.KindInvalid,
			Code:    content.CodeFileTooLarge,
			Field:   "data",
			Message: "a blob may be at most 5 MB",
		}
	}
	now := s.clock.Now()
	return s.inTx(ctx, func(tx store.Tx) error {
		blobs, err := s.newBlobStore(ctx, tx, a.OwnerID, now)
		if err != nil {
			return err
		}
		return blobs.put(h, data)
	})
}

// GetBlob returns a blob's bytes for the actor's owner. A hash that doesn't exist, or exists only for another
// user, is apperr.NotFound: there is no way to tell the two apart. Machines may fetch only blobs reachable from
// their manifest (see authorizeBlob); anything else is the same apperr.NotFound.
func (s *Service) GetBlob(ctx context.Context, a actor.Actor, h content.Hash) ([]byte, error) {
	if err := s.authorizeBlob(ctx, a, h); err != nil {
		return nil, err
	}
	blob, err := s.store.Q.GetBlob(ctx, db.GetBlobParams{OwnerID: a.OwnerID, Sha256: h.Bytes()})
	if err != nil {
		if noRows(err) {
			return nil, apperr.NotFound("no such blob")
		}
		return nil, apperr.Internal(err)
	}
	return blob.Data, nil
}

// HasBlob returns nil when the actor's owner has the blob, and apperr.NotFound otherwise (also when only another
// user has it). It reads no data, for conditional requests.
func (s *Service) HasBlob(ctx context.Context, a actor.Actor, h content.Hash) error {
	if err := s.authorizeBlob(ctx, a, h); err != nil {
		return err
	}
	if _, err := s.store.Q.GetBlobMeta(ctx, db.GetBlobMetaParams{OwnerID: a.OwnerID, Sha256: h.Bytes()}); err != nil {
		if noRows(err) {
			return apperr.NotFound("no such blob")
		}
		return apperr.Internal(err)
	}
	return nil
}

// BlobUsage returns the total bytes of blobs the actor's owner stores.
func (s *Service) BlobUsage(ctx context.Context, a actor.Actor) (int64, error) {
	if err := requireReader(a); err != nil {
		return 0, err
	}
	usage, err := s.store.Q.BlobUsage(ctx, a.OwnerID)
	if err != nil {
		return 0, apperr.Internal(err)
	}
	return usage, nil
}

func (s *Service) blobQuota() int64 {
	if s.quota > 0 {
		return s.quota
	}
	return DefaultBlobQuota
}

func checkQuota(quota, usage, add int64) error {
	if usage+add > quota {
		return apperr.TooLarge("quota_exceeded",
			fmt.Sprintf("storing these bytes would take the account past its storage quota of %d bytes", quota))
	}
	return nil
}

// blobLockKeySpace is the first key of the advisory lock that serializes one owner's blob writes ("QVBL").
// Other advisory locks must use a different first key.
const blobLockKeySpace int32 = 0x5156424c

// lockOwnerBlobs serializes blob writes for one owner until tx ends, without touching the users row.
func lockOwnerBlobs(ctx context.Context, q *db.Queries, ownerID uuid.UUID) error {
	if err := q.LockOwnerBlobs(ctx, db.LockOwnerBlobsParams{KeySpace: blobLockKeySpace, OwnerID: ownerID}); err != nil {
		return apperr.Internal(err)
	}
	return nil
}
