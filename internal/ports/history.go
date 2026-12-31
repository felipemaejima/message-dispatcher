package ports

import (
	"context"
	"slices"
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
	// if new, the Deliveries not yet final, the Attempts still sending and the
	// Flow runs new or moving from blocked to expanded.
	Record(ctx context.Context, batch domain.HistoryBatch) error
	// Reject stores a Publication the worker dead-lettered.
	Reject(ctx context.Context, rejection domain.RejectedPublication) error
	// RecordReport writes the time of report in the column of its type on its
	// Delivery, found by Project, Channel, id and occurred_at, unless filled:
	// recorded when it did, false when it touched no row. Status and
	// updated_at never change.
	RecordReport(ctx context.Context, report domain.ReportRecord) (recorded bool, err error)
}

// HistoryReader reads the history for the API, always within one Project: one
// function per route. In the reads by id, an occurredAt narrows the lookup to
// its partition, and nil looks the id up in all of them: ErrNotFound when the id
// is not stored (in the Project, at occurredAt), AmbiguousID when, without
// occurredAt, it is stored at more than one.
type HistoryReader interface {
	// RejectedPublications returns up to limit rejections of filter, newest
	// first by (received_at, id), starting after filter.After.
	RejectedPublications(ctx context.Context, filter RejectedFilter, limit int) ([]domain.RejectedPublication, error)
	// Publication returns the Publication id with its Deliveries counted and
	// its Flow runs, by Flow key then id.
	Publication(ctx context.Context, project string, id uuid.UUID, occurredAt *time.Time) (domain.PublicationSummary, error)
	// PublicationDeliveries returns up to limit Deliveries of the Publication id,
	// by id, after the id after; the not found and the ambiguous are the Publication's.
	PublicationDeliveries(ctx context.Context, project string, id uuid.UUID, occurredAt *time.Time, after uuid.UUID, limit int) ([]domain.Delivery, error)
	// Delivery returns the Delivery id with its Attempts.
	Delivery(ctx context.Context, project string, id uuid.UUID, occurredAt *time.Time) (domain.Delivery, error)
	// ListDeliveries returns up to limit Deliveries of filter, without their
	// Attempts, newest first by (occurred_at, id), starting after filter.After.
	ListDeliveries(ctx context.Context, filter DeliveryFilter, limit int) ([]domain.Delivery, error)
}

// DeliveryFilter picks the Deliveries of Project with From <= occurred_at < To;
// each other field, when not zero, must equal the Delivery's.
type DeliveryFilter struct {
	Project     string
	From, To    time.Time
	Status      domain.DeliveryStatus
	Reason      domain.DeliveryReason
	Channel     string
	Recipient   string           // the external_id
	Publication *uuid.UUID       // the publication_id
	Flow        string           // the key of the Flow
	After       DeliveryPosition // (To, uuid.Max) on the first page
}

// DeliveryPosition is a Delivery's place in the order, the keyset of the cursor.
type DeliveryPosition struct {
	OccurredAt time.Time `json:"occurred_at"`
	ID         uuid.UUID `json:"id"`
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

// AmbiguousID: the id is stored at more than one occurred_at, its Candidates.
type AmbiguousID struct{ Candidates []time.Time }

func (e AmbiguousID) Error() string { return "id stored at more than one occurred_at" }

// OnlyOne is the only row of found: ErrNotFound without any, AmbiguousID with
// more, the occurred_at of each sorted as the candidates.
func OnlyOne[T any](found []T, occurredAt func(T) time.Time) (T, error) {
	var zero T
	switch len(found) {
	case 0:
		return zero, ErrNotFound
	case 1:
		return found[0], nil
	}
	e := AmbiguousID{}
	for _, f := range found {
		e.Candidates = append(e.Candidates, occurredAt(f))
	}
	slices.SortFunc(e.Candidates, time.Time.Compare)
	return zero, e
}
