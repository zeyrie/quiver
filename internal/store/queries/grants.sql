-- Machine grants ---------------------------------------------------------------------------------------------------

-- name: InsertMachineGrant :one
-- ON CONFLICT: a user code that a pending grant of the same owner already has; the caller draws a new one.
INSERT INTO machine_grants (
    id, owner_id, machine_id, purpose, profile, user_code_hash, expires_at, created_at, updated_at
) VALUES (
    @id, @owner_id, @machine_id, @purpose, @profile, @user_code_hash, @expires_at, @now::timestamptz, @now::timestamptz
)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: RevokeOpenMachineGrants :many
-- A machine's grants that are still waiting or usable, ended because it asked for a new one (or it is done).
UPDATE machine_grants SET status = 'revoked', revoked_at = @now::timestamptz,
    decided_at = coalesce(decided_at, @now::timestamptz), updated_at = @now::timestamptz
WHERE owner_id = @owner_id AND machine_id = @machine_id AND status IN ('pending', 'approved', 'issued')
RETURNING *;

-- name: LockMachineGrant :one
SELECT * FROM machine_grants WHERE owner_id = @owner_id AND id = @id FOR UPDATE;

-- name: GetMachineGrant :one
SELECT * FROM machine_grants WHERE owner_id = @owner_id AND id = @id;

-- name: LockPendingGrantByUserCode :one
SELECT * FROM machine_grants
WHERE owner_id = @owner_id AND user_code_hash = @user_code_hash AND status = 'pending' AND expires_at > @now::timestamptz
FOR UPDATE;

-- name: ApproveMachineGrant :one
UPDATE machine_grants SET status = 'approved', decided_at = @now::timestamptz, updated_at = @now::timestamptz
WHERE id = @id AND status = 'pending'
RETURNING *;

-- name: DenyMachineGrant :one
UPDATE machine_grants SET status = 'denied', decided_at = @now::timestamptz, updated_at = @now::timestamptz
WHERE id = @id AND status = 'pending'
RETURNING *;

-- name: IssueMachineGrant :one
UPDATE machine_grants SET status = 'issued', token_hash = @token_hash, issued_at = @now::timestamptz,
    expires_at = @expires_at, updated_at = @now::timestamptz
WHERE id = @id AND status = 'approved'
RETURNING *;

-- name: RevokeMachineGrant :one
UPDATE machine_grants SET status = 'revoked', revoked_at = @now::timestamptz,
    decided_at = coalesce(decided_at, @now::timestamptz), updated_at = @now::timestamptz
WHERE id = @id AND status IN ('pending', 'approved', 'issued')
RETURNING *;

-- name: GetGrantByTokenHash :one
-- The grant a token belongs to, with its machine's status: a revoked machine's grants stop working with it.
SELECT sqlc.embed(g), m.status AS machine_status
FROM machine_grants g
JOIN machines m ON m.owner_id = g.owner_id AND m.id = g.machine_id
WHERE g.token_hash = @token_hash;

-- name: GetGrantMachine :one
-- The machine a grant belongs to, for the console's view of the grant.
SELECT label, hostname, platform FROM machines WHERE owner_id = @owner_id AND id = @id;

-- name: DeleteOldMachineGrants :execrows
-- Grants are short-lived; their rows go after a while (the events stay).
DELETE FROM machine_grants WHERE created_at < @before AND (status IN ('denied', 'revoked') OR expires_at < @before);
