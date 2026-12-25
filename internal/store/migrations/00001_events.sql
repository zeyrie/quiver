-- Every change writes one event in the same transaction (docs/02-architecture.md#events). The audit log, the
-- manifest revision bump and the SSE stream that wakes up background agents read from here.
-- Migrations are forward-only: there are no Down sections.

-- +goose Up
CREATE TABLE events (
    id           bigserial   PRIMARY KEY,
    -- The owner the change belongs to. NULL for server-level events and until users exist (QVR-4), which adds the
    -- foreign key.
    owner_id     uuid,
    actor_type   text        NOT NULL,
    actor_id     uuid,                  -- the user, machine or token; NULL for the system
    kind         text        NOT NULL,  -- e.g. skill.version_created, machine.revoked
    subject_type text        NOT NULL,  -- e.g. skill, machine
    subject_id   uuid,                  -- NULL when the subject has no ID of its own
    data         jsonb       NOT NULL DEFAULT '{}'::jsonb,
    created_at   timestamptz NOT NULL,  -- from the injected clock, so tests are deterministic
    CONSTRAINT events_actor_type CHECK (actor_type IN ('user', 'machine', 'token', 'system')),
    CONSTRAINT events_actor_id CHECK ((actor_type = 'system') = (actor_id IS NULL)),
    CONSTRAINT events_kind CHECK (kind <> ''),
    CONSTRAINT events_subject_type CHECK (subject_type <> ''),
    CONSTRAINT events_data_object CHECK (jsonb_typeof(data) = 'object')
);

-- The audit log of an owner, newest first.
CREATE INDEX events_owner_idx ON events (owner_id, id);
-- The history of one thing.
CREATE INDEX events_subject_idx ON events (subject_type, subject_id, id);
-- Trimming events older than a year.
CREATE INDEX events_created_at_idx ON events (created_at);
