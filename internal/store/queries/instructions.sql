-- name: CreateInstructionFragment :one
INSERT INTO instruction_fragments (id, owner_id, slug, title, current_version_id, targets, position,
                                   created_at, updated_at)
VALUES (@id, @owner_id, @slug, @title, NULL, @targets, @position, @now, @now)
RETURNING *;

-- name: GetInstructionBySlug :one
SELECT f.*, iv.version AS current_version, iv.body_sha256 AS current_body_sha256, COALESCE(b.size, 0)::bigint AS current_size
FROM instruction_fragments f
LEFT JOIN instruction_versions iv ON iv.owner_id = f.owner_id AND iv.id = f.current_version_id
LEFT JOIN blobs b ON b.owner_id = f.owner_id AND b.sha256 = iv.body_sha256
WHERE f.owner_id = @owner_id AND f.slug = @slug;

-- name: GetInstructionByID :one
SELECT f.*, iv.version AS current_version
FROM instruction_fragments f
LEFT JOIN instruction_versions iv ON iv.owner_id = f.owner_id AND iv.id = f.current_version_id
WHERE f.owner_id = @owner_id AND f.id = @id;

-- name: LockInstructionBySlug :one
SELECT *
FROM instruction_fragments
WHERE owner_id = @owner_id AND slug = @slug
FOR UPDATE;

-- name: ShareInstructionByID :one
-- Like ShareSkillByID: holds the fragment against concurrent changes until the transaction ends.
SELECT *
FROM instruction_fragments
WHERE owner_id = @owner_id AND id = @id
FOR SHARE;

-- name: ListInstructions :many
SELECT f.*, iv.version AS current_version, iv.body_sha256 AS current_body_sha256, COALESCE(b.size, 0)::bigint AS current_size
FROM instruction_fragments f
LEFT JOIN instruction_versions iv ON iv.owner_id = f.owner_id AND iv.id = f.current_version_id
LEFT JOIN blobs b ON b.owner_id = f.owner_id AND b.sha256 = iv.body_sha256
WHERE f.owner_id = @owner_id
  AND (sqlc.arg(include_archived)::boolean OR f.archived_at IS NULL)
ORDER BY f.position, f.slug;

-- name: ArchiveInstruction :one
UPDATE instruction_fragments
SET archived_at = COALESCE(archived_at, @now), updated_at = @now
WHERE owner_id = @owner_id AND slug = @slug
RETURNING *;

-- name: UnarchiveInstruction :one
UPDATE instruction_fragments
SET archived_at = NULL, updated_at = @now
WHERE owner_id = @owner_id AND slug = @slug
RETURNING *;

-- name: UpdateInstructionFragment :one
UPDATE instruction_fragments
SET title = @title, targets = @targets, position = @position, updated_at = @now
WHERE owner_id = @owner_id AND slug = @slug
RETURNING *;

-- name: NextInstructionVersion :one
SELECT (COALESCE(MAX(version), 0) + 1)::integer AS version
FROM instruction_versions
WHERE owner_id = @owner_id AND fragment_id = @fragment_id;

-- name: CreateInstructionVersion :one
INSERT INTO instruction_versions (id, owner_id, fragment_id, version, body_sha256, message, author_id, created_at)
VALUES (@id, @owner_id, @fragment_id, @version, @body_sha256, @message, @author_id, @now)
RETURNING *;

-- name: SetInstructionCurrentVersion :exec
UPDATE instruction_fragments
SET current_version_id = @current_version_id, updated_at = @now
WHERE id = @id AND owner_id = @owner_id;

-- name: GetInstructionVersionByID :one
SELECT *
FROM instruction_versions
WHERE owner_id = @owner_id AND id = @id;

-- name: GetInstructionVersion :one
SELECT *
FROM instruction_versions
WHERE owner_id = @owner_id AND fragment_id = @fragment_id AND version = @version;

-- name: ListInstructionVersions :many
SELECT *
FROM instruction_versions
WHERE owner_id = @owner_id AND fragment_id = @fragment_id
ORDER BY version DESC;

-- name: ListAllInstructionVersions :many
SELECT iv.*
FROM instruction_versions iv
JOIN instruction_fragments f ON f.owner_id = iv.owner_id AND f.id = iv.fragment_id
WHERE iv.owner_id = @owner_id
ORDER BY iv.fragment_id, iv.version;

-- name: LockInstructionsForOrder :many
-- Every fragment of the owner, archived or not, locked in ID order (the order every transaction locks several
-- fragments in), for PUT /instructions/order.
SELECT id, slug, position, archived_at
FROM instruction_fragments
WHERE owner_id = @owner_id
ORDER BY id
FOR UPDATE;

-- name: SetInstructionPositions :exec
-- Callers lock the rows first with LockInstructionsForOrder.
UPDATE instruction_fragments f
SET position = v.position, updated_at = @now
FROM (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id, unnest(sqlc.arg(positions)::integer[]) AS position) AS v
WHERE f.owner_id = @owner_id AND f.id = v.id;
