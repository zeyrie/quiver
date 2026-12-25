-- name: InsertEvent :one
INSERT INTO events (owner_id, actor_type, actor_id, kind, subject_type, subject_id, data, created_at)
VALUES (@owner_id, @actor_type, @actor_id, @kind, @subject_type, @subject_id, @data, @created_at)
RETURNING id;

-- name: NotifyEvent :exec
-- Delivered to listeners when the transaction commits; nothing is sent if it rolls back.
SELECT pg_notify(@channel::text, @payload::text);

-- name: GetEvent :one
SELECT * FROM events WHERE id = @id;

-- name: ListSubjectEvents :many
SELECT * FROM events WHERE subject_type = @subject_type AND subject_id = @subject_id ORDER BY id;
