-- name: LockLiveTemplate :one
-- A Flow's write holds it: the DELETE of the Template (FOR UPDATE) waits for
-- this transaction, then finds the Flow; a Template deleted while it waited is
-- not returned.
SELECT id
FROM templates
WHERE project = $1 AND key = $2 AND deleted_at IS NULL
FOR KEY SHARE;

-- name: LockGroupKeys :many
-- A Flow's write holds them, so the DELETE of a Group waits for this
-- transaction, then fails on flow_groups' RESTRICT. In byte order, the order it locks.
SELECT key
FROM groups
WHERE project = sqlc.arg(project) AND key = ANY(sqlc.arg(keys)::text[])
ORDER BY key
FOR KEY SHARE;

-- name: CreateFlow :one
INSERT INTO flows (project, key, event, template_id, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $5)
RETURNING id;

-- name: AddFlowGroups :exec
INSERT INTO flow_groups (flow_id, project, group_key)
SELECT sqlc.arg(flow_id), sqlc.arg(project), unnest(sqlc.arg(group_keys)::text[]);

-- name: DeleteFlowGroups :exec
DELETE FROM flow_groups WHERE flow_id = $1;

-- name: LockFlow :one
-- A PATCH or DELETE holds it, so concurrent ones apply in turn. No join: after
-- the wait, a joined row would still come from the snapshot before it.
SELECT id
FROM flows
WHERE project = $1 AND key = $2
FOR UPDATE;

-- name: UpdateFlow :exec
UPDATE flows SET event = $2, template_id = $3, updated_at = $4 WHERE id = $1;

-- name: DeleteFlow :exec
-- Its flow_groups go with it, by the cascade.
DELETE FROM flows WHERE id = $1;

-- name: ListFlows :many
-- By the unique index, in byte order: key is COLLATE "C". A cited Template is
-- never deleted, so the join finds the live one.
-- ponytail: subquery de Groups por linha; um join agregado se a página de 500 pesar.
SELECT f.key, f.event, t.key AS template, f.created_at, f.updated_at,
       array(SELECT g.group_key FROM flow_groups g WHERE g.flow_id = f.id ORDER BY g.group_key)::text[] AS groups
FROM flows f
JOIN templates t ON t.id = f.template_id
WHERE f.project = sqlc.arg(project) AND f.key > sqlc.arg(after)
ORDER BY f.key
LIMIT sqlc.arg(max_rows);

-- name: Flow :one
SELECT f.key, f.event, t.key AS template, f.created_at, f.updated_at,
       array(SELECT g.group_key FROM flow_groups g WHERE g.flow_id = f.id ORDER BY g.group_key)::text[] AS groups
FROM flows f
JOIN templates t ON t.id = f.template_id
WHERE f.project = $1 AND f.key = $2;

-- name: FlowsCitingTemplate :many
SELECT key
FROM flows
WHERE project = $1 AND template_id = $2
ORDER BY key;

-- name: FlowsCitingGroup :many
SELECT f.key
FROM flow_groups g
JOIN flows f ON f.id = g.flow_id
WHERE g.project = $1 AND g.group_key = $2
ORDER BY f.key;

-- name: EventFlows :many
-- By flows_project_event. A cited Template is never deleted, so the join finds
-- the live one and its current version.
SELECT f.id, f.key, v.key AS template_key, v.version AS template_version, v.required,
       array(SELECT g.group_key FROM flow_groups g WHERE g.flow_id = f.id ORDER BY g.group_key)::text[] AS groups
FROM flows f
JOIN templates t ON t.id = f.template_id
JOIN template_versions v ON v.project = t.project AND v.key = t.key AND v.version = t.current_version
WHERE f.project = $1 AND f.event = $2
ORDER BY f.key;

-- name: FlowExists :one
-- By the primary key: a lot checks its Flow's incarnation.
SELECT EXISTS (SELECT 1 FROM flows WHERE project = $1 AND id = $2);
