package ports

import (
	"context"
	"slices"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// HistoryReader reads the history for the API, one function per route, always
// within project. An occurredAt narrows the lookup to its partition; nil looks
// the id up in all of them. Each returns ErrNotFound when the id is not stored
// (in project, at occurredAt), and AmbiguousID when, without occurredAt, it is
// stored at more than one.
type HistoryReader interface {
	// Publication returns the Publication id with its Deliveries counted.
	Publication(ctx context.Context, project string, id uuid.UUID, occurredAt *time.Time) (domain.PublicationSummary, error)
	// PublicationDeliveries returns up to limit Deliveries of the Publication id,
	// by id, after the id after; the not found and the ambiguous are the Publication's.
	PublicationDeliveries(ctx context.Context, project string, id uuid.UUID, occurredAt *time.Time, after uuid.UUID, limit int) ([]domain.Delivery, error)
	// Delivery returns the Delivery id with its Attempts.
	Delivery(ctx context.Context, project string, id uuid.UUID, occurredAt *time.Time) (domain.Delivery, error)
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
