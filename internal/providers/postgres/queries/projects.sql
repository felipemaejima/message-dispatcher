-- name: ListProjects :many
-- COLLATE "C": byte order, the cursor's order, whatever the database's collation.
-- ponytail: sorts without the primary key index; an index on (slug COLLATE "C") if Projects reach the thousands.
SELECT slug, created_at
FROM projects
WHERE slug COLLATE "C" > sqlc.arg(after)
ORDER BY slug COLLATE "C"
LIMIT sqlc.arg(max_rows);

-- name: CreateProject :exec
INSERT INTO projects (slug, created_at) VALUES ($1, $2);

-- name: ProjectBySlug :one
SELECT slug, created_at FROM projects WHERE slug = $1;
