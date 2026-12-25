-- name: InsertUser :one
INSERT INTO users (id, username, display_name, email, role, created_at, updated_at)
VALUES (@id, @username, @display_name, @email, @role, @now, @now)
RETURNING *;

-- name: OwnerExists :one
SELECT EXISTS (SELECT 1 FROM users WHERE role = 'owner') AS exists;

-- name: GetUser :one
SELECT * FROM users WHERE id = @id;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE email = @email;

-- name: GetUserByUsername :one
SELECT * FROM users WHERE username = @username;

-- name: LockUser :one
-- Serialises sign-in steps of one user (TOTP counters, single-use links and codes).
SELECT * FROM users WHERE id = @id FOR UPDATE;

-- name: LockUserCreation :exec
-- Creating users one at a time keeps "only one owner" exact. Held until the transaction ends. The key is
-- "quiv" + "user" as an integer.
SELECT pg_advisory_xact_lock(7166629896840904706);

-- name: MarkTOTPFirstSetUp :exec
-- Records the user's first TOTP setup; later setups leave the time alone.
UPDATE users SET totp_first_set_up_at = @now::timestamptz, updated_at = @now::timestamptz WHERE id = @id AND totp_first_set_up_at IS NULL;
