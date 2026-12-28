-- name: ListProjects :many
-- By the primary key, in byte order: the column is COLLATE "C".
SELECT slug, created_at
FROM projects
WHERE slug > sqlc.arg(after)
ORDER BY slug
LIMIT sqlc.arg(max_rows);

-- name: CreateProject :exec
INSERT INTO projects (slug, created_at) VALUES ($1, $2);

-- name: ProjectBySlug :one
SELECT slug, created_at FROM projects WHERE slug = $1;
