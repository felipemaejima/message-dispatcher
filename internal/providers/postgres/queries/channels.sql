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

-- name: ChannelsByName :many
SELECT project, name, provider, address_label, settings, credentials, rate_limit, credentials_updated_at, created_at, updated_at
FROM channels
WHERE project = sqlc.arg(project) AND name = ANY(sqlc.arg(names)::text[]);
