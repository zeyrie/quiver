-- Profiles a machine grant created (docs/04-api.md#machine-grants). `quiver import` creates a new profile with its
-- grant's token; an import token may then fill only a profile a grant of the same machine created, and move the
-- machine only to such a profile, so a grant naming an existing profile can't change what other machines get. The
-- machine is recorded rather than the grant because finished grants are purged after 30 days, while a re-import
-- from the same machine must still find its profile. Profiles made in the console have none.

-- +goose Up

ALTER TABLE profiles ADD COLUMN created_by_machine uuid;
ALTER TABLE profiles ADD CONSTRAINT profiles_created_by_machine_fk FOREIGN KEY (owner_id, created_by_machine)
    REFERENCES machines (owner_id, id) ON DELETE SET NULL (created_by_machine);
