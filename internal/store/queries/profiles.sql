-- name: CreateProfile :one
INSERT INTO profiles (id, owner_id, slug, name, parent_id, targets, revision, created_by_machine, created_at, updated_at)
VALUES (@id, @owner_id, @slug, @name, @parent_id, @targets, @revision, sqlc.narg(created_by_machine), @now, @now)
RETURNING *;

-- name: GetProfileBySlug :one
SELECT p.*, parent.slug AS parent_slug
FROM profiles p
LEFT JOIN profiles parent ON parent.owner_id = p.owner_id AND parent.id = p.parent_id
WHERE p.owner_id = @owner_id AND p.slug = @slug;

-- name: GetProfileByID :one
SELECT p.*, parent.slug AS parent_slug
FROM profiles p
LEFT JOIN profiles parent ON parent.owner_id = p.owner_id AND parent.id = p.parent_id
WHERE p.owner_id = @owner_id AND p.id = @id;

-- name: LockProfileBySlug :one
SELECT *
FROM profiles
WHERE owner_id = @owner_id AND slug = @slug
FOR UPDATE;

-- name: LockProfileByID :one
SELECT *
FROM profiles
WHERE owner_id = @owner_id AND id = @id
FOR UPDATE;

-- name: LockProfilesByIDs :many
-- Locks profiles in ID order (the order every transaction locks several profiles in, to avoid deadlocks).
SELECT id
FROM profiles
WHERE owner_id = @owner_id AND id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY id
FOR UPDATE;

-- name: ListProfiles :many
SELECT p.*, parent.slug AS parent_slug
FROM profiles p
LEFT JOIN profiles parent ON parent.owner_id = p.owner_id AND parent.id = p.parent_id
WHERE p.owner_id = @owner_id
ORDER BY p.slug;

-- name: UpdateProfile :one
UPDATE profiles
SET name = @name, parent_id = @parent_id, targets = @targets, revision = @revision, updated_at = @now
WHERE owner_id = @owner_id AND id = @id
RETURNING *;

-- name: DeleteProfile :exec
DELETE FROM profiles
WHERE owner_id = @owner_id AND id = @id;

-- name: ListChildProfileIDs :many
SELECT id
FROM profiles
WHERE owner_id = @owner_id AND parent_id = @parent_id
ORDER BY id;

-- name: ListChildProfileIDsFor :many
SELECT id
FROM profiles
WHERE owner_id = @owner_id AND parent_id = ANY(sqlc.arg(parent_ids)::uuid[]);

-- name: BumpProfileRevisions :exec
-- Callers lock the rows first with LockProfilesByIDs, so the update can't deadlock with another transaction.
UPDATE profiles
SET revision = revision + 1, updated_at = @now
WHERE owner_id = @owner_id AND id = ANY(sqlc.arg(ids)::uuid[]);

-- name: DeleteProfileItems :exec
DELETE FROM profile_items
WHERE owner_id = @owner_id AND profile_id = @profile_id;

-- name: CreateProfileItem :one
INSERT INTO profile_items (id, owner_id, profile_id, kind, skill_id, fragment_id, mode, pin, settings,
                           created_at, updated_at)
VALUES (@id, @owner_id, @profile_id, @kind, @skill_id, @fragment_id, @mode, @pin, @settings, @now, @now)
RETURNING *;

-- name: ListProfileItems :many
SELECT pi.id, pi.profile_id, pi.kind, COALESCE(pi.skill_id, pi.fragment_id)::uuid AS ref_id, pi.mode, pi.pin,
       pi.settings, pi.created_at, pi.updated_at,
       COALESCE(s.slug, f.slug, '')::text AS ref_slug,
       COALESCE(s.description, f.title, '')::text AS ref_label
FROM profile_items pi
LEFT JOIN skills s ON s.owner_id = pi.owner_id AND s.id = pi.skill_id
LEFT JOIN instruction_fragments f ON f.owner_id = pi.owner_id AND f.id = pi.fragment_id
WHERE pi.owner_id = @owner_id AND pi.profile_id = @profile_id
ORDER BY pi.kind, ref_slug, pi.id;

-- name: ListProfilesWithSkill :many
SELECT DISTINCT profile_id
FROM profile_items
WHERE owner_id = @owner_id AND skill_id = @skill_id AND mode = @mode;

-- name: ListProfilesWithFragment :many
SELECT DISTINCT profile_id
FROM profile_items
WHERE owner_id = @owner_id AND fragment_id = @fragment_id AND mode = @mode;

-- name: ProfilesIncludingSkill :many
-- The profiles with an item for the skill (included or excluded) and every profile inheriting from one of them, for
-- the import token's skill-version check. Profile chains are acyclic (a parent must exist before its child).
WITH RECURSIVE using_skill (id) AS (
    SELECT pi.profile_id FROM profile_items pi WHERE pi.owner_id = @owner_id AND pi.skill_id = @skill_id
    UNION
    SELECT c.id FROM profiles c JOIN using_skill u ON c.parent_id = u.id WHERE c.owner_id = @owner_id
)
SELECT p.id, p.slug, p.created_by_machine
FROM profiles p JOIN using_skill u ON p.id = u.id
WHERE p.owner_id = @owner_id
ORDER BY p.slug;

-- name: ListProfilesWithFragments :many
-- The profiles with an item (include or exclude) for any of the fragments.
SELECT DISTINCT profile_id
FROM profile_items
WHERE owner_id = @owner_id AND fragment_id = ANY(sqlc.arg(fragment_ids)::uuid[])
ORDER BY profile_id;
