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

const directMessage = `{"content": {"email": {"subject": "Oi", "html": "<p>x</p>"}},
	"to": [{"external_id": "u1", "addresses": {"email": "a@b.com"}, "attributes": {"plan": "pro"}, "save": true}]}`

// postDirectMessage has the holder of key publish body through an API whose
// broker is publisher.
func postDirectMessage(publisher *portstest.Publisher, key, body string) *httptest.ResponseRecorder {
	s := testServices()
	s.Publisher = publisher
	req := httptest.NewRequest(http.MethodPost, "/v1/direct-messages", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	return do(router(newTestLogger(), s), req)
}

func TestIntegratedSystemPublishingADirectMessageGets202AndTheBrokerGetsTheStampedPublication(t *testing.T) {
	publisher := &portstest.Publisher{}
	before := time.Now().UTC().Truncate(time.Microsecond)

	w := postDirectMessage(publisher, publishKey, directMessage)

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
	if answer.ID.String()[14] != '4' || answer.OccurredAt.Before(before) || answer.OccurredAt.After(time.Now()) || answer.OccurredAt.Nanosecond()%1000 != 0 {
		t.Errorf("answer %+v, want a v4 id and now in microseconds", answer)
	}
	want := "/v1/publications/" + answer.ID.String() + "?occurred_at=" + url.QueryEscape(answer.OccurredAt.Format(time.RFC3339Nano))
	if got := w.Header().Get("Location"); got != want {
		t.Errorf("Location %q, want %q", got, want)
	}
	if len(publisher.Published) != 1 {
		t.Fatalf("published %d, want 1", len(publisher.Published))
	}
	if publisher.Queues[0] != domain.QueueDefault {
		t.Errorf("published to queue %q, want %q", publisher.Queues[0], domain.QueueDefault)
	}
	var published map[string]any
	json.Unmarshal(publisher.Published[0], &published)
	if published["version"] != 2.0 || published["type"] != "direct_message" || published["project"] != "acme" ||
		published["id"] != answer.ID.String() || published["occurred_at"] != answer.OccurredAt.Format(occurredAtLayout) {
		t.Errorf("published %v, want the stamped envelope", published)
	}
	if !bytes.Contains(publisher.Published[0], []byte(`"<p>x</p>"`)) {
		t.Errorf("published %s, want the HTML as sent, not escaped", publisher.Published[0])
	}
	m, err := domain.ParseDirectMessage(publisher.Published[0])
	if err != nil || m.To[0].Addresses["email"] != "a@b.com" || m.Content["email"]["subject"] != "Oi" {
		t.Errorf("published %s does not read back (%v)", publisher.Published[0], err)
	}
}

func TestIntegratedSystemNamingItsOwnProjectIsAccepted(t *testing.T) {
	w := postDirectMessage(&portstest.Publisher{}, adminKey, `{"project": "acme", `+directMessage[1:])

	if w.Code != http.StatusAccepted {
		t.Errorf("status %d, body %s, want 202", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemSendingWhatTheAPIStampsOrAnotherProjectGets400AndNothingPublished(t *testing.T) {
	for _, field := range []string{`"id": "0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b"`, `"occurred_at": "2026-12-27T14:03:00Z"`,
		`"version": 2`, `"type": "direct_message"`, `"project": "globex"`, `"to": [{"external_id": "u1", "nickname": "x"}]`} {
		publisher := &portstest.Publisher{}

		w := postDirectMessage(publisher, publishKey, `{`+field+`, `+directMessage[1:])

		if w.Code != http.StatusBadRequest || problemBody(t, w)["type"] != problemsURL+"validation" || len(publisher.Published) != 0 {
			t.Errorf("%s: status %d, body %s, %d published, want 400 validation and nothing published", field, w.Code, w.Body.String(), len(publisher.Published))
		}
	}
}

func TestIntegratedSystemPublishingAnInvalidDirectMessageGets400ListingEveryBrokenField(t *testing.T) {
	publisher := &portstest.Publisher{}

	w := postDirectMessage(publisher, publishKey, `{"project": "globex", "content": {"E": {}}, "to": [{"save": true}, {"external_id": "u1", "addresses": {"email": ""}}, {"external_id": "u2", "attributes": {"k": ["a\u0000b"]}}, {"external_id": "u3", "save": true, "attributes": {"n": 1e131071}}]}`)

	want := []string{"project eq", "content.E pattern", "to[0].save external_id", "to[0] required", "to[1].addresses.email required", "to[2].attributes nul",
		"to[3].attributes range"}
	if got := fieldErrors(t, w); w.Code != http.StatusBadRequest || !slices.Equal(got, want) || len(publisher.Published) != 0 {
		t.Errorf("status %d, errors %q, want 400 with %q and nothing published", w.Code, got, want)
	}
}

func TestIntegratedSystemPublishingToNoRecipientsGets400MinAndWithoutToGets400Required(t *testing.T) {
	for body, want := range map[string]string{
		`{"content": {"email": {}}, "to": []}`: "to min",
		`{"content": {"email": {}}}`:           "to required",
	} {
		publisher := &portstest.Publisher{}

		w := postDirectMessage(publisher, publishKey, body)

		if got := fieldErrors(t, w); w.Code != http.StatusBadRequest || !slices.Equal(got, []string{want}) || len(publisher.Published) != 0 {
			t.Errorf("%s: status %d, errors %q, want 400 with %q and nothing published", body, w.Code, got, want)
		}
	}
}

func TestIntegratedSystemWithAManageKeyCannotPublish(t *testing.T) {
	publisher := &portstest.Publisher{}

	w := postDirectMessage(publisher, manageKey, directMessage)

	if w.Code != http.StatusForbidden || problemBody(t, w)["type"] != problemsURL+"forbidden" || len(publisher.Published) != 0 {
		t.Errorf("status %d, body %s, want 403 forbidden", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemWhoseBodyPassesTheCapOnceStampedGets413(t *testing.T) {
	publisher := &portstest.Publisher{}
	pad := strings.Repeat("x", 1<<20-len(directMessage)-20) // the body fits the cap; the stamp does not
	body := strings.Replace(directMessage, "<p>x</p>", pad, 1)

	w := postDirectMessage(publisher, publishKey, body)

	if len(body) > 1<<20 || w.Code != http.StatusRequestEntityTooLarge || problemBody(t, w)["type"] != problemsURL+"payload-too-large" || len(publisher.Published) != 0 {
		t.Errorf("body %d bytes: status %d, want 413 and nothing published", len(body), w.Code)
	}
}

func TestIntegratedSystemPublishingHTMLDenseContentUnderTheCapIsAccepted(t *testing.T) {
	body := strings.Replace(directMessage, "<p>x</p>", strings.Repeat("<>&", 100_000), 1) // 300 KB, 1.8 MB if escaped

	if w := postDirectMessage(&portstest.Publisher{}, publishKey, body); w.Code != http.StatusAccepted {
		t.Errorf("status %d, want 202", w.Code)
	}
}

func TestIntegratedSystemPublishingWhileTheBrokerFailsGets503UnavailableToRepeatLater(t *testing.T) {
	w := postDirectMessage(&portstest.Publisher{Err: errors.New("amqp: no route")}, publishKey, directMessage)

	body := problemBody(t, w)
	if w.Code != http.StatusServiceUnavailable || body["type"] != problemsURL+"unavailable" || strings.Contains(w.Body.String(), "amqp") {
		t.Errorf("status %d, body %s, want 503 unavailable without the broker's error", w.Code, w.Body.String())
	}
}
