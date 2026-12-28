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
