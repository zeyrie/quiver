-- Enrollment requests --------------------------------------------------------------------------------------------

-- name: InsertEnrollmentRequest :one
-- ON CONFLICT: a user code that a pending request already has; the caller draws a new one.
INSERT INTO enrollment_requests (
    id, device_code_hash, user_code_hash, public_key, hostname, platform, requested_label, requested_profile,
    requested_ip, user_agent, poll_interval, expires_at, created_at, updated_at
) VALUES (
    @id, @device_code_hash, @user_code_hash, @public_key, @hostname, @platform, @requested_label, @requested_profile,
    @requested_ip, @user_agent, @poll_interval, @expires_at, @now::timestamptz, @now::timestamptz
)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: GetEnrollmentByDeviceCode :one
-- Without a lock: Poll reads the approved profile first, to lock it before the request (DeleteProfile's order).
SELECT * FROM enrollment_requests WHERE device_code_hash = @device_code_hash;

-- name: LockEnrollmentByDeviceCode :one
SELECT * FROM enrollment_requests WHERE device_code_hash = @device_code_hash FOR UPDATE;

-- name: LockPendingEnrollmentByUserCode :one
SELECT * FROM enrollment_requests
WHERE user_code_hash = @user_code_hash AND status = 'pending' AND expires_at > @now::timestamptz
FOR UPDATE;

-- name: LockClaimedEnrollment :one
SELECT * FROM enrollment_requests WHERE id = @id AND claimed_by = @user_id::uuid FOR UPDATE;

-- name: GetClaimedEnrollment :one
SELECT * FROM enrollment_requests WHERE id = @id AND claimed_by = @user_id::uuid;

-- name: ListPendingEnrollments :many
-- The user's claimed requests that still wait for a decision.
SELECT * FROM enrollment_requests
WHERE claimed_by = @user_id::uuid AND status = 'pending' AND expires_at > @now::timestamptz
ORDER BY created_at DESC;

-- name: ClaimEnrollment :one
UPDATE enrollment_requests SET claimed_by = @user_id::uuid, claimed_at = @now::timestamptz, updated_at = @now::timestamptz
WHERE id = @id AND claimed_by IS NULL
RETURNING *;

-- name: RecordEnrollmentPoll :exec
UPDATE enrollment_requests SET last_polled_at = @now::timestamptz, poll_interval = @poll_interval, updated_at = @now::timestamptz WHERE id = @id;

-- name: ApproveEnrollment :one
UPDATE enrollment_requests
SET status = 'approved', approved_label = @label::text, approved_profile_id = @profile_id::uuid, decided_at = @now::timestamptz,
    expires_at = @expires_at, updated_at = @now::timestamptz
WHERE id = @id AND status = 'pending'
RETURNING *;

-- name: DenyEnrollment :one
UPDATE enrollment_requests SET status = 'denied', decided_at = @now::timestamptz, updated_at = @now::timestamptz
WHERE id = @id AND status IN ('pending', 'approved')
RETURNING *;

-- name: ExpireEnrollment :exec
UPDATE enrollment_requests SET status = 'expired', updated_at = @now::timestamptz WHERE id = @id AND status IN ('pending', 'approved');

-- name: CompleteEnrollment :exec
UPDATE enrollment_requests SET status = 'completed', machine_id = @machine_id::uuid, updated_at = @now::timestamptz
WHERE id = @id AND status = 'approved';

-- name: LockExpiredEnrollments :many
-- Requests past their expiry that nobody polled since, for the daily job.
SELECT * FROM enrollment_requests
WHERE status IN ('pending', 'approved') AND expires_at <= @now::timestamptz
ORDER BY expires_at
LIMIT @max_rows
FOR UPDATE SKIP LOCKED;

-- name: DeleteOldEnrollments :execrows
-- Finished requests are kept for a while for the console, then deleted (the events stay).
DELETE FROM enrollment_requests WHERE status NOT IN ('pending', 'approved') AND created_at < @before;

-- Machines -------------------------------------------------------------------------------------------------------

-- name: InsertMachine :one
INSERT INTO machines (
    id, owner_id, label, hostname, platform, profile_id, public_key, token_hash, enrollment_id, enrolled_ip,
    approved_at, last_seen_at, created_at, updated_at
) VALUES (
    @id, @owner_id, @label::text, @hostname, @platform, @profile_id::uuid, @public_key, @token_hash, @enrollment_id, @enrolled_ip,
    @approved_at, @now::timestamptz, @now::timestamptz, @now::timestamptz
)
RETURNING *;

-- name: GetMachineByTokenHash :one
SELECT * FROM machines WHERE token_hash = @token_hash;

-- name: TouchMachine :exec
-- Records use at most every few minutes (the caller passes the cut-off), to avoid a write per request.
UPDATE machines SET last_seen_at = @now::timestamptz
WHERE id = @id AND status = 'active' AND last_seen_at < @seen_before;

-- name: GetMachine :one
SELECT sqlc.embed(m), p.slug AS profile_slug
FROM machines m LEFT JOIN profiles p ON p.owner_id = m.owner_id AND p.id = m.profile_id
WHERE m.owner_id = @owner_id AND m.id = @id;

-- name: ListMachines :many
SELECT sqlc.embed(m), p.slug AS profile_slug
FROM machines m LEFT JOIN profiles p ON p.owner_id = m.owner_id AND p.id = m.profile_id
WHERE m.owner_id = @owner_id
ORDER BY m.status, m.created_at DESC;

-- name: LockMachine :one
SELECT * FROM machines WHERE owner_id = @owner_id AND id = @id FOR UPDATE;

-- name: GetActiveMachineProfile :one
-- The profile an active machine is on, with its revision (for the manifest and blob reachability).
SELECT p.* FROM machines m JOIN profiles p ON p.owner_id = m.owner_id AND p.id = m.profile_id
WHERE m.owner_id = @owner_id AND m.id = @id AND m.status = 'active';

-- name: RenameMachine :exec
UPDATE machines SET label = @label::text, updated_at = @now::timestamptz WHERE owner_id = @owner_id AND id = @id;

-- name: SetMachineProfile :exec
UPDATE machines SET profile_id = @profile_id::uuid, updated_at = @now::timestamptz WHERE owner_id = @owner_id AND id = @id AND status = 'active';

-- name: RevokeMachine :exec
UPDATE machines
SET status = 'revoked', revoked_at = @now::timestamptz, revoke_reason = @reason::text, revoke_note = @note, updated_at = @now::timestamptz
WHERE owner_id = @owner_id AND id = @id AND status = 'active';

-- name: RecordMachineReport :exec
UPDATE machines
SET last_applied_revision = @applied_revision::bigint, cli_version = @cli_version, last_doctor = @doctor,
    last_report_at = @now::timestamptz, last_seen_at = @now::timestamptz, updated_at = @now::timestamptz
WHERE owner_id = @owner_id AND id = @id AND status = 'active';

-- name: LockInactiveMachines :many
-- Active machines unused since before @seen_before, for the daily job.
SELECT * FROM machines
WHERE status = 'active' AND last_seen_at < @seen_before
ORDER BY last_seen_at
LIMIT @max_rows
FOR UPDATE SKIP LOCKED;

-- name: KeyShareProfileBySlug :one
-- Keeps the profile from being deleted until the transaction ends (DeleteProfile locks it FOR UPDATE), without
-- blocking edits that bump its revision.
SELECT * FROM profiles WHERE owner_id = @owner_id AND slug = @slug FOR KEY SHARE;

-- name: KeyShareProfileByID :one
SELECT id FROM profiles WHERE owner_id = @owner_id AND id = @id FOR KEY SHARE;

-- name: GetAccountNames :one
SELECT username, display_name FROM users WHERE id = @id;

-- name: CountActiveMachinesOnProfile :one
SELECT count(*) FROM machines WHERE owner_id = @owner_id AND profile_id = @profile_id::uuid AND status = 'active';

-- name: CountActiveMachines :one
SELECT count(*) FROM machines WHERE owner_id = @owner_id AND status = 'active';
