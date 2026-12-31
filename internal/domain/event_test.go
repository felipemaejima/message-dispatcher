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
	p, err := ParsePublication(event(t, func(m map[string]any) { m["type"] = "notice" }))
	var r *Rejection
	if !errors.As(err, &r) || r.Reason != ReasonUnknownType || p.(Envelope).Project != "acme" {
		t.Errorf("notice: got %+v, %v, want unknown_type with the envelope", p, err)
	}
}

func TestWorkerCapsAt1MiBOnlyThePublicationsOfTheContractAndTakesALargerFlowBatch(t *testing.T) {
	b := FlowBatch{Envelope: Envelope{Project: "acme", ID: uuid.New(), OccurredAt: time.Now().UTC().Truncate(time.Microsecond)},
		Name: "order.paid", Data: map[string]any{"pad": strings.Repeat("x", MaxPublicationSize)},
		Flow: FlowRef{ID: 1, Key: "f"}, Template: TemplateRef{Key: "t", Version: 1}, Page: 1, Recipients: []Recipient{{ExternalID: "u7"}}}
	if p, err := ParsePublication(b.Encode()); err != nil || p.(FlowBatch).Recipients[0].ExternalID != "u7" {
		t.Errorf("flow_batch over 1 MiB: got %T, %v, want it read", p, err)
	}
	pad := strings.Repeat("x", MaxPublicationSize)
	for name, c := range map[string]struct {
		body []byte
		want Reason
	}{
		"event":          {event(t, func(m map[string]any) { m["data"] = map[string]any{"pad": pad} }), ReasonTooLarge},
		"direct_message": {directMessage(t, func(m map[string]any) { m["pad"] = pad }), ReasonTooLarge},
		"not an object":  {[]byte(`"` + pad + `"`), ReasonMalformed},
	} {
		p, err := ParsePublication(c.body)
		var r *Rejection
		if !errors.As(err, &r) || r.Reason != c.want || p.(Envelope).Project != "" {
			t.Errorf("%s over 1 MiB: got %+v, %v, want %s without the envelope", name, p, err, c.want)
		}
	}
}

func TestWorkerDeadLettersAnEventOver1MiBWithoutDecodingItWhole(t *testing.T) {
	small := make([]any, MaxPublicationSize/2) // over 1 MiB of small values: decoding them whole costs one allocation each
	for i := range small {
		small[i] = 1
	}
	body := event(t, func(m map[string]any) { m["data"] = map[string]any{"pad": small} })

	allocs := testing.AllocsPerRun(5, func() {
		var r *Rejection
		if _, err := ParsePublication(body); !errors.As(err, &r) || r.Reason != ReasonTooLarge {
			t.Fatalf("got %v, want too_large", err)
		}
	})

	if allocs > 1000 {
		t.Errorf("%.0f allocations for %d values, want the type read without the rest", allocs, len(small))
	}
}

func TestWorkerReadsTheTypeOfABodyOver1MiBAsTheFullReadDoes(t *testing.T) {
	pad := `"` + strings.Repeat("x", MaxPublicationSize) + `"`
	envelope := `"version":2,"project":"acme","id":"0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b","occurred_at":"2026-12-27T14:03:00Z","pad":` + pad
	for name, c := range map[string]struct {
		body string
		want Reason
	}{
		"escaped type":           {`{"type":"\u0065vent",` + envelope + `}`, ReasonTooLarge},
		"last of repeated types": {`{"type":"flow_batch",` + envelope + `,"type":"direct_message"}`, ReasonTooLarge},
		"capitalised key":        {`{"Type":"event",` + envelope + `}`, ReasonUnknownType},
		"numeric type":           {`{"type":1,` + envelope + `}`, ReasonUnknownType},
		"unknown type":           {`{"type":"notice",` + envelope + `}`, ReasonUnknownType},
		"trailing data":          {`{"type":"event",` + envelope + `} {}`, ReasonMalformed},
	} {
		_, err := ParsePublication([]byte(c.body))
		var r *Rejection
		if !errors.As(err, &r) || r.Reason != c.want {
			t.Errorf("%s: got %v, want %s", name, err, c.want)
		}
	}
}

func TestFlowBatchTheExpansionEmitsReadsBackAsItWasMade(t *testing.T) {
	b := FlowBatch{
		Envelope: Envelope{Project: "acme", ID: uuid.MustParse("0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b"),
			OccurredAt: time.Date(2026, 12, 27, 17, 3, 0, 123456000, time.UTC)},
		Name: "order.paid", Data: map[string]any{"order_id": json.Number("12345678901234567890"), "html": "<b>"},
		Flow: FlowRef{ID: 42, Key: "receipts"}, Template: TemplateRef{Key: "receipt", Version: 3}, Page: 0,
		Recipients: []Recipient{{ExternalID: "u1", Addresses: map[string]string{"email": "a@b.com"}, Attributes: map[string]any{"plan": "pro"}},
			{Addresses: map[string]string{"sms": "+55"}}},
	}

	body := b.Encode()
	got, err := ParseFlowBatch(body)

	if err != nil || !reflect.DeepEqual(got, b) {
		t.Errorf("got %+v, %v, want %+v", got, err, b)
	}
	if !strings.Contains(string(body), `"<b>"`) || strings.Contains(string(body), "save") {
		t.Errorf("body %s, want the HTML unescaped and no save", body)
	}
}

func TestFlowBatchOver1MiBIsStillAFlowBatch(t *testing.T) {
	b := FlowBatch{Envelope: Envelope{Project: "acme", ID: uuid.New(), OccurredAt: time.Now().UTC().Truncate(time.Microsecond)},
		Name: "order.paid", Data: map[string]any{"pad": strings.Repeat("x", MaxPublicationSize)},
		Flow: FlowRef{ID: 1, Key: "f"}, Template: TemplateRef{Key: "t", Version: 1}, Page: 1, Recipients: []Recipient{{ExternalID: "u7"}}}

	if _, err := ParseFlowBatch(b.Encode()); err != nil {
		t.Errorf("refused %v", err)
	}
}

func TestForgedFlowBatchIsRefusedAtEachBrokenField(t *testing.T) {
	body := event(t, func(m map[string]any) {
		m["type"] = "flow_batch"
		m["flow"] = map[string]any{"id": 0, "key": "Receipts"}
		m["template"] = map[string]any{"key": "receipt", "version": 1.5}
		m["page"] = -1
		m["recipients"] = []any{}
	})

	_, err := ParseFlowBatch(body)

	var r *Rejection
	want := FieldErrors{{Field: "flow.id", Rule: "min"}, {Field: "flow.key", Rule: "pattern"}, {Field: "template.version", Rule: "type"},
		{Field: "page", Rule: "min"}, {Field: "recipients", Rule: "min"}}
	if !errors.As(err, &r) || r.Reason != ReasonInvalid || !reflect.DeepEqual(r.Errors, want) {
		t.Errorf("got %v, want invalid %v", err, want)
	}
}
