-- Machine grants (docs/04-api.md#machine-grants, docs/05-cli-and-sync.md#import): a short-lived personal access
-- token (qv_pat_…) that an enrolled machine asks for and its owner approves in the console with TOTP step-up.
-- `quiver import` uses it to upload what it found to the library and to move the machine to the profile it named.
-- The user code and the token are stored only as SHA-256 hashes. Migrations are forward-only: there are no Down
-- sections.

-- +goose Up

CREATE TABLE machine_grants (
    id             uuid        PRIMARY KEY,
    owner_id       uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    machine_id     uuid        NOT NULL,
    purpose        text        NOT NULL,  -- import
    -- The profile slug the machine may move itself to with the token; it need not exist yet (import creates it).
    profile        text        NOT NULL,
    user_code_hash bytea       NOT NULL,  -- SHA-256 of the normalized user code shown in the terminal
    -- pending → approved → issued (the CLI picked up its token) → revoked; or pending → denied. Expiry is read from
    -- expires_at: a pending or approved grant past it can't be picked up, an issued token past it stops working.
    status         text        NOT NULL DEFAULT 'pending',
    token_hash     bytea,                 -- SHA-256 of the token, once issued
    expires_at     timestamptz NOT NULL,  -- the request's expiry; once issued, the token's
    decided_at     timestamptz,
    issued_at      timestamptz,
    revoked_at     timestamptz,
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL,
    CONSTRAINT machine_grants_machine_fk FOREIGN KEY (owner_id, machine_id) REFERENCES machines (owner_id, id)
        ON DELETE CASCADE,
    CONSTRAINT machine_grants_purpose CHECK (purpose IN ('import')),
    CONSTRAINT machine_grants_status CHECK (status IN ('pending', 'approved', 'denied', 'issued', 'revoked')),
    CONSTRAINT machine_grants_token CHECK ((token_hash IS NOT NULL) = (status IN ('issued', 'revoked') AND issued_at IS NOT NULL)),
    CONSTRAINT machine_grants_decided CHECK (status = 'pending' OR decided_at IS NOT NULL),
    CONSTRAINT machine_grants_revoked CHECK ((status = 'revoked') = (revoked_at IS NOT NULL)),
    CONSTRAINT machine_grants_user_code_hash CHECK (octet_length(user_code_hash) = 32),
    CONSTRAINT machine_grants_token_hash CHECK (token_hash IS NULL OR octet_length(token_hash) = 32),
    CONSTRAINT machine_grants_profile CHECK (profile <> '' AND length(profile) <= 64)
);

CREATE UNIQUE INDEX machine_grants_token_hash_key ON machine_grants (token_hash) WHERE token_hash IS NOT NULL;
-- A user code identifies one pending grant of its owner.
CREATE UNIQUE INDEX machine_grants_user_code_key ON machine_grants (owner_id, user_code_hash) WHERE status = 'pending';
CREATE INDEX machine_grants_machine_idx ON machine_grants (owner_id, machine_id, created_at);
CREATE INDEX machine_grants_created_idx ON machine_grants (created_at);
