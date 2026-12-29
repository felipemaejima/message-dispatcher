package ports

import (
	"context"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// History stores the outcomes of the Publications: state moves forward in
// place, and a final Delivery or an Attempt past sending never changes again.
type History interface {
	// Deliveries returns, by id, the stored Deliveries among ids of the
	// Publication of project that occurred at occurredAt; an id not stored is absent.
	Deliveries(ctx context.Context, project string, occurredAt time.Time, ids []uuid.UUID) (map[uuid.UUID]domain.DeliveryState, error)
	// Record writes batch in one transaction, all or nothing: the Publication
	// if new, the Deliveries not yet final and the Attempts still sending.
	Record(ctx context.Context, batch domain.HistoryBatch) error
	// Reject stores a Publication the worker dead-lettered.
	Reject(ctx context.Context, rejection domain.RejectedPublication) error
}

// HistoryReader reads the history for the API, always within one Project: one
// function per route.
type HistoryReader interface {
	// RejectedPublications returns up to limit rejections of filter, newest
	// first by (received_at, id), starting after filter.After.
	RejectedPublications(ctx context.Context, filter RejectedFilter, limit int) ([]domain.RejectedPublication, error)
}

// RejectedFilter picks the rejections of Project with From <= received_at < To.
type RejectedFilter struct {
	Project  string
	From, To time.Time
	After    RejectedPosition // (To, math.MaxInt64) on the first page
}

// RejectedPosition is a rejection's place in the order, the keyset of the cursor.
type RejectedPosition struct {
	ReceivedAt time.Time `json:"received_at"`
	ID         int64     `json:"id"`
}
