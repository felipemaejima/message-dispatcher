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
	Action       string // an Action… constant
	ResourceType string // a Resource… constant
	ResourceID   string
	Before       any
	After        any
	OccurredAt   time.Time // the instant of the write, the same After carries
}

// The audit_log's actions, resource types and actor types; later specs add theirs.
const (
	ActionCreate = "create"
	ActionUpdate = "update"
	ActionDelete = "delete"
	ActionRevoke = "revoke"

	ActionAddMembers    = "add_members"
	ActionRemoveMembers = "remove_members"

	ResourceProject    = "project"
	ResourceProjectKey = "project_key"
	ResourceChannel    = "channel"
	ResourceTemplate   = "template"
	ResourceRecipient  = "recipient"
	ResourceGroup      = "group"
	ResourceFlow       = "flow"

	ActorInstanceKey = "instance_key"
	ActorProjectKey  = "project_key"
)

// Actor is the key that made a write.
type Actor struct {
	Type string `json:"type"` // ActorInstanceKey or ActorProjectKey
	ID   string `json:"id"`
}

// ActorOf is the actor of a write made with key k.
func ActorOf(k Key) Actor {
	if k.IsInstanceKey() {
		return Actor{ActorInstanceKey, k.ID}
	}
	return Actor{ActorProjectKey, k.ID}
}

// AuditItem is an audit_log row as GET /v1/audit-log shows it. ID is the
// database's; Before and After are the JSON stored, nil for NULL.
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
