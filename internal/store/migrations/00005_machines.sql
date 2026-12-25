-- Machines and enrollment (docs/03-data-model.md#machines, docs/05-cli-and-sync.md#enrollment, ADR-008).
-- A machine belongs to exactly one user and is on exactly one of that user's profiles. Machine tokens (qv_dev_…)
-- and device codes are stored only as SHA-256 hashes; user codes too. Migrations are forward-only: there are no
-- Down sections.

-- +goose Up

CREATE TABLE machines (
    id                    uuid        PRIMARY KEY,
    owner_id              uuid        NOT NULL REFERENCES users (id),
    label                 text        NOT NULL,
    hostname              text        NOT NULL,
    platform              text        NOT NULL,            -- darwin-arm64 | linux-amd64 | …
    os_version            text        NOT NULL DEFAULT '',
    cli_version           text        NOT NULL DEFAULT '', -- from the latest report
    -- Exactly one profile while active. Deleting a profile that active machines use is refused by the domain; a
    -- revoked machine just loses its reference.
    profile_id            uuid,
    public_key            bytea       NOT NULL,            -- X25519; the private key never leaves the machine
    token_hash            bytea       NOT NULL,            -- SHA-256 of the machine token
    status                text        NOT NULL DEFAULT 'active',
    -- The vault (QVR-16): when the machine asked for the vault key, and which generation it reports holding.
    vault_requested_at    timestamptz,
    vault_generation      integer,
    enrollment_id         uuid        NOT NULL,            -- the enrollment request it came from
    enrolled_ip           inet,
    approved_at           timestamptz NOT NULL,
    revoked_at            timestamptz,
    revoke_reason         text,                            -- user | inactive
    revoke_note           text        NOT NULL DEFAULT '', -- what the user wrote when revoking
    last_seen_at          timestamptz NOT NULL,            -- accurate to a few minutes
    last_report_at        timestamptz,
    last_applied_revision bigint,
    last_doctor           jsonb,                           -- drift summary of the latest report
    created_at            timestamptz NOT NULL,
    updated_at            timestamptz NOT NULL,
    CONSTRAINT machines_owner_id_key UNIQUE (owner_id, id),
    CONSTRAINT machines_profile_fk FOREIGN KEY (owner_id, profile_id) REFERENCES profiles (owner_id, id)
        ON DELETE SET NULL (profile_id),
    CONSTRAINT machines_status CHECK (status IN ('active', 'revoked')),
    CONSTRAINT machines_active_profile CHECK (status <> 'active' OR profile_id IS NOT NULL),
    CONSTRAINT machines_revoked CHECK ((status = 'revoked') = (revoked_at IS NOT NULL)),
    CONSTRAINT machines_revoke_reason CHECK (
        (status = 'revoked' AND revoke_reason IN ('user', 'inactive')) OR (status = 'active' AND revoke_reason IS NULL)
    ),
    CONSTRAINT machines_public_key CHECK (octet_length(public_key) = 32),
    CONSTRAINT machines_token_hash CHECK (octet_length(token_hash) = 32),
    CONSTRAINT machines_label CHECK (label <> '' AND length(label) <= 64),
    CONSTRAINT machines_vault_generation CHECK (vault_generation IS NULL OR vault_generation >= 1),
    CONSTRAINT machines_last_doctor_object CHECK (last_doctor IS NULL OR jsonb_typeof(last_doctor) = 'object')
);

CREATE UNIQUE INDEX machines_token_hash_key ON machines (token_hash);
CREATE INDEX machines_owner_idx ON machines (owner_id, created_at);
CREATE INDEX machines_profile_idx ON machines (owner_id, profile_id);
-- The daily job revokes active machines unused for 90 days.
CREATE INDEX machines_active_last_seen_idx ON machines (last_seen_at) WHERE status = 'active';

-- Device-flow enrollment requests (RFC 8628 style). A request belongs to nobody until a signed-in user enters its
-- user code (claimed_by); from then on only that user sees, approves or denies it, and the machine becomes theirs.
CREATE TABLE enrollment_requests (
    id                 uuid        PRIMARY KEY,
    device_code_hash   bytea       NOT NULL,  -- SHA-256 of the device code the CLI polls with
    user_code_hash     bytea       NOT NULL,  -- SHA-256 of the normalized user code shown to the person
    public_key         bytea       NOT NULL,
    hostname           text        NOT NULL,
    platform           text        NOT NULL,
    requested_label    text        NOT NULL DEFAULT '',
    requested_profile  text        NOT NULL DEFAULT '',  -- a slug the CLI suggests; the approver confirms or changes it
    requested_ip       inet,
    user_agent         text        NOT NULL DEFAULT '',
    -- pending → approved → completed (the CLI picked up its token), or pending → denied | expired.
    status             text        NOT NULL DEFAULT 'pending',
    claimed_by         uuid        REFERENCES users (id) ON DELETE CASCADE,
    claimed_at         timestamptz,
    poll_interval      integer     NOT NULL,           -- seconds; grows by 5 on every slow_down
    last_polled_at     timestamptz,
    expires_at         timestamptz NOT NULL,
    decided_at         timestamptz,
    approved_label     text,
    approved_profile_id uuid,
    machine_id         uuid,
    created_at         timestamptz NOT NULL,
    updated_at         timestamptz NOT NULL,
    CONSTRAINT enrollment_requests_status CHECK (status IN ('pending', 'approved', 'denied', 'expired', 'completed')),
    CONSTRAINT enrollment_requests_claimed CHECK ((claimed_by IS NULL) = (claimed_at IS NULL)),
    CONSTRAINT enrollment_requests_decided CHECK (status IN ('pending', 'expired') OR (claimed_by IS NOT NULL AND decided_at IS NOT NULL)),
    CONSTRAINT enrollment_requests_approved CHECK (status NOT IN ('approved', 'completed') OR approved_label IS NOT NULL),
    CONSTRAINT enrollment_requests_completed CHECK ((status = 'completed') = (machine_id IS NOT NULL)),
    -- The approved profile is one of the claiming user's. A profile deleted before the CLI picks up its token
    -- leaves NULL, and the pickup is then denied.
    CONSTRAINT enrollment_requests_profile_fk FOREIGN KEY (claimed_by, approved_profile_id)
        REFERENCES profiles (owner_id, id) ON DELETE SET NULL (approved_profile_id),
    CONSTRAINT enrollment_requests_machine_fk FOREIGN KEY (claimed_by, machine_id) REFERENCES machines (owner_id, id),
    CONSTRAINT enrollment_requests_device_code_hash CHECK (octet_length(device_code_hash) = 32),
    CONSTRAINT enrollment_requests_user_code_hash CHECK (octet_length(user_code_hash) = 32),
    CONSTRAINT enrollment_requests_public_key CHECK (octet_length(public_key) = 32),
    CONSTRAINT enrollment_requests_poll_interval CHECK (poll_interval BETWEEN 1 AND 60)
);

CREATE UNIQUE INDEX enrollment_requests_device_code_key ON enrollment_requests (device_code_hash);
-- A user code identifies one pending request; old requests may reuse it.
CREATE UNIQUE INDEX enrollment_requests_user_code_key ON enrollment_requests (user_code_hash) WHERE status = 'pending';
CREATE INDEX enrollment_requests_claimed_idx ON enrollment_requests (claimed_by, created_at) WHERE claimed_by IS NOT NULL;
CREATE INDEX enrollment_requests_expiry_idx ON enrollment_requests (expires_at) WHERE status IN ('pending', 'approved');
CREATE INDEX enrollment_requests_created_idx ON enrollment_requests (created_at);
