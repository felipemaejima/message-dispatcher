package domain

import (
	"encoding/json"
	"time"
)

// AuditEntry is the audit_log row of one write of the management API, which its
// persistence port stores in the write's own transaction. Before and After are
// the resource as JSON would show it, secrets redacted; nil on the side where it
// does not exist (Before of a create).
type AuditEntry struct {
	Project      string // the Project the write is about
	Actor        Actor
	Action       string // create, revoke, update, delete
	ResourceType string // project, project_key, …
	ResourceID   string
	Before       any
	After        any
}

// Actor is the key that made a write.
type Actor struct {
	Type string `json:"type"` // instance_key or project_key
	ID   string `json:"id"`
}

// ActorOf is the actor of a write made with key k.
func ActorOf(k Key) Actor {
	if k.Project == "" {
		return Actor{"instance_key", k.ID}
	}
	return Actor{"project_key", k.ID}
}

// AuditItem is an audit_log row as GET /v1/audit-log shows it. ID and OccurredAt
// are the database's; Before and After are the JSON stored, nil for NULL.
type AuditItem struct {
	ID           int64           `json:"id"`
	OccurredAt   time.Time       `json:"occurred_at"`
	Actor        Actor           `json:"actor"`
	Action       string          `json:"action"`
	ResourceType string          `json:"resource_type"`
	ResourceID   string          `json:"resource_id"`
	Before       json.RawMessage `json:"before"`
	After        json.RawMessage `json:"after"`
}
