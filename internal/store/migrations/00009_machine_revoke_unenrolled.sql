-- A machine can revoke itself (`quiver unenroll`, DELETE /api/v1/machines/me): a revoked machine's revoke_reason may
-- be 'unenrolled' too. The constraint is the same as in 00005, with the one new value.
-- +goose Up

ALTER TABLE machines DROP CONSTRAINT machines_revoke_reason;
ALTER TABLE machines ADD CONSTRAINT machines_revoke_reason CHECK (
    (status = 'revoked' AND revoke_reason IN ('user', 'inactive', 'unenrolled')) OR (status = 'active' AND revoke_reason IS NULL)
);
