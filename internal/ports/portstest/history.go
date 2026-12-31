package portstest

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// History is an in-memory ports.History with the adapter's guards; safe for
// concurrent use. Err, when set, fails every call; Writes counts the Records.
type History struct {
	mu           sync.Mutex
	Publications []domain.PublicationRecord
	Stored       map[uuid.UUID]domain.DeliveryRecord // by Delivery id
	Attempts     map[AttemptKey]domain.AttemptRecord
	Rejected     []domain.RejectedPublication
	FlowRuns     map[uuid.UUID]domain.FlowRun // by id
	Reports      []domain.ReportRecord        // the recorded ones
	// ReadDeliveries are the Deliveries the API reads, with their Attempts.
	// Record does not fill it: Stored, by id alone, cannot hold one id at two occurred_at.
	ReadDeliveries []StoredDelivery
	Writes         int
	Err            error
}

// AttemptKey is an Attempt's key: its Delivery and number.
type AttemptKey struct {
	Delivery uuid.UUID
	Number   int
}

var (
	_ ports.History       = (*History)(nil)
	_ ports.HistoryReader = (*History)(nil)
)

func (h *History) Deliveries(_ context.Context, project string, occurredAt time.Time, ids []uuid.UUID) (map[uuid.UUID]domain.DeliveryState, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.Err != nil {
		return nil, h.Err
	}
	out := map[uuid.UUID]domain.DeliveryState{}
	for _, id := range ids {
		if d, ok := h.Stored[id]; ok && d.Project == project && d.OccurredAt.Equal(occurredAt) {
			out[id] = domain.DeliveryState{Status: d.Status, AttemptCount: d.AttemptCount}
		}
	}
	return out, nil
}

func (h *History) Record(_ context.Context, batch domain.HistoryBatch) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.Err != nil {
		return h.Err
	}
	h.Writes++
	if h.Stored == nil {
		h.Stored, h.Attempts = map[uuid.UUID]domain.DeliveryRecord{}, map[AttemptKey]domain.AttemptRecord{}
	}
	if p := batch.Publication; p != nil && !slices.ContainsFunc(h.Publications, func(q domain.PublicationRecord) bool {
		return q.Project == p.Project && q.ID == p.ID && q.OccurredAt.Equal(p.OccurredAt)
	}) {
		h.Publications = append(h.Publications, *p)
	}
	if h.FlowRuns == nil {
		h.FlowRuns = map[uuid.UUID]domain.FlowRun{}
	}
	for _, r := range batch.FlowRuns {
		if old, ok := h.FlowRuns[r.ID]; !ok || old.Status == domain.FlowRunBlocked && r.Status == domain.FlowRunExpanded {
			h.FlowRuns[r.ID] = r
		}
	}
	for _, d := range batch.Deliveries {
		if old, ok := h.Stored[d.ID]; ok {
			if old.Status.Final() {
				continue
			}
			if d.Address == "" {
				d.Address = old.Address
			}
		}
		h.Stored[d.ID] = d
	}
	for _, a := range batch.Attempts {
		key := AttemptKey{a.DeliveryID, a.Number}
		if old, ok := h.Attempts[key]; ok && old.Result != domain.ResultSending {
			continue
		}
		h.Attempts[key] = a
	}
	return nil
}

func (h *History) Reject(_ context.Context, rejection domain.RejectedPublication) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.Err != nil {
		return h.Err
	}
	h.Rejected = append(h.Rejected, rejection)
	return nil
}

// RecordReport records report when a Delivery of Stored matches its Project,
// Channel, id and occurred_at and has no report of its type yet.
func (h *History) RecordReport(_ context.Context, report domain.ReportRecord) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.Err != nil {
		return false, h.Err
	}
	d, ok := h.Stored[report.DeliveryID]
	if !ok || d.Project != report.Project || d.Channel != report.Channel || !d.OccurredAt.Equal(report.OccurredAt) ||
		slices.ContainsFunc(h.Reports, func(r domain.ReportRecord) bool { return r.DeliveryID == report.DeliveryID && r.Type == report.Type }) {
		return false, nil
	}
	h.Reports = append(h.Reports, report)
	return true, nil
}

func (h *History) RejectedPublications(_ context.Context, f ports.RejectedFilter, limit int) ([]domain.RejectedPublication, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.Err != nil {
		return nil, h.Err
	}
	newestFirst := func(x, y domain.RejectedPublication) int {
		return cmp.Or(y.ReceivedAt.Compare(x.ReceivedAt), cmp.Compare(y.ID, x.ID))
	}
	after := domain.RejectedPublication{ID: f.After.ID, ReceivedAt: f.After.ReceivedAt}
	var out []domain.RejectedPublication
	for _, r := range h.Rejected {
		if r.Project == f.Project && !r.ReceivedAt.Before(f.From) && r.ReceivedAt.Before(f.To) && newestFirst(r, after) > 0 {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, newestFirst)
	return out[:min(limit, len(out))], nil
}
