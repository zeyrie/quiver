-- User keys -----------------------------------------------------------------------------------------------------

-- name: InsertUserKey :exec
INSERT INTO user_keys (user_id, wrapped_key, nonce, kek_version, created_at)
VALUES (@user_id, @wrapped_key, @nonce, @kek_version, @now);

-- name: GetUserKey :one
SELECT * FROM user_keys WHERE user_id = @user_id;

-- name: GetAnyUserKey :one
-- `serve` unwraps one key at start-up to check the master key.
SELECT * FROM user_keys ORDER BY user_id LIMIT 1;

-- name: ListUserKeys :many
-- Master key rotation walks these.
SELECT * FROM user_keys ORDER BY user_id;

-- name: UpdateUserKey :exec
UPDATE user_keys SET wrapped_key = @wrapped_key, nonce = @nonce, kek_version = @kek_version WHERE user_id = @user_id;

-- name: DeleteUserKey :execrows
DELETE FROM user_keys WHERE user_id = @user_id;

-- Sessions ------------------------------------------------------------------------------------------------------

-- name: InsertSession :one
INSERT INTO sessions (id, user_id, token_hash, stage, expires_at, last_seen_at, user_agent, ip, created_at, updated_at)
VALUES (@id, @user_id, @token_hash, @stage, @expires_at, @now, @user_agent, @ip, @now, @now)
RETURNING *;

-- name: GetLiveSessionByTokenHash :one
SELECT * FROM sessions WHERE token_hash = @token_hash AND revoked_at IS NULL AND expires_at > @now;

-- name: LockLiveSession :one
SELECT * FROM sessions WHERE id = @id AND revoked_at IS NULL AND expires_at > @now FOR UPDATE;

-- name: RefreshSession :execrows
-- Moves the sliding expiry. Only one of several concurrent requests does it.
UPDATE sessions SET last_seen_at = @now, expires_at = @expires_at, updated_at = @now
WHERE id = @id AND last_seen_at = @previous_last_seen_at AND revoked_at IS NULL;

-- name: ActivateSession :one
-- Completes sign-in: a new token (the pending one stops working), the full lifetime, and a fresh TOTP time.
UPDATE sessions
SET stage = 'active', token_hash = @token_hash, expires_at = @expires_at, last_seen_at = @now,
    totp_verified_at = @now::timestamptz, updated_at = @now
WHERE id = @id
RETURNING *;

-- name: SetSessionStage :exec
UPDATE sessions SET stage = @stage, expires_at = @expires_at, updated_at = @now WHERE id = @id;

-- name: MarkSessionTOTPVerified :exec
UPDATE sessions SET totp_verified_at = @now::timestamptz, updated_at = @now WHERE id = @id;

-- name: ListActiveSessions :many
SELECT * FROM sessions
WHERE user_id = @user_id AND stage = 'active' AND revoked_at IS NULL AND expires_at > @now
ORDER BY created_at DESC;

-- name: RevokeSession :one
UPDATE sessions SET revoked_at = @now::timestamptz, updated_at = @now
WHERE id = @id AND user_id = @user_id AND revoked_at IS NULL AND expires_at > @now
RETURNING id;

-- name: RevokeUserSessions :many
UPDATE sessions SET revoked_at = @now::timestamptz, updated_at = @now
WHERE user_id = @user_id AND revoked_at IS NULL AND expires_at > @now
RETURNING id;

-- Magic links ---------------------------------------------------------------------------------------------------

-- name: InsertMagicLink :one
INSERT INTO magic_links (id, user_id, purpose, token_hash, expires_at, requested_ip, user_agent, created_at)
VALUES (@id, @user_id, @purpose, @token_hash, @expires_at, @requested_ip, @user_agent, @now)
RETURNING *;

-- name: GetMagicLinkByTokenHash :one
-- Without a lock: the caller locks the user first, then the link (LockMagicLink), in the same order as every other
-- sign-in step, so two steps of one user can't deadlock.
SELECT * FROM magic_links WHERE token_hash = @token_hash;

-- name: LockMagicLink :one
SELECT * FROM magic_links WHERE id = @id FOR UPDATE;

-- name: CloseOpenMagicLinks :exec
-- Uses up every open link of a user once one of them was used.
UPDATE magic_links SET used_at = @now::timestamptz WHERE user_id = @user_id AND used_at IS NULL AND expires_at > @now;

-- TOTP ----------------------------------------------------------------------------------------------------------

-- name: GetUserTOTP :one
SELECT * FROM users_totp WHERE user_id = @user_id;

-- name: UserHasTOTP :one
SELECT EXISTS (SELECT 1 FROM users_totp WHERE user_id = @user_id) AS exists;

-- name: UpsertUserTOTP :exec
INSERT INTO users_totp (user_id, secret_ciphertext, nonce, wrapped_dek, confirmed_at, last_used_step,
                        failed_attempts, locked_until, created_at, updated_at)
VALUES (@user_id, @secret_ciphertext, @nonce, @wrapped_dek, @now, @last_used_step, 0, NULL, @now, @now)
ON CONFLICT (user_id) DO UPDATE
SET secret_ciphertext = excluded.secret_ciphertext, nonce = excluded.nonce, wrapped_dek = excluded.wrapped_dek,
    confirmed_at = excluded.confirmed_at,
    last_used_step = excluded.last_used_step, failed_attempts = 0, locked_until = NULL, consecutive_lockouts = 0,
    updated_at = excluded.updated_at;

-- name: RecordTOTPSuccess :exec
UPDATE users_totp
SET last_used_step = @last_used_step, failed_attempts = 0, locked_until = NULL, consecutive_lockouts = 0, updated_at = @now
WHERE user_id = @user_id;

-- name: RecordTOTPFailure :exec
UPDATE users_totp
SET failed_attempts = @failed_attempts, locked_until = @locked_until, consecutive_lockouts = @consecutive_lockouts,
    updated_at = @now
WHERE user_id = @user_id;

-- name: DeleteUserTOTP :execrows
DELETE FROM users_totp WHERE user_id = @user_id;

-- name: UpsertTOTPEnrollment :exec
INSERT INTO totp_enrollments (session_id, user_id, secret_ciphertext, nonce, wrapped_dek, created_at)
VALUES (@session_id, @user_id, @secret_ciphertext, @nonce, @wrapped_dek, @now)
ON CONFLICT (session_id) DO UPDATE
SET secret_ciphertext = excluded.secret_ciphertext, nonce = excluded.nonce, wrapped_dek = excluded.wrapped_dek,
    created_at = excluded.created_at;

-- name: GetTOTPEnrollment :one
SELECT * FROM totp_enrollments WHERE session_id = @session_id;

-- name: DeleteTOTPEnrollment :exec
DELETE FROM totp_enrollments WHERE session_id = @session_id;

-- Recovery codes ------------------------------------------------------------------------------------------------

-- name: InsertRecoveryCode :exec
INSERT INTO recovery_codes (id, user_id, code_hash, created_at) VALUES (@id, @user_id, @code_hash, @now);

-- name: DeleteRecoveryCodes :execrows
DELETE FROM recovery_codes WHERE user_id = @user_id;

-- name: ListUnusedRecoveryCodes :many
SELECT * FROM recovery_codes WHERE user_id = @user_id AND used_at IS NULL ORDER BY id;

-- name: UseRecoveryCode :exec
UPDATE recovery_codes SET used_at = @now::timestamptz WHERE id = @id AND used_at IS NULL;
