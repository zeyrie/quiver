-- Instruction fragments can be archived (docs/04-api.md#instructions). Archiving is a soft delete: the fragment
-- leaves the default list, manifests and rendered instructions, but its versions stay readable. `skills` has the
-- same `archived_at` column from the start (00004_library.sql).

-- +goose Up

ALTER TABLE instruction_fragments ADD COLUMN archived_at timestamptz;
