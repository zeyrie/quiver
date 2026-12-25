-- Blobs belong to one user: every query filters by owner_id.
-- name: GetBlob :one
SELECT owner_id, sha256, size, data, created_at
FROM blobs
WHERE owner_id = @owner_id AND sha256 = @sha256;

-- name: GetBlobMeta :one
SELECT owner_id, sha256, size, created_at
FROM blobs
WHERE owner_id = @owner_id AND sha256 = @sha256;

-- name: InsertBlob :exec
INSERT INTO blobs (owner_id, sha256, size, data, created_at)
VALUES (@owner_id, @sha256, @size, @data, @created_at)
ON CONFLICT (owner_id, sha256) DO NOTHING;

-- name: ExistingBlobs :many
SELECT sha256
FROM blobs
WHERE owner_id = @owner_id AND sha256 = ANY(sqlc.arg(hashes)::bytea[]);

-- name: BlobUsage :one
SELECT COALESCE(SUM(size), 0)::bigint AS bytes
FROM blobs
WHERE owner_id = @owner_id;

-- name: LockOwnerBlobs :exec
-- Serializes blob writes for one user until the transaction ends, so quota checks and inserts see a consistent
-- total. A transaction-scoped advisory lock in its own key space (the first key) keeps this off the users row,
-- which sign-in updates. Two owners whose IDs hash alike only share a lock; they never see each other's data.
SELECT pg_advisory_xact_lock(@key_space::integer, hashtext(sqlc.arg(owner_id)::uuid::text));
