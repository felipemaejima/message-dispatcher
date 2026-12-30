-- name: CreateTemplate :one
-- The version after the highest the key has had in the Project. Two POSTs of a
-- live key meet at the partial unique index: the second waits for the first and fails.
INSERT INTO templates (project, key, current_version, created_at)
SELECT sqlc.arg(project), sqlc.arg(key), coalesce(max(version), 0) + 1, sqlc.arg(created_at)
FROM template_versions
WHERE project = sqlc.arg(project) AND key = sqlc.arg(key)
RETURNING id, current_version;

-- name: CreateTemplateVersion :exec
INSERT INTO template_versions (project, key, version, template_id, required, content, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: Template :one
-- The current version of the live Template.
SELECT t.id, v.key, v.version, v.required, v.content, v.created_at
FROM templates t
JOIN template_versions v ON v.project = t.project AND v.key = t.key AND v.version = t.current_version
WHERE t.project = $1 AND t.key = $2 AND t.deleted_at IS NULL;

-- name: TemplateForUpdate :one
-- Locks the live Template: a concurrent PUT or DELETE waits for this transaction.
-- No join: after the wait, READ COMMITTED rechecks the locked row, but a joined
-- version row would still come from the snapshot before it, and miss the new one.
SELECT id, current_version
FROM templates
WHERE project = $1 AND key = $2 AND deleted_at IS NULL
FOR UPDATE;

-- name: SetTemplateVersion :exec
UPDATE templates SET current_version = $2 WHERE id = $1;

-- name: DeleteTemplate :exec
UPDATE templates SET deleted_at = now() WHERE id = $1;

-- name: ListTemplates :many
-- By the partial unique index, in byte order: key is COLLATE "C".
SELECT t.key, t.current_version, v.created_at
FROM templates t
JOIN template_versions v ON v.project = t.project AND v.key = t.key AND v.version = t.current_version
WHERE t.project = sqlc.arg(project) AND t.deleted_at IS NULL AND t.key > sqlc.arg(after)
ORDER BY t.key
LIMIT sqlc.arg(max_rows);

-- name: ListTemplateVersions :many
SELECT key, version, created_at
FROM template_versions
WHERE template_id = sqlc.arg(template_id) AND version > sqlc.arg(after)
ORDER BY version
LIMIT sqlc.arg(max_rows);

-- name: TemplateVersion :one
SELECT key, version, required, content, created_at
FROM template_versions
WHERE project = $1 AND key = $2 AND version = $3;
