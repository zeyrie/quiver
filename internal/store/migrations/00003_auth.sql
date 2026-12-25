-- Console sign-in (docs/08-security.md#console-sign-in, ADR-007): per-user keys, magic links, TOTP, recovery codes
-- and sessions. Every user signs in the same way; nothing here assumes a single user.
-- Secrets are never stored in plain text: links and session tokens as SHA-256 hashes, recovery codes as argon2id
-- hashes, and the TOTP secret encrypted with the user's server-side key (internal/authkeys).
-- Migrations are forward-only: there are no Down sections.

-- +goose Up

-- At most one owner (server admin), made by `admin create-owner`; more admins would need a later decision. A user
-- added without a role is a member, never an admin.
CREATE UNIQUE INDEX users_one_owner ON users ((true)) WHERE role = 'owner';
ALTER TABLE users ALTER COLUMN role SET DEFAULT 'member';
-- When the user first confirmed a TOTP setup. Every later setup replaces TOTP, and the user is told by email. Kept
-- here, not derived from events, so it survives event trimming and `admin reset-totp`.
ALTER TABLE users ADD COLUMN totp_first_set_up_at timestamptz;

-- Each user's server-side auth key (ADR-014), wrapped by the master key (KEK). It wraps the data keys of the sign-in
-- material the server must use itself (TOTP secrets), never vault secrets, which are end-to-end encrypted (ADR-015).
-- Deleting the row makes that material unrecoverable (crypto-shredding).
-- Rotating the master key rewraps these rows only.
CREATE TABLE user_keys (
    user_id     uuid        PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    wrapped_key bytea       NOT NULL, -- AES-256-GCM(KEK, user key), AAD bound to the user and the KEK version
    nonce       bytea       NOT NULL,
    kek_version int         NOT NULL,
    created_at  timestamptz NOT NULL,
    CONSTRAINT user_keys_kek_version CHECK (kek_version >= 1)
);

CREATE TABLE sessions (
    id               uuid        PRIMARY KEY,
    user_id          uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash       bytea       NOT NULL,
    -- totp: the magic link was confirmed, a TOTP or recovery code is still needed.
    -- totp_setup: TOTP must be set up (owner setup, after reset-totp or a recovery code) before anything else.
    -- active: signed in.
    stage            text        NOT NULL,
    expires_at       timestamptz NOT NULL,
    last_seen_at     timestamptz NOT NULL,
    user_agent       text        NOT NULL DEFAULT '',
    ip               inet,
    -- Last time a TOTP code was accepted for this session. Step-up needs it within 5 minutes.
    totp_verified_at timestamptz,
    revoked_at       timestamptz,
    created_at       timestamptz NOT NULL,
    updated_at       timestamptz NOT NULL,
    CONSTRAINT sessions_stage CHECK (stage IN ('totp', 'totp_setup', 'active'))
);

CREATE UNIQUE INDEX sessions_token_hash_key ON sessions (token_hash);
CREATE INDEX sessions_user_idx ON sessions (user_id, created_at);

CREATE TABLE magic_links (
    id           uuid        PRIMARY KEY,
    user_id      uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- sign_in: emailed, 15 minutes. setup: printed by `admin create-owner`, 24 hours.
    -- login_link: printed by `admin login-link`, 10 minutes. All single use, and all still need TOTP.
    purpose      text        NOT NULL,
    token_hash   bytea       NOT NULL,
    expires_at   timestamptz NOT NULL,
    used_at      timestamptz,
    requested_ip inet,
    user_agent   text        NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL,
    CONSTRAINT magic_links_purpose CHECK (purpose IN ('sign_in', 'setup', 'login_link'))
);

CREATE UNIQUE INDEX magic_links_token_hash_key ON magic_links (token_hash);
CREATE INDEX magic_links_user_idx ON magic_links (user_id, created_at);

-- A user's confirmed TOTP. A row exists only once setup was confirmed with a first code.
CREATE TABLE users_totp (
    user_id           uuid        PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    -- The base32 secret, sealed with the user's key (user_keys) and AAD "totp:" + user_id.
    secret_ciphertext bytea       NOT NULL,
    nonce             bytea       NOT NULL,
    wrapped_dek       bytea       NOT NULL, -- the value's data key, wrapped by the user's key
    confirmed_at      timestamptz NOT NULL,
    -- Replay protection: the last accepted 30-second step. Each step is accepted once.
    last_used_step    bigint      NOT NULL DEFAULT 0,
    failed_attempts   int         NOT NULL DEFAULT 0,
    locked_until      timestamptz,
    -- Lockouts in a row; each doubles the next lock (capped). Reset by the next accepted code.
    consecutive_lockouts int      NOT NULL DEFAULT 0,
    created_at        timestamptz NOT NULL,
    updated_at        timestamptz NOT NULL
);

-- A TOTP secret being set up in one session, until it is confirmed with a first code. It replaces users_totp then.
CREATE TABLE totp_enrollments (
    session_id        uuid        PRIMARY KEY REFERENCES sessions (id) ON DELETE CASCADE,
    user_id           uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- Sealed with the user's key and AAD "totp-enrollment:" + session_id.
    secret_ciphertext bytea       NOT NULL,
    nonce             bytea       NOT NULL,
    wrapped_dek       bytea       NOT NULL,
    created_at        timestamptz NOT NULL
);

CREATE TABLE recovery_codes (
    id         uuid        PRIMARY KEY,
    user_id    uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    code_hash  text        NOT NULL, -- argon2id in PHC string format
    used_at    timestamptz,
    created_at timestamptz NOT NULL
);

CREATE INDEX recovery_codes_user_idx ON recovery_codes (user_id);
