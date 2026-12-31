package portstest

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Recipients is an in-memory ports.Recipients; not safe for concurrent use but
// for RegisteredRecipients. Audit holds the entries the writes stored; Err, when
// set, fails SaveRecipients and RegisteredRecipients; AddressReads counts the
// RegisteredRecipients calls.
type Recipients struct {
	Stored       []domain.RegisteredRecipient
	Audit        []domain.AuditEntry
	Err          error
	AddressReads atomic.Int32
}

var _ ports.Recipients = (*Recipients)(nil)

func (r *Recipients) CreateRecipient(_ context.Context, recipient domain.RegisteredRecipient, audit domain.AuditEntry) (domain.RegisteredRecipient, error) {
	if r.index(recipient.Project, recipient.ExternalID) >= 0 {
		return domain.RegisteredRecipient{}, ports.ErrAlreadyExists
	}
	r.Stored = append(r.Stored, recipient)
	r.Audit = append(r.Audit, audit)
	return recipient, nil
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
	patched, changed, broken := r.Stored[i].Patched(patch, audit.OccurredAt)
	if broken != nil {
		return domain.RegisteredRecipient{}, broken
	}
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
	audit.Before = r.Stored[i]
	r.Stored = slices.Delete(r.Stored, i, i+1)
	r.Audit = append(r.Audit, audit)
	return nil
}

func (r *Recipients) SaveRecipients(_ context.Context, project string, patches map[string]domain.RecipientPatch, at time.Time) error {
	if r.Err != nil {
		return r.Err
	}
	merged := map[string]domain.RegisteredRecipient{} // all or nothing, as the transaction
	for _, id := range slices.Sorted(maps.Keys(patches)) {
		current := domain.RegisteredRecipient{Project: project, ExternalID: id, Addresses: map[string]string{},
			Attributes: map[string]any{}, CreatedAt: at, UpdatedAt: at}
		if i := r.index(project, id); i >= 0 {
			current = r.Stored[i]
		}
		m, _, broken := current.Patched(patches[id], at)
		if broken != nil {
			return domain.RecipientRefused{ExternalID: id, Errors: broken}
		}
		merged[id] = m
	}
	for _, id := range slices.Sorted(maps.Keys(merged)) {
		if i := r.index(project, id); i >= 0 {
			r.Stored[i] = merged[id]
		} else {
			r.Stored = append(r.Stored, merged[id])
		}
	}
	return nil
}

func (r *Recipients) RegisteredRecipients(_ context.Context, project string, externalIDs []string) (map[string]domain.RegisteredRecipient, error) {
	r.AddressReads.Add(1)
	if r.Err != nil {
		return nil, r.Err
	}
	out := map[string]domain.RegisteredRecipient{}
	for _, id := range externalIDs {
		if i := r.index(project, id); i >= 0 {
			out[id] = r.Stored[i]
		}
	}
	return out, nil
}

func (r *Recipients) index(project, externalID string) int {
	return slices.IndexFunc(r.Stored, func(s domain.RegisteredRecipient) bool { return s.Project == project && s.ExternalID == externalID })
}
