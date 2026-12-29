package postgres

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// recorded writes first and then its outcome, failing the test on an error.
func recorded(t *testing.T, history *History, batches ...domain.HistoryBatch) {
	t.Helper()
	for _, b := range batches {
		if err := history.Record(context.Background(), b); err != nil {
			t.Fatalf("erro gravando: %v", err)
		}
	}
}

// republished is first published again at occurredAt: same ids, other partition key.
func republished(first domain.HistoryBatch, occurredAt time.Time) domain.HistoryBatch {
	p, d, a := *first.Publication, first.Deliveries[0], first.Attempts[0]
	p.OccurredAt, d.OccurredAt, a.OccurredAt = occurredAt, occurredAt, occurredAt
	return domain.HistoryBatch{Publication: &p, Deliveries: []domain.DeliveryRecord{d}, Attempts: []domain.AttemptRecord{a}}
}

func TestIntegratedSystemReadsItsPublicationWithTheDeliveriesCountedOnlyInItsProject(t *testing.T) {
	history, _ := historyOn(t)
	ctx := context.Background()
	occurredAt := time.Now().UTC().Truncate(time.Microsecond)
	first := firstTouch(occurredAt)
	skipped := first.Deliveries[0]
	skipped.ID, skipped.Status, skipped.Reason, skipped.Address = uuid.New(), domain.StatusSkipped, domain.MissingAddress, ""
	first.Deliveries = append(first.Deliveries, skipped)
	recorded(t, history, first, outcome(first, domain.StatusSent, "", domain.ResultSucceeded, ""))
	id := first.Publication.ID

	for _, at := range []*time.Time{&occurredAt, nil} {
		got, err := history.Publication(ctx, "acme", id, at)
		want := []domain.DeliveryCount{{Status: domain.StatusSent, Count: 1}, {Status: domain.StatusSkipped, Reason: domain.MissingAddress, Count: 1}}
		if err != nil || got.ID != id || !got.OccurredAt.Equal(occurredAt) || got.Type != "direct_message" || got.RecipientCount != 1 ||
			!got.ReceivedAt.Equal(first.Publication.ReceivedAt) || !slices.Equal(got.DeliveryCounts, want) {
			t.Errorf("occurred_at %v: leu %+v (%v), quer a Publication com %v", at, got, err, want)
		}
	}
	if _, err := history.Publication(ctx, "globex", id, nil); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("de outro Project: erro %v, quer ErrNotFound", err)
	}
	other := occurredAt.Add(time.Microsecond)
	if _, err := history.Publication(ctx, "acme", id, &other); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("com outro occurred_at: erro %v, quer ErrNotFound", err)
	}
}

func TestIntegratedSystemAskingForAnIdPublishedAtTwoTimesGetsBothCandidatesFromEveryRead(t *testing.T) {
	history, _ := historyOn(t)
	ctx := context.Background()
	occurredAt := time.Now().UTC().Truncate(time.Microsecond)
	earlier := occurredAt.Add(-time.Hour)
	first := firstTouch(occurredAt)
	recorded(t, history, first, republished(first, earlier))
	id, delivery := first.Publication.ID, first.Deliveries[0].ID
	want := []time.Time{earlier, occurredAt}

	_, errPublication := history.Publication(ctx, "acme", id, nil)
	_, errDeliveries := history.PublicationDeliveries(ctx, "acme", id, nil, uuid.UUID{}, 10)
	_, errDelivery := history.Delivery(ctx, "acme", delivery, nil)

	for name, err := range map[string]error{"Publication": errPublication, "PublicationDeliveries": errDeliveries, "Delivery": errDelivery} {
		var ambiguous ports.AmbiguousID
		if !errors.As(err, &ambiguous) || !slices.EqualFunc(ambiguous.Candidates, want, time.Time.Equal) {
			t.Errorf("%s: erro %v, quer AmbiguousID com %v", name, err, want)
		}
	}
	if d, err := history.Delivery(ctx, "acme", delivery, &earlier); err != nil || !d.OccurredAt.Equal(earlier) {
		t.Errorf("com o occurred_at: leu %+v (%v), quer a Delivery de %v", d, err, earlier)
	}
}

func TestIntegratedSystemWalksTheDeliveriesOfItsPublicationById(t *testing.T) {
	history, _ := historyOn(t)
	ctx := context.Background()
	occurredAt := time.Now().UTC().Truncate(time.Microsecond)
	first := firstTouch(occurredAt)
	for range 2 {
		d := first.Deliveries[0]
		d.ID = uuid.New()
		first.Deliveries = append(first.Deliveries, d)
	}
	recorded(t, history, first)
	id := first.Publication.ID
	var ids []uuid.UUID
	for _, d := range first.Deliveries {
		ids = append(ids, d.ID)
	}
	slices.SortFunc(ids, func(x, y uuid.UUID) int { return bytes.Compare(x[:], y[:]) })

	page, err := history.PublicationDeliveries(ctx, "acme", id, nil, uuid.UUID{}, 2)
	if err != nil || len(page) != 2 || page[0].ID != ids[0] || page[1].ID != ids[1] {
		t.Fatalf("primeira página %+v (%v), quer %v", page, err, ids[:2])
	}
	if d := page[0]; d.PublicationID != id || !d.OccurredAt.Equal(occurredAt) || d.Channel != "email" || d.RecipientExternalID != "u1" ||
		d.Address != "a@b.com" || d.Status != domain.StatusSending || d.Reason != "" || d.CreatedAt.IsZero() || d.UpdatedAt.IsZero() {
		t.Errorf("Delivery lida %+v, quer a gravada", d)
	}
	page, err = history.PublicationDeliveries(ctx, "acme", id, &occurredAt, ids[1], 2)
	if err != nil || len(page) != 1 || page[0].ID != ids[2] {
		t.Errorf("segunda página %+v (%v), quer %v", page, err, ids[2:])
	}
	if _, err := history.PublicationDeliveries(ctx, "globex", id, nil, uuid.UUID{}, 2); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("de outro Project: erro %v, quer ErrNotFound", err)
	}
}

func TestIntegratedSystemReadsADeliveryWithItsAttemptsOnlyInItsProject(t *testing.T) {
	history, _ := historyOn(t)
	ctx := context.Background()
	occurredAt := time.Now().UTC().Truncate(time.Microsecond)
	first := firstTouch(occurredAt)
	failed := outcome(first, domain.StatusSending, "", "transient", "down")
	failed.Attempts[0].HTTPStatus, failed.Attempts[0].ProviderCode = 503, "unavailable"
	second := first.Attempts[0]
	second.Number, second.StartedAt = 2, second.StartedAt.Add(time.Second)
	failed.Attempts = append(failed.Attempts, second)
	recorded(t, history, first, failed)
	id := first.Deliveries[0].ID

	got, err := history.Delivery(ctx, "acme", id, nil)

	want := []domain.AttemptRecord{
		{DeliveryID: id, OccurredAt: occurredAt, Number: 1, StartedAt: first.Attempts[0].StartedAt, Duration: 120 * time.Millisecond,
			Result: "transient", Provider: "fake", HTTPStatus: 503, ProviderCode: "unavailable", Error: "down"},
		{DeliveryID: id, OccurredAt: occurredAt, Number: 2, StartedAt: second.StartedAt, Result: domain.ResultSending, Provider: "fake"},
	}
	if err != nil || got.ID != id || got.Status != domain.StatusSending || len(got.Attempts) != 2 {
		t.Fatalf("leu %+v (%v), quer a Delivery com 2 Attempts", got, err)
	}
	for i, a := range got.Attempts {
		w := want[i]
		if a.Number != w.Number || !a.StartedAt.Equal(w.StartedAt) || a.Duration != w.Duration || a.Result != w.Result || a.Provider != w.Provider ||
			a.ProviderMessageID != w.ProviderMessageID || a.HTTPStatus != w.HTTPStatus || a.ProviderCode != w.ProviderCode || a.Error != w.Error {
			t.Errorf("Attempt %d lida %+v, quer %+v", i+1, a, w)
		}
	}
	if _, err := history.Delivery(ctx, "globex", id, nil); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("de outro Project: erro %v, quer ErrNotFound", err)
	}
}
