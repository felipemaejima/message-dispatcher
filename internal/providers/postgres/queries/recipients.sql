-- name: CreateRecipient :one
-- Returns the Recipient as stored: jsonb's form of the numbers (1e2 is 100).
INSERT INTO recipients (project, external_id, addresses, attributes, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING project, external_id, addresses, attributes, created_at, updated_at;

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

-- name: UpdateRecipient :one
-- Only when the result differs from the row as jsonb compares it (1e2 is 100):
-- else no row, and nothing changed.
UPDATE recipients
SET addresses = sqlc.arg(addresses), attributes = sqlc.arg(attributes), updated_at = sqlc.arg(updated_at)
WHERE project = sqlc.arg(project) AND external_id = sqlc.arg(external_id)
  AND NOT (addresses = sqlc.arg(addresses) AND attributes = sqlc.arg(attributes))
RETURNING project, external_id, addresses, attributes, created_at, updated_at;

-- name: DeleteRecipient :one
-- Returns the row deleted, the audit's before, as no concurrent write left it.
DELETE FROM recipients
WHERE project = $1 AND external_id = $2
RETURNING project, external_id, addresses, attributes, created_at, updated_at;

-- name: CreateMissingRecipients :exec
-- The save: the Recipients missing, created empty, in the order given, which
-- is byte order, so two saves wait on each other's new rows in the same order.
INSERT INTO recipients (project, external_id, created_at, updated_at)
SELECT sqlc.arg(project), t.external_id, sqlc.arg(at), sqlc.arg(at)
FROM unnest(sqlc.arg(external_ids)::text[]) WITH ORDINALITY AS t (external_id, n)
ORDER BY t.n
ON CONFLICT DO NOTHING;

-- name: LockRecipients :many
-- The save merges under these locks, taken in byte order (external_id is
-- COLLATE "C"), so two saves never deadlock. One deleted meanwhile is absent,
-- and the adapter fails the save, to be retried.
SELECT project, external_id, addresses, attributes, created_at, updated_at
FROM recipients
WHERE project = sqlc.arg(project) AND external_id = ANY (sqlc.arg(external_ids)::text[])
ORDER BY external_id
FOR UPDATE;

-- name: UpdateRecipients :exec
-- The save's merges, as jsonb text; a row equal as jsonb compares it stays.
UPDATE recipients AS r
SET addresses = u.addresses::jsonb, attributes = u.attributes::jsonb, updated_at = sqlc.arg(updated_at)
FROM (SELECT unnest(sqlc.arg(external_ids)::text[]) AS external_id, unnest(sqlc.arg(addresses)::text[]) AS addresses,
             unnest(sqlc.arg(attributes)::text[]) AS attributes) AS u
WHERE r.project = sqlc.arg(project) AND r.external_id = u.external_id
  AND NOT (r.addresses = u.addresses::jsonb AND r.attributes = u.attributes::jsonb);

-- name: RegisteredRecipients :many
-- The Addresses and attributes of the external_ids of a Direct message or a
-- flow_batch, in one query.
SELECT external_id, addresses, attributes
FROM recipients
WHERE project = sqlc.arg(project) AND external_id = ANY (sqlc.arg(external_ids)::text[]);
