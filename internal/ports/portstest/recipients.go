package portstest

import (
	"context"
	"slices"
	"strings"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Recipients is an in-memory ports.Recipients; not safe for concurrent use.
// Audit holds the entries the writes stored.
type Recipients struct {
	Stored []domain.RegisteredRecipient
	Audit  []domain.AuditEntry
}

var _ ports.Recipients = (*Recipients)(nil)

func (r *Recipients) CreateRecipient(_ context.Context, recipient domain.RegisteredRecipient, audit domain.AuditEntry) error {
	if r.index(recipient.Project, recipient.ExternalID) >= 0 {
		return ports.ErrAlreadyExists
	}
	r.Stored = append(r.Stored, recipient)
	r.Audit = append(r.Audit, audit)
	return nil
}

func (r *Recipients) Recipient(_ context.Context, project, externalID string) (domain.RegisteredRecipient, error) {
	if i := r.index(project, externalID); i >= 0 {
		return r.Stored[i], nil
	}
	return domain.RegisteredRecipient{}, ports.ErrNotFound
}

func (r *Recipients) ListRecipients(_ context.Context, project, after string, limit int) ([]domain.RegisteredRecipient, error) {
	sorted := slices.SortedFunc(slices.Values(r.Stored), func(a, b domain.RegisteredRecipient) int { return strings.Compare(a.ExternalID, b.ExternalID) })
	var out []domain.RegisteredRecipient
	for _, s := range sorted {
		if s.Project == project && s.ExternalID > after && len(out) < limit {
			out = append(out, s)
		}
	}
	return out, nil
}

func (r *Recipients) PatchRecipient(_ context.Context, project, externalID string, patch domain.RecipientPatch, audit domain.AuditEntry) (domain.RegisteredRecipient, error) {
	i := r.index(project, externalID)
	if i < 0 {
		return domain.RegisteredRecipient{}, ports.ErrNotFound
	}
	patched, changed := r.Stored[i].Patched(patch, audit.OccurredAt)
	if changed {
		audit.Before, audit.After = r.Stored[i], patched
		r.Stored[i] = patched
		r.Audit = append(r.Audit, audit)
	}
	return patched, nil
}

func (r *Recipients) DeleteRecipient(_ context.Context, project, externalID string, audit domain.AuditEntry) error {
	i := r.index(project, externalID)
	if i < 0 {
		return ports.ErrNotFound
	}
	r.Stored = slices.Delete(r.Stored, i, i+1)
	r.Audit = append(r.Audit, audit)
	return nil
}

func (r *Recipients) index(project, externalID string) int {
	return slices.IndexFunc(r.Stored, func(s domain.RegisteredRecipient) bool { return s.Project == project && s.ExternalID == externalID })
}
