-- name: CreateSkill :one
INSERT INTO skills (id, owner_id, slug, origin, source_id, source_path, description, current_version_id,
                    created_at, updated_at)
VALUES (@id, @owner_id, @slug, @origin, @source_id, @source_path, @description, NULL, @now, @now)
RETURNING *;

-- name: GetSkillBySlug :one
SELECT s.*, sv.version AS current_version
FROM skills s
LEFT JOIN skill_versions sv ON sv.owner_id = s.owner_id AND sv.id = s.current_version_id
WHERE s.owner_id = @owner_id AND s.slug = @slug;

-- name: GetSkillByID :one
SELECT s.*, sv.version AS current_version
FROM skills s
LEFT JOIN skill_versions sv ON sv.owner_id = s.owner_id AND sv.id = s.current_version_id
WHERE s.owner_id = @owner_id AND s.id = @id;

-- name: LockSkillBySlug :one
SELECT *
FROM skills
WHERE owner_id = @owner_id AND slug = @slug
FOR UPDATE;

-- name: ShareSkillByID :one
-- Holds the skill against concurrent changes (new versions, archiving) until the transaction ends, so a profile
-- that starts referencing it can't miss a revision bump.
SELECT *
FROM skills
WHERE owner_id = @owner_id AND id = @id
FOR SHARE;

-- name: ListSkills :many
SELECT s.*, sv.version AS current_version
FROM skills s
LEFT JOIN skill_versions sv ON sv.owner_id = s.owner_id AND sv.id = s.current_version_id
WHERE s.owner_id = @owner_id
  AND (sqlc.arg(include_archived)::boolean OR s.archived_at IS NULL)
ORDER BY s.slug;

-- name: NextSkillVersion :one
SELECT (COALESCE(MAX(version), 0) + 1)::integer AS version
FROM skill_versions
WHERE owner_id = @owner_id AND skill_id = @skill_id;

-- name: CreateSkillVersion :one
INSERT INTO skill_versions (id, owner_id, skill_id, version, tree_sha256, frontmatter, message, author_id,
                            created_from, created_at)
VALUES (@id, @owner_id, @skill_id, @version, @tree_sha256, @frontmatter, @message, @author_id, @created_from, @now)
RETURNING *;

-- name: SetSkillCurrentVersion :exec
UPDATE skills
SET current_version_id = @current_version_id, description = @description, updated_at = @now
WHERE id = @id AND owner_id = @owner_id;

-- name: UpdateSkillDescription :one
UPDATE skills
SET description = @description, updated_at = @now
WHERE owner_id = @owner_id AND slug = @slug
RETURNING *;

-- name: ArchiveSkill :one
UPDATE skills
SET archived_at = COALESCE(archived_at, @now), updated_at = @now
WHERE owner_id = @owner_id AND slug = @slug
RETURNING *;

-- name: UnarchiveSkill :one
UPDATE skills
SET archived_at = NULL, updated_at = @now
WHERE owner_id = @owner_id AND slug = @slug
RETURNING *;

-- name: GetSkillVersion :one
SELECT *
FROM skill_versions
WHERE owner_id = @owner_id AND skill_id = @skill_id AND version = @version;

-- name: GetSkillVersionByID :one
SELECT *
FROM skill_versions
WHERE owner_id = @owner_id AND id = @id;

-- name: ListSkillVersions :many
SELECT *
FROM skill_versions
WHERE owner_id = @owner_id AND skill_id = @skill_id
ORDER BY version DESC;

-- name: ListAllSkillVersions :many
SELECT sv.*
FROM skill_versions sv
JOIN skills s ON s.owner_id = sv.owner_id AND s.id = sv.skill_id
WHERE sv.owner_id = @owner_id
ORDER BY sv.skill_id, sv.version;
