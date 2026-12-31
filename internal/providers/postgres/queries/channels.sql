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
-- A NULL credentials keeps the stored blob. Only while updated_at is the one
-- read: a write in between wins, and the PATCH starts over from it.
UPDATE channels
SET provider = sqlc.arg(provider), address_label = sqlc.arg(address_label), settings = sqlc.arg(settings),
    credentials = COALESCE(sqlc.narg(credentials), credentials), rate_limit = sqlc.narg(rate_limit),
    credentials_updated_at = sqlc.arg(credentials_updated_at), updated_at = sqlc.arg(updated_at)
WHERE project = sqlc.arg(project) AND name = sqlc.arg(name) AND updated_at = sqlc.arg(read_updated_at);

-- name: DeleteChannel :one
-- Returns the row deleted, the audit's before, as no concurrent write left it.
DELETE FROM channels
WHERE project = $1 AND name = $2
RETURNING project, name, provider, address_label, settings, credentials, rate_limit, credentials_updated_at, created_at, updated_at;

-- name: ChannelsByName :many
SELECT project, name, provider, address_label, settings, credentials, rate_limit, credentials_updated_at, created_at, updated_at
FROM channels
WHERE project = sqlc.arg(project) AND name = ANY(sqlc.arg(names)::text[]);

-- name: AllChannelCredentials :many
-- rotate-credentials: every Channel's blob, in every Project.
SELECT project, name, credentials FROM channels;

-- name: RotateChannelCredentials :execrows
-- Only while the blob is still the one read: a PATCH in between wins.
UPDATE channels SET credentials = sqlc.arg(rotated)
WHERE project = sqlc.arg(project) AND name = sqlc.arg(name) AND credentials = sqlc.arg(read);
