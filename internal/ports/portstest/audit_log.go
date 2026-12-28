package portstest

import (
	"cmp"
	"context"
	"slices"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// AuditRow is a stored audit_log row: what is listed plus its Project.
type AuditRow struct {
	Project string
	domain.AuditItem
}

// AuditLog is an in-memory ports.AuditLog; not safe for concurrent use.
type AuditLog struct{ Stored []AuditRow }

var _ ports.AuditLog = (*AuditLog)(nil)

func (a *AuditLog) ListAuditEntries(_ context.Context, f ports.AuditFilter, limit int) ([]domain.AuditItem, error) {
	var out []domain.AuditItem
	for _, r := range a.Stored {
		if r.Project == f.Project && !r.OccurredAt.Before(f.From) && r.OccurredAt.Before(f.To) &&
			match(f.ResourceType, r.ResourceType) && match(f.ResourceID, r.ResourceID) && match(f.ActorID, r.Actor.ID) {
			out = append(out, r.AuditItem)
		}
	}
	newestFirst := func(x, y domain.AuditItem) int {
		return cmp.Or(y.OccurredAt.Compare(x.OccurredAt), cmp.Compare(y.ID, x.ID))
	}
	slices.SortFunc(out, newestFirst)
	if f.After.ID != 0 {
		after := domain.AuditItem{ID: f.After.ID, OccurredAt: f.After.OccurredAt}
		out = slices.DeleteFunc(out, func(i domain.AuditItem) bool { return newestFirst(i, after) <= 0 })
	}
	return out[:min(limit, len(out))], nil
}

// match is whether value passes filter, where an empty filter passes any.
func match(filter, value string) bool { return filter == "" || filter == value }
