-- name: CreateGroup :exec
INSERT INTO groups (project, key, created_at)
VALUES ($1, $2, $3);

-- name: Group :one
SELECT project, key, created_at
FROM groups
WHERE project = $1 AND key = $2;

-- name: ListGroups :many
-- By the primary key, in byte order: key is COLLATE "C".
SELECT project, key, created_at
FROM groups
WHERE project = sqlc.arg(project) AND key > sqlc.arg(after)
ORDER BY key
LIMIT sqlc.arg(max_rows);

-- name: DeleteGroup :one
-- Its members go with it, by the cascade. Returns the row deleted, the audit's
-- before, as no concurrent write left it.
DELETE FROM groups
WHERE project = $1 AND key = $2
RETURNING project, key, created_at;

-- name: LockGroupKey :one
-- A members call holds it, so the Group cannot be deleted in the middle.
SELECT key
FROM groups
WHERE project = $1 AND key = $2
FOR KEY SHARE;

-- name: LockRecipientKeys :many
-- A members call holds them, so none can be deleted in the middle; a row
-- deleted while it waited is not returned. In byte order, the order it locks.
SELECT external_id
FROM recipients
WHERE project = sqlc.arg(project) AND external_id = ANY(sqlc.arg(external_ids)::text[])
ORDER BY external_id
FOR KEY SHARE;

-- name: AddMembers :many
-- Only the ones that joined come back.
INSERT INTO group_members (project, group_key, external_id)
SELECT sqlc.arg(project), sqlc.arg(group_key), unnest(sqlc.arg(external_ids)::text[])
ON CONFLICT DO NOTHING
RETURNING external_id;

-- name: RemoveMembers :many
-- Only the ones that left come back.
DELETE FROM group_members
WHERE project = sqlc.arg(project) AND group_key = sqlc.arg(group_key) AND external_id = ANY(sqlc.arg(external_ids)::text[])
RETURNING external_id;

-- name: ListMembers :many
-- By the primary key, in byte order: external_id is COLLATE "C".
SELECT external_id
FROM group_members
WHERE project = sqlc.arg(project) AND group_key = sqlc.arg(group_key) AND external_id > sqlc.arg(after)
ORDER BY external_id
LIMIT sqlc.arg(max_rows);

-- name: AudiencePage :many
-- The distinct members of the Groups, but those of exclude, after after, by
-- the primary key: external_id is COLLATE "C".
SELECT DISTINCT external_id
FROM group_members
WHERE project = sqlc.arg(project) AND group_key = ANY(sqlc.arg(group_keys)::text[]) AND external_id > sqlc.arg(after)
  AND external_id <> ALL(sqlc.arg(exclude)::text[])
ORDER BY external_id
LIMIT sqlc.arg(max_rows);
