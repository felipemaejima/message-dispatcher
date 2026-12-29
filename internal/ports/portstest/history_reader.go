package portstest

import (
	"bytes"
	"cmp"
	"context"
	"slices"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// StoredDelivery is a stored Delivery as the API reads it, plus its Project.
type StoredDelivery struct {
	Project string
	domain.Delivery
}

func (h *History) Publication(_ context.Context, project string, id uuid.UUID, occurredAt *time.Time) (domain.PublicationSummary, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p, err := h.publication(project, id, occurredAt)
	if err != nil {
		return domain.PublicationSummary{}, err
	}
	s := domain.PublicationSummary{PublicationRecord: p, DeliveryCounts: []domain.DeliveryCount{}}
	for _, d := range h.ReadDeliveries {
		if d.Project != project || d.PublicationID != id || !d.OccurredAt.Equal(p.OccurredAt) {
			continue
		}
		i := slices.IndexFunc(s.DeliveryCounts, func(c domain.DeliveryCount) bool { return c.Status == d.Status && c.Reason == d.Reason })
		if i < 0 {
			s.DeliveryCounts = append(s.DeliveryCounts, domain.DeliveryCount{Status: d.Status, Reason: d.Reason})
			i = len(s.DeliveryCounts) - 1
		}
		s.DeliveryCounts[i].Count++
	}
	slices.SortFunc(s.DeliveryCounts, func(x, y domain.DeliveryCount) int {
		return cmp.Or(cmp.Compare(x.Status, y.Status), cmp.Compare(x.Reason, y.Reason))
	})
	return s, nil
}

func (h *History) PublicationDeliveries(_ context.Context, project string, id uuid.UUID, occurredAt *time.Time, after uuid.UUID, limit int) ([]domain.Delivery, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p, err := h.publication(project, id, occurredAt)
	if err != nil {
		return nil, err
	}
	var out []domain.Delivery
	for _, d := range h.ReadDeliveries {
		if d.Project == project && d.PublicationID == id && d.OccurredAt.Equal(p.OccurredAt) && bytes.Compare(d.ID[:], after[:]) > 0 {
			out = append(out, d.Delivery)
		}
	}
	slices.SortFunc(out, func(x, y domain.Delivery) int { return bytes.Compare(x.ID[:], y.ID[:]) })
	return out[:min(limit, len(out))], nil
}

func (h *History) Delivery(_ context.Context, project string, id uuid.UUID, occurredAt *time.Time) (domain.Delivery, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.Err != nil {
		return domain.Delivery{}, h.Err
	}
	var found []domain.Delivery
	for _, d := range h.ReadDeliveries {
		if d.Project == project && d.ID == id && at(occurredAt, d.OccurredAt) {
			found = append(found, d.Delivery)
		}
	}
	return ports.OnlyOne(found, func(d domain.Delivery) time.Time { return d.OccurredAt })
}

// publication is the only stored Publication id of project at occurredAt; the caller holds mu.
func (h *History) publication(project string, id uuid.UUID, occurredAt *time.Time) (domain.PublicationRecord, error) {
	if h.Err != nil {
		return domain.PublicationRecord{}, h.Err
	}
	var found []domain.PublicationRecord
	for _, p := range h.Publications {
		if p.Project == project && p.ID == id && at(occurredAt, p.OccurredAt) {
			found = append(found, p)
		}
	}
	return ports.OnlyOne(found, func(p domain.PublicationRecord) time.Time { return p.OccurredAt })
}

// at says whether a row occurred at stored passes the optional occurredAt.
func at(occurredAt *time.Time, stored time.Time) bool {
	return occurredAt == nil || occurredAt.Equal(stored)
}
