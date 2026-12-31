package domain

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
	"uuid"
)

// event is a valid Event as the system publishes it to the queue, with change
// applied to its decoded form.
func event(t *testing.T, change func(m map[string]any)) []byte {
	t.Helper()
	m := map[string]any{
		"version": 2, "type": "event", "project": "acme",
		"id": "0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b", "occurred_at": "2026-12-27T14:03:00.123456789-03:00",
		"name": "order.paid", "data": map[string]any{"order_id": 123},
		"to": []any{map[string]any{"external_id": "u1", "addresses": map[string]any{"email": "a@b.com"}, "save": true}},
	}
	if change != nil {
		change(m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// eventRejection is the reason and errors ParseEvent refused body with.
func eventRejection(t *testing.T, body []byte) (Reason, FieldErrors) {
	t.Helper()
	_, err := ParseEvent(body)
	var r *Rejection
	if !errors.As(err, &r) {
		t.Fatalf("got %v, want a *Rejection", err)
	}
	return r.Reason, r.Errors
}

func TestSystemPublishingAValidEventHasItReadWithEveryDigitOfItsData(t *testing.T) {
	got, err := ParseEvent(event(t, nil))

	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	want := Event{
		Envelope: Envelope{Project: "acme", ID: uuid.MustParse("0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b"),
			OccurredAt: time.Date(2026, 12, 27, 17, 3, 0, 123456000, time.UTC)},
		Name: "order.paid", Data: map[string]any{"order_id": json.Number("123")},
		To: []Recipient{{ExternalID: "u1", Addresses: map[string]string{"email": "a@b.com"}, Save: true}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestSystemPublishingAnEventWithoutDataNorToHasItReadWithEmptyDataAndNoRecipient(t *testing.T) {
	got, err := ParseEvent(event(t, func(m map[string]any) { delete(m, "data"); m["to"] = []any{} }))
	if err != nil || got.Data == nil || len(got.Data) != 0 || len(got.To) != 0 {
		t.Errorf("got %+v, %v, want data {} and no Recipient", got, err)
	}
	if _, err := ParseEvent(event(t, func(m map[string]any) { delete(m, "to") })); err != nil {
		t.Errorf("without to: refused %v", err)
	}
}

func TestSystemPublishingAnInvalidEventSeesEveryBrokenFieldAtOnce(t *testing.T) {
	cases := map[string]struct {
		change func(m map[string]any)
		want   FieldErrors
	}{
		"name out of the rule": {func(m map[string]any) { m["name"] = "Order.Paid" }, FieldErrors{{Field: "name", Rule: "pattern"}}},
		"name absent":          {func(m map[string]any) { delete(m, "name") }, FieldErrors{{Field: "name", Rule: "required"}}},
		"data not an object":   {func(m map[string]any) { m["data"] = []any{1} }, FieldErrors{{Field: "data", Rule: "type"}}},
		"data over 1000 items": {func(m map[string]any) { m["data"] = map[string]any{"items": make([]any, 1001)} },
			FieldErrors{{Field: "data.items", Rule: "too_many_items"}}},
		"to over 1000": {func(m map[string]any) {
			to := make([]any, 1001)
			for i := range to {
				to[i] = map[string]any{"addresses": map[string]any{"email": "a@b.com"}}
			}
			m["to"] = to
		}, FieldErrors{{Field: "to", Rule: "max"}}},
		"external_id repeated": {func(m map[string]any) {
			m["to"] = []any{map[string]any{"external_id": "u1"}, map[string]any{"external_id": "u1"}}
		}, FieldErrors{{Field: "to[1].external_id", Rule: "unique"}}},
		"attributes over 1000 items": {func(m map[string]any) {
			m["to"] = []any{map[string]any{"external_id": "u1", "attributes": map[string]any{"tags": make([]any, 1001)}}}
		}, FieldErrors{{Field: "to[0].attributes.tags", Rule: "too_many_items"}}},
	}
	for name, c := range cases {
		reason, errs := eventRejection(t, event(t, c.change))
		if reason != ReasonInvalid || !reflect.DeepEqual(errs, c.want) {
			t.Errorf("%s: %s %v, want invalid %v", name, reason, errs, c.want)
		}
	}
}

func TestSystemPublishingAnEventOver1MiBHasItDeadLetteredAsTooLarge(t *testing.T) {
	body := event(t, func(m map[string]any) { m["data"] = map[string]any{"pad": strings.Repeat("x", MaxPublicationSize)} })

	if reason, _ := eventRejection(t, body); reason != ReasonTooLarge {
		t.Errorf("reason %q, want too_large", reason)
	}
}

func TestWorkerReadsEachPublicationByItsTypeAndKeepsTheEnvelopeOfOneItRefuses(t *testing.T) {
	if p, err := ParsePublication(event(t, nil)); err != nil || p.(Event).Name != "order.paid" {
		t.Errorf("event: got %+v, %v", p, err)
	}
	if p, err := ParsePublication(directMessage(t, nil)); err != nil || len(p.(DirectMessage).To) != 1 {
		t.Errorf("direct_message: got %+v, %v", p, err)
	}
	p, err := ParsePublication(event(t, func(m map[string]any) { m["type"] = "flow_batch" }))
	var r *Rejection
	if !errors.As(err, &r) || r.Reason != ReasonUnknownType || p.(Envelope).Project != "acme" {
		t.Errorf("flow_batch: got %+v, %v, want unknown_type with the envelope", p, err)
	}
}
