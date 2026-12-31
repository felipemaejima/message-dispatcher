package http

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
)

const orderPaid = `{"name": "order.paid", "data": {"order_id": 12345678901234567890, "note": "<b>"},
	"to": [{"external_id": "u1", "addresses": {"email": "a@b.com"}, "save": true}]}`

// postEvent has the holder of key publish body as an Event, with the header
// Idempotency-Key when idempotencyKey is not nil, through an API on s.
func postEvent(s Services, key string, idempotencyKey *string, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/events", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	if idempotencyKey != nil {
		req.Header.Set("Idempotency-Key", *idempotencyKey)
	}
	return do(router(newTestLogger(), s), req)
}

func TestIntegratedSystemPublishingAnEventGets202AndTheNormalQueueGetsTheStampedEvent(t *testing.T) {
	s := testServices()
	publisher := &portstest.Publisher{}
	s.Publisher = publisher

	w := postEvent(s, publishKey, nil, orderPaid)

	if w.Code != http.StatusAccepted {
		t.Fatalf("status %d, body %s, want 202", w.Code, w.Body.String())
	}
	var answer struct {
		ID         uuid.UUID `json:"id"`
		OccurredAt time.Time `json:"occurred_at"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	want := "/v1/publications/" + answer.ID.String() + "?occurred_at=" + url.QueryEscape(answer.OccurredAt.Format(time.RFC3339Nano))
	if got := w.Header().Get("Location"); got != want {
		t.Errorf("Location %q, want %q", got, want)
	}
	if len(publisher.Published) != 1 || publisher.Queues[0] != domain.QueueDefault {
		t.Fatalf("published %d to %v, want 1 to the default queue", len(publisher.Published), publisher.Queues)
	}
	e, err := domain.ParseEvent(publisher.Published[0])
	if err != nil || e.ID != answer.ID || e.Project != "acme" || e.Name != "order.paid" ||
		e.Data["order_id"] != json.Number("12345678901234567890") || !e.To[0].Save {
		t.Errorf("published %s does not read back as the Event (%v)", publisher.Published[0], err)
	}
	if !bytes.Contains(publisher.Published[0], []byte(`"<b>"`)) {
		t.Errorf("published %s, want the data as sent, not escaped", publisher.Published[0])
	}
}

func TestIntegratedSystemPublishingAnEventWithNameAloneIsAccepted(t *testing.T) {
	if w := postEvent(testServices(), adminKey, nil, `{"name": "user.created", "project": "acme"}`); w.Code != http.StatusAccepted {
		t.Errorf("status %d, body %s, want 202", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemSendingWhatTheAPIStampsInAnEventGets400AndNothingPublished(t *testing.T) {
	for _, field := range []string{`"id": "0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b"`, `"occurred_at": "2026-12-27T14:03:00Z"`,
		`"version": 2`, `"type": "event"`, `"project": "globex"`} {
		s := testServices()
		publisher := &portstest.Publisher{}
		s.Publisher = publisher

		w := postEvent(s, publishKey, nil, `{`+field+`, `+orderPaid[1:])

		if w.Code != http.StatusBadRequest || problemBody(t, w)["type"] != problemsURL+"validation" || len(publisher.Published) != 0 {
			t.Errorf("%s: status %d, body %s, want 400 validation and nothing published", field, w.Code, w.Body.String())
		}
	}
}

func TestIntegratedSystemPublishingAnInvalidEventGets400ListingEveryBrokenField(t *testing.T) {
	w := postEvent(testServices(), publishKey, nil, `{"name": "Order", "data": [1], "to": [{"external_id": "u1"}, {"external_id": "u1"}]}`)

	want := []string{"name pattern", "data type", "to[1].external_id unique"}
	if got := fieldErrors(t, w); w.Code != http.StatusBadRequest || !slices.Equal(got, want) {
		t.Errorf("status %d, errors %q, want 400 with %q", w.Code, got, want)
	}
}

func TestWhoManagesTheProjectCannotPublishAnEvent(t *testing.T) {
	s := testServices()
	publisher := &portstest.Publisher{}
	s.Publisher = publisher

	w := postEvent(s, manageKey, nil, orderPaid)

	if w.Code != http.StatusForbidden || problemBody(t, w)["type"] != problemsURL+"forbidden" || len(publisher.Published) != 0 {
		t.Errorf("status %d, body %s, want 403 forbidden", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemWhoseEventPassesTheCapOnceStampedGets413(t *testing.T) {
	pad := strings.Repeat("x", 1<<20-len(orderPaid)-20)
	body := strings.Replace(orderPaid, "<b>", pad, 1)

	w := postEvent(testServices(), publishKey, nil, body)

	if len(body) > 1<<20 || w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("body %d bytes: status %d, want 413", len(body), w.Code)
	}
}

func TestIntegratedSystemPublishingAnEventWhileTheBrokerFailsGets503UnavailableToRepeatLater(t *testing.T) {
	s := testServices()
	s.Publisher = &portstest.Publisher{Err: errors.New("amqp: no route")}

	w := postEvent(s, publishKey, nil, orderPaid)

	if w.Code != http.StatusServiceUnavailable || problemBody(t, w)["type"] != problemsURL+"unavailable" || strings.Contains(w.Body.String(), "amqp") {
		t.Errorf("status %d, body %s, want 503 unavailable without the broker's error", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemRepeatingAnEventWithTheSameIdempotencyKeyGetsTheSameIDAndTheBrokerTheSameObject(t *testing.T) {
	s := testServices()
	publisher := &portstest.Publisher{}
	s.Publisher = publisher

	first := postEvent(s, publishKey, ptr("order-42"), orderPaid)
	replay := postEvent(s, publishKey, ptr("order-42"), orderPaid)

	if first.Code != http.StatusAccepted || replay.Code != http.StatusAccepted || first.Body.String() != replay.Body.String() {
		t.Fatalf("answered %d %s then %d %s, want 202 with the same id twice", first.Code, first.Body.String(), replay.Code, replay.Body.String())
	}
	if replay.Header().Get("Idempotent-Replayed") != "true" {
		t.Errorf("Idempotent-Replayed %q, want true on the replay", replay.Header().Get("Idempotent-Replayed"))
	}
	if len(publisher.Published) != 2 || !bytes.Equal(publisher.Published[0], publisher.Published[1]) {
		t.Errorf("published %q, want the same object twice", publisher.Published)
	}
}
