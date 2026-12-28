package ports

import (
	"context"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// AuditLog reads the audit_log; each write's own port stores its row.
type AuditLog interface {
	// ListAuditEntries returns up to limit rows of filter, newest first by
	// (occurred_at, id), starting after filter.After.
	ListAuditEntries(ctx context.Context, filter AuditFilter, limit int) ([]domain.AuditItem, error)
}

// AuditFilter picks the rows of Project with From <= occurred_at < To; an empty
// ResourceType, ResourceID or ActorID matches any.
type AuditFilter struct {
	Project                           string
	From, To                          time.Time
	ResourceType, ResourceID, ActorID string
	After                             AuditPosition // (To, math.MaxInt64) on the first page
}

// AuditPosition is a row's place in the order, the keyset of the cursor.
type AuditPosition struct {
	OccurredAt time.Time `json:"occurred_at"`
	ID         int64     `json:"id"`
}
