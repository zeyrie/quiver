-- Accounts (docs/03-data-model.md#accounts-and-access). v1 has one owner, but every user-owned row points here, so
-- sharing can come later. Sign-in tables (magic links, TOTP, recovery codes, sessions) arrive with QVR-4.
-- Migrations are forward-only: there are no Down sections.

-- +goose Up
CREATE TABLE users (
    id           uuid        PRIMARY KEY,
    username     text        NOT NULL,
    display_name text        NOT NULL DEFAULT '',
    email        text        NOT NULL,
    role         text        NOT NULL DEFAULT 'owner',
    created_at   timestamptz NOT NULL,
    updated_at   timestamptz NOT NULL,
    CONSTRAINT users_role CHECK (role IN ('owner', 'member')),
    CONSTRAINT users_username CHECK (username ~ '^[a-z0-9][a-z0-9_-]{0,38}$'),
    CONSTRAINT users_email CHECK (email <> '' AND email = lower(email))
);

CREATE UNIQUE INDEX users_username_key ON users (username);
CREATE UNIQUE INDEX users_email_key ON users (email);

-- Events now point at their owner.
ALTER TABLE events
    ADD CONSTRAINT events_owner_fk FOREIGN KEY (owner_id) REFERENCES users (id);
