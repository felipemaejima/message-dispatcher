-- name: CreateRecipient :exec
INSERT INTO recipients (project, external_id, addresses, attributes, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: Recipient :one
SELECT project, external_id, addresses, attributes, created_at, updated_at
FROM recipients
WHERE project = $1 AND external_id = $2;

-- name: LockRecipient :one
-- The PATCH merges under this lock, so a concurrent write is not lost.
SELECT project, external_id, addresses, attributes, created_at, updated_at
FROM recipients
WHERE project = $1 AND external_id = $2
FOR UPDATE;

-- name: ListRecipients :many
-- By the primary key, in byte order: external_id is COLLATE "C".
SELECT project, external_id, addresses, attributes, created_at, updated_at
FROM recipients
WHERE project = sqlc.arg(project) AND external_id > sqlc.arg(after)
ORDER BY external_id
LIMIT sqlc.arg(max_rows);

-- name: UpdateRecipient :exec
UPDATE recipients
SET addresses = sqlc.arg(addresses), attributes = sqlc.arg(attributes), updated_at = sqlc.arg(updated_at)
WHERE project = sqlc.arg(project) AND external_id = sqlc.arg(external_id);

-- name: DeleteRecipient :execrows
DELETE FROM recipients
WHERE project = $1 AND external_id = $2;
