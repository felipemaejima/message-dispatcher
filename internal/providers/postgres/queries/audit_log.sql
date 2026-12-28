-- name: CreateAuditEntry :exec
INSERT INTO audit_log (project, occurred_at, actor_type, actor_id, action, resource_type, resource_id, before, after)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: ListAuditEntries :many
-- Newest first, by the index (project, occurred_at, id). An empty text filter and
-- a NULL actor_id match any. No OR on the keyset, which a generic plan would not
-- simplify: the first page starts after (occurred_to, max bigint).
SELECT id, occurred_at, actor_type, actor_id, action, resource_type, resource_id, before, after
FROM audit_log
WHERE project = sqlc.arg(project)
  AND occurred_at >= sqlc.arg(occurred_from) AND occurred_at < sqlc.arg(occurred_to)
  AND (sqlc.arg(resource_type)::text = '' OR resource_type = sqlc.arg(resource_type))
  AND (sqlc.arg(resource_id)::text = '' OR resource_id = sqlc.arg(resource_id))
  AND (sqlc.narg(actor_id)::uuid IS NULL OR actor_id = sqlc.narg(actor_id))
  AND (occurred_at, id) < (sqlc.arg(after_occurred_at)::timestamptz, sqlc.arg(after_id)::bigint)
ORDER BY occurred_at DESC, id DESC
LIMIT sqlc.arg(max_rows);
