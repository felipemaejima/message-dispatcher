-- name: CreateInstanceKey :exec
INSERT INTO keys (prefix, hash) VALUES ($1, $2);

-- name: ListInstanceKeys :many
SELECT id, prefix, created_at, revoked_at
FROM keys
WHERE project IS NULL
ORDER BY created_at, id;

-- name: RevokeInstanceKey :execrows
UPDATE keys
SET revoked_at = coalesce(revoked_at, now())
WHERE id = $1 AND project IS NULL;

-- name: KeyByHash :one
SELECT id, project, scope, prefix, created_at, revoked_at
FROM keys
WHERE hash = $1;

-- name: CreateProjectKey :exec
INSERT INTO keys (id, project, scope, prefix, hash, created_at) VALUES ($1, $2, $3, $4, $5, $6);

-- name: ProjectKey :one
SELECT id, project, scope, prefix, created_at, revoked_at
FROM keys
WHERE id = $1 AND project = $2;

-- name: RevokeProjectKey :execrows
UPDATE keys
SET revoked_at = $3
WHERE id = $1 AND project = $2 AND revoked_at IS NULL;

-- name: ListProjectKeys :many
-- ponytail: sorts the Project's keys without an index; one on (project, created_at, id) if a Project reaches thousands of keys.
SELECT id, project, scope, prefix, created_at, revoked_at
FROM keys
WHERE project = sqlc.arg(project) AND (created_at, id) > (sqlc.arg(after_created_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY created_at, id
LIMIT sqlc.arg(max_rows);
