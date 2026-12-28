-- name: CreateAuditEntry :exec
INSERT INTO audit_log (project, actor_type, actor_id, action, resource_type, resource_id, before, after)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);
