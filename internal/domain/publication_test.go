package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"uuid"
)

// directMessage is a valid Direct message as the system publishes it to the
// queue, with change applied to its decoded form.
func directMessage(t *testing.T, change func(m map[string]any)) []byte {
	t.Helper()
	m := map[string]any{
		"version": 2, "type": "direct_message", "project": "acme",
		"id": "0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b", "occurred_at": "2026-12-27T14:03:00.123456789-03:00",
		"content": map[string]any{"email": map[string]any{"subject": "Oi", "html": "<p>x</p>"}},
		"to":      []any{map[string]any{"external_id": "u1", "addresses": map[string]any{"email": "a@b.com"}}},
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

// rejection is the reason and errors ParseDirectMessage refused body with.
func rejection(t *testing.T, body []byte) (Reason, FieldErrors) {
	t.Helper()
	_, err := ParseDirectMessage(body)
	var r *Rejection
	if !errors.As(err, &r) {
		t.Fatalf("got %v, want a *Rejection", err)
	}
	return r.Reason, r.Errors
}

func TestSystemPublishingAValidDirectMessageHasItReadWithOccurredAtInMicroseconds(t *testing.T) {
	got, err := ParseDirectMessage(directMessage(t, nil))

	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	want := DirectMessage{
		Envelope: Envelope{Project: "acme", ID: uuid.MustParse("0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b"),
			OccurredAt: time.Date(2026, 12, 27, 17, 3, 0, 123456000, time.UTC)},
		Content: map[string]map[string]any{"email": {"subject": "Oi", "html": "<p>x</p>"}},
		To:      []Recipient{{ExternalID: "u1", Addresses: map[string]string{"email": "a@b.com"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestSystemPublishingSomethingOtherThanAJSONObjectHasItDeadLetteredAsMalformed(t *testing.T) {
	for _, body := range []string{"", "{", "[]", "null", `"x"`, "{} {}"} {
		if reason, _ := rejection(t, []byte(body)); reason != ReasonMalformed {
			t.Errorf("%q: reason %q, want malformed", body, reason)
		}
	}
}

func TestSystemPublishingMoreThan1MiBHasItDeadLetteredAsTooLarge(t *testing.T) {
	body := directMessage(t, func(m map[string]any) { m["pad"] = strings.Repeat("x", MaxPublicationSize) })

	if reason, _ := rejection(t, body); reason != ReasonTooLarge {
		t.Errorf("reason %q, want too_large", reason)
	}
}

func TestSystemPublishingWithoutVersion2HasItDeadLetteredAsUnsupportedVersion(t *testing.T) {
	for _, version := range []any{nil, 1, "2", 2.5} {
		body := directMessage(t, func(m map[string]any) { m["version"] = version })
		if version == nil {
			body = directMessage(t, func(m map[string]any) { delete(m, "version") })
		}
		if reason, _ := rejection(t, body); reason != ReasonUnsupportedVersion {
			t.Errorf("version %v: reason %q, want unsupported_version", version, reason)
		}
	}
	v1 := `{"channel":"resend","message":{"to":["a@b.com"],"subject":"Oi","body":"x"}}`
	if reason, _ := rejection(t, []byte(v1)); reason != ReasonUnsupportedVersion {
		t.Errorf("v1 payload: reason %q, want unsupported_version", reason)
	}
}

func TestSystemPublishingATypeTheWorkerDoesNotHandleHasItDeadLetteredAsUnknownType(t *testing.T) {
	for _, typ := range []any{nil, "event", 1} {
		body := directMessage(t, func(m map[string]any) { m["type"] = typ })
		if reason, _ := rejection(t, body); reason != ReasonUnknownType {
			t.Errorf("type %v: reason %q, want unknown_type", typ, reason)
		}
	}
}

func TestSystemPublishingAnInvalidDirectMessageSeesEveryBrokenFieldAtOnce(t *testing.T) {
	body := directMessage(t, func(m map[string]any) {
		m["project"] = "Acme"
		m["id"] = "not-a-uuid"
		m["occurred_at"] = "yesterday"
		m["content"] = map[string]any{"a_b": map[string]any{}, "X": "text"}
		m["to"] = []any{
			map[string]any{"external_id": strings.Repeat("é", 256)},
			map[string]any{"external_id": "a\x07b", "addresses": map[string]any{"E-mail": "a@b.com", "sms": "", "push": "a\x00b"}},
			map[string]any{"addresses": map[string]any{"email": "a@b.com"}, "save": true, "attributes": "x"},
			map[string]any{"external_id": "u1"},
			map[string]any{"external_id": "u1", "save": "yes"},
			map[string]any{},
			"u3",
		}
	})

	reason, errs := rejection(t, body)

	want := FieldErrors{
		{Field: "project", Rule: "pattern"},
		{Field: "id", Rule: "uuid"},
		{Field: "occurred_at", Rule: "rfc3339"},
		{Field: "content.X", Rule: "pattern"},
		{Field: "content.X", Rule: "type"},
		{Field: "content.a_b", Rule: "pattern"},
		{Field: "to[0].external_id", Rule: "max"},
		{Field: "to[1].external_id", Rule: "control"},
		{Field: "to[1].addresses.E-mail", Rule: "pattern"},
		{Field: "to[1].addresses.push", Rule: "control"},
		{Field: "to[1].addresses.sms", Rule: "required"},
		{Field: "to[2].attributes", Rule: "type"},
		{Field: "to[2].save", Rule: "external_id"},
		{Field: "to[4].external_id", Rule: "unique"},
		{Field: "to[4].save", Rule: "type"},
		{Field: "to[5]", Rule: "required"},
		{Field: "to[6]", Rule: "type"},
	}
	if reason != ReasonInvalid || !reflect.DeepEqual(errs, want) {
		t.Errorf("got %q %v,\nwant invalid %v", reason, errs, want)
	}
}

func TestSystemPublishingANULInARecipientsAttributesHasItRefusedAtItsPosition(t *testing.T) {
	body := directMessage(t, func(m map[string]any) {
		m["to"] = []any{
			map[string]any{"external_id": "u0", "save": true, "attributes": map[string]any{"plan": map[string]any{"tier": []any{"x\x00"}}}},
			map[string]any{"external_id": "u1", "attributes": map[string]any{"a\x00": 1}},
		}
	})

	reason, errs := rejection(t, body)

	want := FieldErrors{{Field: "to[0].attributes", Rule: "nul"}, {Field: "to[1].attributes", Rule: "nul"}}
	if reason != ReasonInvalid || !reflect.DeepEqual(errs, want) {
		t.Errorf("got %q %v, want invalid %v", reason, errs, want)
	}
}

// A number of attributes is read back in full on every read: 1e131071 would be
// 131072 characters. Over 100 digits written in full, it is refused.
func TestSystemPublishingANumberOver100DigitsInFullInAttributesHasItRefusedAtItsPosition(t *testing.T) {
	refused := []string{"1e100", "-1e100", "1e-100", "1E+100", "1e999999", "1e-16383", "1e99999999999999999999",
		"1" + strings.Repeat("0", 100), "0." + strings.Repeat("0", 99) + "1", "12345.6e96", "1.7976931348623157e+308"}
	kept := []string{"1e99", "-1e99", "1e-99", "12345678901234567890", "1.5e-20", strings.Repeat("9", 100), "0"}
	to := []any{}
	for _, n := range append(refused, kept...) {
		to = append(to, map[string]any{"external_id": "u" + n, "save": true, "attributes": map[string]any{"plan": []any{map[string]any{"n": json.Number(n)}}}})
	}
	body := directMessage(t, func(m map[string]any) { m["to"] = to })

	reason, errs := rejection(t, body)

	var want FieldErrors
	for i := range refused {
		want = append(want, FieldError{Field: fmt.Sprintf("to[%d].attributes", i), Rule: "range"})
	}
	if reason != ReasonInvalid || !reflect.DeepEqual(errs, want) {
		t.Errorf("got %q %v,\nwant invalid %v: refused %q, kept %q", reason, errs, want, refused, kept)
	}
}

func TestSystemPublishingWithoutContentOrRecipientsOrWithTooManyHasItRefused(t *testing.T) {
	many := make([]any, 1001)
	for i := range many {
		many[i] = map[string]any{"addresses": map[string]any{"email": "a@b.com"}}
	}
	for _, tc := range []struct {
		change func(map[string]any)
		want   FieldErrors
	}{
		{func(m map[string]any) {
			delete(m, "content")
			delete(m, "to")
			delete(m, "project")
			delete(m, "id")
			delete(m, "occurred_at")
		},
			FieldErrors{{Field: "project", Rule: "required"}, {Field: "id", Rule: "required"}, {Field: "occurred_at", Rule: "required"}, {Field: "content", Rule: "required"}, {Field: "to", Rule: "required"}}},
		{func(m map[string]any) { m["content"] = map[string]any{}; m["to"] = []any{} },
			FieldErrors{{Field: "content", Rule: "min"}, {Field: "to", Rule: "min"}}},
		{func(m map[string]any) { m["content"] = []any{}; m["to"] = map[string]any{} },
			FieldErrors{{Field: "content", Rule: "type"}, {Field: "to", Rule: "type"}}},
		{func(m map[string]any) { m["to"] = many }, FieldErrors{{Field: "to", Rule: "max"}}},
	} {
		reason, errs := rejection(t, directMessage(t, tc.change))
		if reason != ReasonInvalid || !reflect.DeepEqual(errs, tc.want) {
			t.Errorf("got %q %v, want invalid %v", reason, errs, tc.want)
		}
	}
}

func TestSystemPublishingWith1000RecipientsAndUnknownFieldsHasItAccepted(t *testing.T) {
	many := make([]any, 1000)
	for i := range many {
		many[i] = map[string]any{"addresses": map[string]any{"email": "a@b.com"}, "extra": 1}
	}
	body := directMessage(t, func(m map[string]any) { m["to"] = many; m["trace"] = "x" })

	got, err := ParseDirectMessage(body)

	if err != nil || len(got.To) != 1000 {
		t.Errorf("got %d recipients (%v), want 1000 accepted", len(got.To), err)
	}
}

func TestSystemRefusedForAnInvalidFieldStillSeesTheProjectAndIDItSent(t *testing.T) {
	got, err := ParseDirectMessage(directMessage(t, func(m map[string]any) { m["to"] = []any{} }))

	if err == nil || got.Project != "acme" || got.ID != uuid.MustParse("0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b") {
		t.Errorf("got %+v (%v), want project and id kept beside the error", got, err)
	}
}

func TestSystemPublishingAFieldOfTheWrongJSONTypeSeesRuleType(t *testing.T) {
	body := directMessage(t, func(m map[string]any) {
		m["project"] = 7
		m["id"] = 7
		m["occurred_at"] = 7
		m["to"] = []any{map[string]any{"external_id": 7, "addresses": map[string]any{"email": 7, "sms": nil}, "attributes": 7, "save": 7}}
	})

	reason, errs := rejection(t, body)

	want := FieldErrors{
		{Field: "project", Rule: "type"},
		{Field: "id", Rule: "type"},
		{Field: "occurred_at", Rule: "type"},
		{Field: "to[0].external_id", Rule: "type"},
		{Field: "to[0].addresses.email", Rule: "type"},
		{Field: "to[0].addresses.sms", Rule: "required"},
		{Field: "to[0].attributes", Rule: "type"},
		{Field: "to[0].save", Rule: "type"},
	}
	if reason != ReasonInvalid || !reflect.DeepEqual(errs, want) {
		t.Errorf("got %q %v,\nwant invalid %v", reason, errs, want)
	}
}

func TestTheSystemPublishingWithTheNilUUIDAsIDHasThePublicationRefused(t *testing.T) {
	reason, errs := rejection(t, directMessage(t, func(m map[string]any) { m["id"] = "00000000-0000-0000-0000-000000000000" }))

	if want := (FieldErrors{{Field: "id", Rule: "uuid"}}); reason != ReasonInvalid || !reflect.DeepEqual(errs, want) {
		t.Errorf("reason %q, errors %v, want invalid %v", reason, errs, want)
	}
}

func TestSystemSavingARecipientThroughAPublicationHasItsAttributesReadWithEveryDigit(t *testing.T) {
	body := []byte(`{"version": 2.0, "type": "direct_message", "project": "acme", "id": "0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b",
		"occurred_at": "2026-12-27T14:03:00Z", "content": {"email": {"subject": "Oi"}},
		"to": [{"external_id": "u1", "save": true, "attributes": {"account": 12345678901234567890, "plan": null}}, {"external_id": "u2"}]}`)

	got, err := ParseDirectMessage(body)

	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	want := []Recipient{
		{ExternalID: "u1", Save: true, Attributes: map[string]any{"account": json.Number("12345678901234567890"), "plan": nil}},
		{ExternalID: "u2"},
	}
	if !reflect.DeepEqual(got.To, want) {
		t.Errorf("to %+v, want %+v", got.To, want)
	}
}
