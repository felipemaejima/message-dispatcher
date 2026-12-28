-- name: CreateChannel :exec
INSERT INTO channels (project, name, provider, address_label, settings, credentials, rate_limit, credentials_updated_at, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: Channel :one
SELECT project, name, provider, address_label, settings, credentials, rate_limit, credentials_updated_at, created_at, updated_at
FROM channels
WHERE project = $1 AND name = $2;

-- name: ListChannels :many
-- By the primary key, in byte order: name is COLLATE "C".
SELECT project, name, provider, address_label, settings, credentials, rate_limit, credentials_updated_at, created_at, updated_at
FROM channels
WHERE project = sqlc.arg(project) AND name > sqlc.arg(after)
ORDER BY name
LIMIT sqlc.arg(max_rows);

-- name: UpdateChannel :execrows
-- A NULL credentials keeps the stored blob.
UPDATE channels
SET provider = sqlc.arg(provider), address_label = sqlc.arg(address_label), settings = sqlc.arg(settings),
    credentials = COALESCE(sqlc.narg(credentials), credentials), rate_limit = sqlc.narg(rate_limit),
    credentials_updated_at = sqlc.arg(credentials_updated_at), updated_at = sqlc.arg(updated_at)
WHERE project = sqlc.arg(project) AND name = sqlc.arg(name);

-- name: DeleteChannel :execrows
DELETE FROM channels
WHERE project = $1 AND name = $2;
