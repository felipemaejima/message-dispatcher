-- name: InsertIdempotencyKey :execrows
-- A key absent, or older than 24 h (created_at before stale_before), takes the
-- candidate stamp; a live one stays, and no row is affected.
INSERT INTO idempotency_keys (project, key, fingerprint, publication_id, occurred_at, locked_until, created_at)
VALUES (sqlc.arg(project), sqlc.arg(key), sqlc.arg(fingerprint), sqlc.arg(publication_id), sqlc.arg(occurred_at),
    sqlc.arg(locked_until), sqlc.arg(created_at))
ON CONFLICT (project, key) DO UPDATE SET fingerprint = excluded.fingerprint, publication_id = excluded.publication_id,
    occurred_at = excluded.occurred_at, locked_until = excluded.locked_until, created_at = excluded.created_at
WHERE idempotency_keys.created_at < sqlc.arg(stale_before);

-- name: LockIdempotencyKey :one
-- A live key with the same fingerprint and the lock free or expired at now.
UPDATE idempotency_keys
SET locked_until = sqlc.arg(locked_until)
WHERE project = sqlc.arg(project) AND key = sqlc.arg(key) AND fingerprint = sqlc.arg(fingerprint)
    AND created_at >= sqlc.arg(stale_before) AND (locked_until IS NULL OR locked_until <= sqlc.arg(now))
RETURNING publication_id, occurred_at;

-- name: IdempotencyKeyFingerprint :one
SELECT fingerprint FROM idempotency_keys WHERE project = $1 AND key = $2;

-- name: ReleaseIdempotencyKey :exec
-- Only the lock this request wrote: one a later request retook after it expired stays.
UPDATE idempotency_keys SET locked_until = NULL
WHERE project = sqlc.arg(project) AND key = sqlc.arg(key) AND locked_until = sqlc.arg(locked_until);
