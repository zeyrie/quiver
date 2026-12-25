-- Library: content-addressed blobs, skills with versions, instruction fragments and profiles
-- (docs/03-data-model.md#content, #skills, #instructions, #profiles). Every user-owned table carries owner_id, and
-- every query filters by it. The database enforces that too: each table has UNIQUE (owner_id, id) and every
-- reference between user-owned rows is a composite foreign key (owner_id, x) → (owner_id, id), so a row can never
-- point at another user's row, whatever the application code does. Migrations are forward-only: there are no
-- Down sections.

-- +goose Up
-- Immutable content-addressed files and trees, owned by one user (docs/02-architecture.md#content-store, ADR-004).
-- Files are never shared between users: the same bytes uploaded by two users are stored twice, and every query
-- filters by owner_id. A tree is a blob holding canonical JSON:
-- [{"path":"SKILL.md","mode":"0644","blob":"<sha256 hex>"}, …].
CREATE TABLE blobs (
    owner_id   uuid        NOT NULL REFERENCES users (id),
    sha256     bytea       NOT NULL,
    size       integer     NOT NULL,
    data       bytea       NOT NULL,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (owner_id, sha256),
    CONSTRAINT blobs_sha256_length CHECK (octet_length(sha256) = 32),
    CONSTRAINT blobs_size CHECK (size = octet_length(data))
);

-- Skills and their versions (docs/03-data-model.md#skills).
CREATE TABLE skills (
    id                 uuid        PRIMARY KEY,
    owner_id           uuid        NOT NULL REFERENCES users (id),
    slug               text        NOT NULL,  -- the skill ID agents see
    origin             text        NOT NULL DEFAULT 'own',
    source_id          uuid,                  -- for origin = 'source'; sources arrive in phase 2 (no FK yet)
    source_path        text,                  -- path inside the source, e.g. "skills/pdf"
    description        text        NOT NULL DEFAULT '',  -- copied from frontmatter, for listing
    current_version_id uuid,
    archived_at        timestamptz,
    created_at         timestamptz NOT NULL,
    updated_at         timestamptz NOT NULL,
    CONSTRAINT skills_owner_id_key UNIQUE (owner_id, id),
    CONSTRAINT skills_slug CHECK (length(slug) <= 64 AND slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
    CONSTRAINT skills_origin CHECK (origin IN ('own', 'source', 'local')),
    CONSTRAINT skills_source CHECK ((origin = 'source') = (source_id IS NOT NULL))
);

CREATE UNIQUE INDEX skills_owner_slug_key ON skills (owner_id, slug);
CREATE INDEX skills_owner_archived_idx ON skills (owner_id, archived_at);

CREATE TABLE skill_versions (
    id           uuid        PRIMARY KEY,
    owner_id     uuid        NOT NULL REFERENCES users (id),
    skill_id     uuid        NOT NULL,
    version      integer     NOT NULL,
    tree_sha256  bytea       NOT NULL,
    frontmatter  jsonb       NOT NULL DEFAULT '{}'::jsonb,
    message      text        NOT NULL DEFAULT '',
    author_id    uuid        REFERENCES users (id),
    created_from text        NOT NULL,
    created_at   timestamptz NOT NULL,
    CONSTRAINT skill_versions_owner_id_key UNIQUE (owner_id, id),
    CONSTRAINT skill_versions_owner_skill_id_key UNIQUE (owner_id, skill_id, id),
    CONSTRAINT skill_versions_skill_fk FOREIGN KEY (owner_id, skill_id) REFERENCES skills (owner_id, id),
    CONSTRAINT skill_versions_version CHECK (version >= 1),
    CONSTRAINT skill_versions_created_from CHECK (created_from IN ('console', 'cli-push', 'import', 'source-sync')),
    CONSTRAINT skill_versions_frontmatter_object CHECK (jsonb_typeof(frontmatter) = 'object'),
    CONSTRAINT skill_versions_tree_fk FOREIGN KEY (owner_id, tree_sha256) REFERENCES blobs (owner_id, sha256)
);

CREATE UNIQUE INDEX skill_versions_skill_version_key ON skill_versions (skill_id, version);
CREATE INDEX skill_versions_tree_idx ON skill_versions (owner_id, tree_sha256);

ALTER TABLE skills
    -- The current version must be a version of this skill (not just any version of the same owner).
    ADD CONSTRAINT skills_current_version_fk FOREIGN KEY (owner_id, id, current_version_id)
        REFERENCES skill_versions (owner_id, skill_id, id);

-- Instruction fragments and their versions (docs/03-data-model.md#instructions).
CREATE TABLE instruction_fragments (
    id                 uuid        PRIMARY KEY,
    owner_id           uuid        NOT NULL REFERENCES users (id),
    slug               text        NOT NULL,
    title              text        NOT NULL,
    current_version_id uuid,
    targets            text[],     -- NULL = all tools; otherwise a subset of the targets
    position           integer     NOT NULL DEFAULT 0,
    created_at         timestamptz NOT NULL,
    updated_at         timestamptz NOT NULL,
    CONSTRAINT instruction_fragments_owner_id_key UNIQUE (owner_id, id),
    CONSTRAINT instruction_fragments_slug CHECK (length(slug) <= 64 AND slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
    CONSTRAINT instruction_fragments_title CHECK (title <> ''),
    CONSTRAINT instruction_fragments_targets CHECK (
        targets IS NULL
        OR (cardinality(targets) > 0 AND targets <@ ARRAY['opencode', 'claude-code', 'codex', 'agents']::text[])
    )
);

CREATE UNIQUE INDEX instruction_fragments_owner_slug_key ON instruction_fragments (owner_id, slug);
CREATE INDEX instruction_fragments_owner_position_idx ON instruction_fragments (owner_id, position);

CREATE TABLE instruction_versions (
    id          uuid        PRIMARY KEY,
    owner_id    uuid        NOT NULL REFERENCES users (id),
    fragment_id uuid        NOT NULL,
    version     integer     NOT NULL,
    body_sha256 bytea       NOT NULL,
    message     text        NOT NULL DEFAULT '',
    author_id   uuid        REFERENCES users (id),
    created_at  timestamptz NOT NULL,
    CONSTRAINT instruction_versions_owner_id_key UNIQUE (owner_id, id),
    CONSTRAINT instruction_versions_owner_fragment_id_key UNIQUE (owner_id, fragment_id, id),
    CONSTRAINT instruction_versions_fragment_fk FOREIGN KEY (owner_id, fragment_id)
        REFERENCES instruction_fragments (owner_id, id),
    CONSTRAINT instruction_versions_version CHECK (version >= 1),
    CONSTRAINT instruction_versions_body_fk FOREIGN KEY (owner_id, body_sha256) REFERENCES blobs (owner_id, sha256)
);

CREATE UNIQUE INDEX instruction_versions_fragment_version_key ON instruction_versions (fragment_id, version);
CREATE INDEX instruction_versions_body_idx ON instruction_versions (owner_id, body_sha256);

ALTER TABLE instruction_fragments
    -- The current version must be a version of this fragment.
    ADD CONSTRAINT instruction_fragments_current_version_fk FOREIGN KEY (owner_id, id, current_version_id)
        REFERENCES instruction_versions (owner_id, fragment_id, id);

-- Profiles and their items (docs/03-data-model.md#profiles). Inheritance is one level deep: a profile's parent has
-- no parent (enforced by the domain layer, which locks the profiles involved in ID order before checking).
CREATE TABLE profiles (
    id         uuid        PRIMARY KEY,
    owner_id   uuid        NOT NULL REFERENCES users (id),
    slug       text        NOT NULL,
    name       text        NOT NULL,
    parent_id  uuid,
    targets    text[]      NOT NULL DEFAULT '{}',
    revision   bigint      NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    CONSTRAINT profiles_owner_id_key UNIQUE (owner_id, id),
    CONSTRAINT profiles_parent_fk FOREIGN KEY (owner_id, parent_id) REFERENCES profiles (owner_id, id),
    CONSTRAINT profiles_slug CHECK (length(slug) <= 64 AND slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
    CONSTRAINT profiles_name CHECK (name <> ''),
    CONSTRAINT profiles_targets CHECK (targets <@ ARRAY['opencode', 'claude-code', 'codex', 'agents']::text[]),
    CONSTRAINT profiles_revision CHECK (revision >= 0),
    CONSTRAINT profiles_parent_not_self CHECK (parent_id IS NULL OR parent_id <> id)
);

CREATE UNIQUE INDEX profiles_owner_slug_key ON profiles (owner_id, slug);
CREATE INDEX profiles_parent_idx ON profiles (owner_id, parent_id);

CREATE TABLE profile_items (
    id         uuid        PRIMARY KEY,
    owner_id   uuid        NOT NULL REFERENCES users (id),
    profile_id  uuid        NOT NULL,
    kind        text        NOT NULL,
    skill_id    uuid,       -- set for kind = 'skill'
    fragment_id uuid,       -- set for kind = 'instruction_fragment'
    mode       text        NOT NULL,
    pin        jsonb,      -- optional: {"version": 7}; NULL = current version
    settings   jsonb       NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    -- skills and instruction fragments now; sources, MCP servers and secrets arrive with their phases
    CONSTRAINT profile_items_profile_fk FOREIGN KEY (owner_id, profile_id) REFERENCES profiles (owner_id, id)
        ON DELETE CASCADE,
    CONSTRAINT profile_items_skill_fk FOREIGN KEY (owner_id, skill_id) REFERENCES skills (owner_id, id),
    CONSTRAINT profile_items_fragment_fk FOREIGN KEY (owner_id, fragment_id)
        REFERENCES instruction_fragments (owner_id, id),
    CONSTRAINT profile_items_kind CHECK (kind IN ('skill', 'instruction_fragment')),
    CONSTRAINT profile_items_one_ref CHECK (num_nonnulls(skill_id, fragment_id) = 1),
    CONSTRAINT profile_items_ref_matches_kind CHECK (
        (kind = 'skill' AND skill_id IS NOT NULL) OR (kind = 'instruction_fragment' AND fragment_id IS NOT NULL)
    ),
    CONSTRAINT profile_items_mode CHECK (mode IN ('include', 'exclude')),
    CONSTRAINT profile_items_pin_object CHECK (pin IS NULL OR jsonb_typeof(pin) = 'object'),
    CONSTRAINT profile_items_settings_object CHECK (jsonb_typeof(settings) = 'object')
);

CREATE UNIQUE INDEX profile_items_profile_skill_key ON profile_items (profile_id, skill_id) WHERE skill_id IS NOT NULL;
CREATE UNIQUE INDEX profile_items_profile_fragment_key ON profile_items (profile_id, fragment_id)
    WHERE fragment_id IS NOT NULL;
CREATE INDEX profile_items_skill_idx ON profile_items (owner_id, skill_id) WHERE skill_id IS NOT NULL;
CREATE INDEX profile_items_fragment_idx ON profile_items (owner_id, fragment_id) WHERE fragment_id IS NOT NULL;
