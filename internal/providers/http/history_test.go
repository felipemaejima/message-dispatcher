package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
)

var (
	publicationID = uuid.MustParse("0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b")
	occurredAt    = time.Date(2026, 12, 27, 14, 3, 0, 123456000, time.UTC)
)

// storedHistory holds a Direct message of acme to two Recipients, one sent and
// one skipped, the sent one with a failed Attempt and a succeeded one.
func storedHistory() *portstest.History {
	sent := domain.DeliveryID("acme", publicationID, "", "e:u1", "email")
	skipped := domain.DeliveryID("acme", publicationID, "", "p:1", "email")
	at := occurredAt.Add(time.Second)
	return &portstest.History{
		Publications: []domain.PublicationRecord{{Project: "acme", ID: publicationID, OccurredAt: occurredAt,
			Type: domain.TypeDirectMessage, RecipientCount: 2, ReceivedAt: at}},
		ReadDeliveries: []portstest.StoredDelivery{
			{Project: "acme", Delivery: domain.Delivery{ID: sent, PublicationID: publicationID, OccurredAt: occurredAt, Channel: "email",
				RecipientExternalID: "u1", Address: "a@b.com", Status: domain.StatusSent, CreatedAt: at, UpdatedAt: at.Add(time.Second),
				Attempts: []domain.AttemptRecord{
					{Number: 1, StartedAt: at, Duration: 80 * time.Millisecond, Result: domain.AttemptResult(domain.ClassTransient), Provider: "resend", HTTPStatus: 503, Error: "down"},
					{Number: 2, StartedAt: at.Add(time.Second), Duration: 120 * time.Millisecond, Result: domain.ResultSucceeded, Provider: "resend", ProviderMessageID: "re_1", HTTPStatus: 200},
				}}},
			{Project: "acme", Delivery: domain.Delivery{ID: skipped, PublicationID: publicationID, OccurredAt: occurredAt, Channel: "email",
				Status: domain.StatusSkipped, Reason: domain.MissingAddress, CreatedAt: at, UpdatedAt: at}},
		},
	}
}

// readHistory has the holder of key GET path from an API whose history is h.
func readHistory(h *portstest.History, key, path string) *httptest.ResponseRecorder {
	s := testServices()
	s.HistoryReader = h
	return get(router(newTestLogger(), s), path, "Bearer "+key)
}

func TestIntegratedSystemFollowingTheLocationSeesItsPublicationWithTheDeliveriesCounted(t *testing.T) {
	location := "/v1/publications/" + publicationID.String() + "?occurred_at=" + url.QueryEscape(occurredAt.Format(time.RFC3339Nano))

	w := readHistory(storedHistory(), publishKey, location)

	want := `{"id": "0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b", "type": "direct_message", "name": null, "occurred_at": "2026-12-27T14:03:00.123456Z",
		"received_at": "2026-12-27T14:03:01.123456Z", "recipient_count": 2,
		"delivery_counts": [{"status": "sent", "reason": null, "count": 1}, {"status": "skipped", "reason": "missing_address", "count": 1}],
		"flow_runs": []}`
	if w.Code != http.StatusOK || !sameJSON(t, w.Body.String(), want) {
		t.Errorf("status %d, body %s, want 200 with %s", w.Code, w.Body.String(), want)
	}
}

func TestIntegratedSystemFollowingTheLocationOfAnEventSeesItsFlowRunsByFlow(t *testing.T) {
	h := &portstest.History{}
	run := func(flowID int64, key string, status domain.FlowRunStatus, missing []string, count int) domain.FlowRun {
		r := domain.FlowRun{ID: domain.FlowRunID("acme", publicationID, flowID), OccurredAt: occurredAt, Project: "acme",
			PublicationID: publicationID, Flow: domain.FlowRef{ID: flowID, Key: key}, Template: domain.TemplateRef{Key: "receipt", Version: 3},
			Status: status, Missing: missing, RecipientCount: count}
		if status == domain.FlowRunBlocked {
			r.Reason = domain.FlowRunMissingData
		}
		return r
	}
	h.Record(t.Context(), domain.HistoryBatch{Publication: &domain.PublicationRecord{Project: "acme", ID: publicationID, OccurredAt: occurredAt,
		Type: domain.TypeEvent, Name: "order.paid", RecipientCount: 1, ReceivedAt: occurredAt},
		FlowRuns: []domain.FlowRun{run(7, "staff", domain.FlowRunBlocked, []string{"data.order_id"}, 0), run(3, "receipts", domain.FlowRunExpanded, nil, 4)}})

	w := readHistory(h, publishKey, "/v1/publications/"+publicationID.String())

	want := `{"id": "0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b", "type": "event", "name": "order.paid", "occurred_at": "2026-12-27T14:03:00.123456Z",
		"received_at": "2026-12-27T14:03:00.123456Z", "recipient_count": 1, "delivery_counts": [],
		"flow_runs": [
			{"flow": "receipts", "template": {"key": "receipt", "version": 3}, "status": "expanded", "reason": null, "missing": null, "recipient_count": 4},
			{"flow": "staff", "template": {"key": "receipt", "version": 3}, "status": "blocked", "reason": "missing_data", "missing": ["data.order_id"], "recipient_count": null}]}`
	if w.Code != http.StatusOK || !sameJSON(t, w.Body.String(), want) {
		t.Errorf("status %d, body %s, want 200 with %s", w.Code, w.Body.String(), want)
	}
}

// sameJSON says whether got and want hold the same JSON value.
func sameJSON(t *testing.T, got, want string) bool {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("got %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("want %s: %v", want, err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	return string(gb) == string(wb)
}

func TestWhoManagesTheProjectAlsoReadsAPublicationButTheInstanceKeyCannot(t *testing.T) {
	path := "/v1/publications/" + publicationID.String()
	for key, want := range map[string]int{manageKey: http.StatusOK, adminKey: http.StatusOK, instanceKey: http.StatusForbidden} {
		if w := readHistory(storedHistory(), key, path); w.Code != want {
			t.Errorf("%s: status %d, body %s, want %d", key, w.Code, w.Body.String(), want)
		}
	}
}

func TestIntegratedSystemAskingForAPublicationOfAnotherProjectGets404(t *testing.T) {
	h := storedHistory()
	h.Publications[0].Project = "globex"

	w := readHistory(h, publishKey, "/v1/publications/"+publicationID.String())

	if w.Code != http.StatusNotFound || problemBody(t, w)["type"] != problemsURL+"not-found" {
		t.Errorf("status %d, body %s, want 404 not-found", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemAskingForAnIdPublishedAtTwoTimesGets409WithTheCandidates(t *testing.T) {
	h := storedHistory()
	again := h.Publications[0]
	again.OccurredAt = occurredAt.Add(-time.Hour)
	h.Publications = append(h.Publications, again)

	w := readHistory(h, publishKey, "/v1/publications/"+publicationID.String())

	body := problemBody(t, w)
	want := []any{"2026-12-27T13:03:00.123456Z", "2026-12-27T14:03:00.123456Z"}
	if got, _ := body["candidates"].([]any); w.Code != http.StatusConflict || body["type"] != problemsURL+"ambiguous-id" || !slices.Equal(got, want) {
		t.Errorf("status %d, body %s, want 409 ambiguous-id with candidates %v", w.Code, w.Body.String(), want)
	}
	if w := readHistory(h, publishKey, "/v1/publications/"+publicationID.String()+"?occurred_at="+url.QueryEscape(want[0].(string))); w.Code != http.StatusOK {
		t.Errorf("with a candidate: status %d, body %s, want 200", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemWithAMalformedOccurredAtGets400AndWithAnIdThatIsNoUUID404(t *testing.T) {
	if w := readHistory(storedHistory(), publishKey, "/v1/publications/"+publicationID.String()+"?occurred_at=yesterday"); w.Code != http.StatusBadRequest {
		t.Errorf("occurred_at=yesterday: status %d, want 400", w.Code)
	}
	if w := readHistory(storedHistory(), publishKey, "/v1/publications/not-a-uuid"); w.Code != http.StatusNotFound {
		t.Errorf("id not-a-uuid: status %d, want 404", w.Code)
	}
}

func TestIntegratedSystemWalksTheDeliveriesOfItsPublicationByIdPageByPage(t *testing.T) {
	h := storedHistory()
	path := "/v1/publications/" + publicationID.String() + "/deliveries"
	first, second := h.ReadDeliveries[0].Delivery, h.ReadDeliveries[1].Delivery
	if first.ID.String() > second.ID.String() {
		first, second = second, first
	}

	w := readHistory(h, publishKey, path+"?limit=1")

	var page struct {
		Data       []map[string]any `json:"data"`
		NextCursor *string          `json:"next_cursor"`
	}
	json.Unmarshal(w.Body.Bytes(), &page)
	if w.Code != http.StatusOK || len(page.Data) != 1 || page.Data[0]["id"] != first.ID.String() || page.NextCursor == nil {
		t.Fatalf("status %d, body %s, want the first Delivery by id and a next_cursor", w.Code, w.Body.String())
	}
	w = readHistory(h, publishKey, path+"?limit=1&cursor="+*page.NextCursor)
	page.NextCursor = nil
	json.Unmarshal(w.Body.Bytes(), &page)
	if w.Code != http.StatusOK || len(page.Data) != 1 || page.Data[0]["id"] != second.ID.String() || page.NextCursor != nil {
		t.Errorf("status %d, body %s, want the second Delivery and no next_cursor", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemSeesEachDeliveryOfItsPublicationWithTheRecipientAndOutcome(t *testing.T) {
	h := storedHistory()
	h.ReadDeliveries = h.ReadDeliveries[:1]

	w := readHistory(h, manageKey, "/v1/publications/"+publicationID.String()+"/deliveries")

	want := `{"data": [{"id": "` + h.ReadDeliveries[0].ID.String() + `", "publication_id": "0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b",
		"occurred_at": "2026-12-27T14:03:00.123456Z", "channel": "email", "recipient": {"external_id": "u1"}, "address": "a@b.com",
		"status": "sent", "reason": null, "flow": null, "template": null, "created_at": "2026-12-27T14:03:01.123456Z",
		"updated_at": "2026-12-27T14:03:02.123456Z",
		"reports": {"delivered_at": null, "bounced_at": null, "complained_at": null, "rejected_at": null}}],
		"next_cursor": null}`
	if w.Code != http.StatusOK || !sameJSON(t, w.Body.String(), want) {
		t.Errorf("status %d, body %s, want 200 with %s", w.Code, w.Body.String(), want)
	}
}

// The Address may be the registry's, which a publish key does not read.
func TestPublishKeyReadingDeliveriesByIDSeesNoAddressWhileManageAndAdminSeeIt(t *testing.T) {
	h := storedHistory()
	h.ReadDeliveries = h.ReadDeliveries[:1]
	id := h.ReadDeliveries[0].ID.String()

	for key, want := range map[string]any{publishKey: nil, manageKey: "a@b.com", adminKey: "a@b.com"} {
		var page struct{ Data []map[string]any }
		w := readHistory(h, key, "/v1/publications/"+publicationID.String()+"/deliveries")
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Data) != 1 || page.Data[0]["address"] != want {
			t.Errorf("deliveries of the Publication: body %s, want address %v", w.Body.String(), want)
		}
		var delivery map[string]any
		w = readHistory(h, key, "/v1/deliveries/"+id)
		if err := json.Unmarshal(w.Body.Bytes(), &delivery); err != nil || delivery["address"] != want {
			t.Errorf("the Delivery: body %s, want address %v", w.Body.String(), want)
		}
	}
}

func TestIntegratedSystemListingTheDeliveriesOfAPublicationOfAnotherProjectGets404(t *testing.T) {
	h := storedHistory()
	h.Publications[0].Project = "globex"

	if w := readHistory(h, publishKey, "/v1/publications/"+publicationID.String()+"/deliveries"); w.Code != http.StatusNotFound {
		t.Errorf("status %d, body %s, want 404", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemSeesADeliveryWithItsAttempts(t *testing.T) {
	h := storedHistory()
	id := h.ReadDeliveries[0].ID.String()

	w := readHistory(h, manageKey, "/v1/deliveries/"+id+"?occurred_at="+url.QueryEscape(occurredAt.Format(time.RFC3339Nano)))

	want := `{"id": "` + id + `", "publication_id": "0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b",
		"occurred_at": "2026-12-27T14:03:00.123456Z", "channel": "email", "recipient": {"external_id": "u1"}, "address": "a@b.com",
		"status": "sent", "reason": null, "flow": null, "template": null, "created_at": "2026-12-27T14:03:01.123456Z",
		"updated_at": "2026-12-27T14:03:02.123456Z",
		"reports": {"delivered_at": null, "bounced_at": null, "complained_at": null, "rejected_at": null},
		"attempts": [
			{"number": 1, "started_at": "2026-12-27T14:03:01.123456Z", "duration_ms": 80, "result": "transient", "provider": "resend",
				"provider_message_id": null, "http_status": 503, "provider_code": null, "error": "down"},
			{"number": 2, "started_at": "2026-12-27T14:03:02.123456Z", "duration_ms": 120, "result": "succeeded", "provider": "resend",
				"provider_message_id": "re_1", "http_status": 200, "provider_code": null, "error": null}]}`
	if w.Code != http.StatusOK || !sameJSON(t, w.Body.String(), want) {
		t.Errorf("status %d, body %s, want 200 with %s", w.Code, w.Body.String(), want)
	}
}

func TestIntegratedSystemSeesTheFlowAndTheTemplateVersionOfADeliveryOfAFlow(t *testing.T) {
	h := storedHistory()
	h.ReadDeliveries[0].Flow, h.ReadDeliveries[0].Template = "receipts", domain.TemplateRef{Key: "receipt", Version: 3}

	var d map[string]any
	w := readHistory(h, manageKey, "/v1/deliveries/"+h.ReadDeliveries[0].ID.String())
	json.Unmarshal(w.Body.Bytes(), &d)

	if template, _ := d["template"].(map[string]any); d["flow"] != "receipts" || template["key"] != "receipt" || template["version"] != 3.0 {
		t.Errorf("body %s, want flow receipts and template receipt v3", w.Body.String())
	}
}

func TestIntegratedSystemSeesASkippedDeliveryWithNoAttemptsAndOneStillSendingWithoutDuration(t *testing.T) {
	h := storedHistory()
	h.ReadDeliveries[0].Attempts = []domain.AttemptRecord{{Number: 1, StartedAt: occurredAt, Result: domain.ResultSending, Provider: "fake"}}

	for i, want := range []string{`[{"number": 1, "started_at": "2026-12-27T14:03:00.123456Z", "duration_ms": null, "result": "sending",
		"provider": "fake", "provider_message_id": null, "http_status": null, "provider_code": null, "error": null}]`, `[]`} {
		w := readHistory(h, manageKey, "/v1/deliveries/"+h.ReadDeliveries[i].ID.String())

		var body struct{ Attempts json.RawMessage }
		json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusOK || !sameJSON(t, string(body.Attempts), want) {
			t.Errorf("status %d, body %s, want attempts %s", w.Code, w.Body.String(), want)
		}
	}
}

func TestIntegratedSystemAskingForADeliveryOfAnotherProjectGets404(t *testing.T) {
	h := storedHistory()
	h.ReadDeliveries[0].Project = "globex"

	if w := readHistory(h, publishKey, "/v1/deliveries/"+h.ReadDeliveries[0].ID.String()); w.Code != http.StatusNotFound {
		t.Errorf("status %d, body %s, want 404", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemAskingForADeliveryWhosePublicationWasPublishedAtTwoTimesGets409(t *testing.T) {
	h := storedHistory()
	again := h.ReadDeliveries[0]
	again.OccurredAt = occurredAt.Add(time.Hour)
	h.ReadDeliveries = append(h.ReadDeliveries, again)

	w := readHistory(h, publishKey, "/v1/deliveries/"+again.ID.String())

	body := problemBody(t, w)
	want := []any{"2026-12-27T14:03:00.123456Z", "2026-12-27T15:03:00.123456Z"}
	if got, _ := body["candidates"].([]any); w.Code != http.StatusConflict || body["type"] != problemsURL+"ambiguous-id" || !slices.Equal(got, want) {
		t.Errorf("status %d, body %s, want 409 ambiguous-id with candidates %v", w.Code, w.Body.String(), want)
	}
}

func TestIntegratedSystemFollowingAnOccurredAtInNanosecondsFindsItsPublication(t *testing.T) {
	nanos := url.QueryEscape(occurredAt.Add(789 * time.Nanosecond).Format(time.RFC3339Nano)) // stored as .123456

	for _, path := range []string{"/v1/publications/" + publicationID.String(), "/v1/publications/" + publicationID.String() + "/deliveries",
		"/v1/deliveries/" + storedHistory().ReadDeliveries[0].ID.String()} {
		if w := readHistory(storedHistory(), publishKey, path+"?occurred_at="+nanos); w.Code != http.StatusOK {
			t.Errorf("%s: status %d, body %s, want 200", path, w.Code, w.Body.String())
		}
	}
}

func TestWhoReadsADeliveryInEachRouteSeesWhenTheProviderReportedEachTypeAndNullForTheRest(t *testing.T) {
	h := storedHistory()
	h.ReadDeliveries = h.ReadDeliveries[:1]
	h.ReadDeliveries[0].Reports = domain.Reports{DeliveredAt: time.Date(2026, 12, 27, 14, 3, 5, 123000000, time.FixedZone("BRT", -3*3600))}
	id := h.ReadDeliveries[0].ID.String()
	want := map[string]any{"delivered_at": "2026-12-27T17:03:05.123Z", "bounced_at": nil, "complained_at": nil, "rejected_at": nil}

	for path, item := range map[string]func(body []byte) (any, error){
		"/v1/deliveries/" + id: func(b []byte) (any, error) {
			var d struct{ Reports any }
			return d.Reports, json.Unmarshal(b, &d)
		},
		"/v1/publications/" + publicationID.String() + "/deliveries":       firstReports,
		"/v1/deliveries?from=2026-12-27T14:00:00Z&to=2026-12-27T14:10:00Z": firstReports,
	} {
		w := readHistory(h, manageKey, path)
		if got, err := item(w.Body.Bytes()); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: body %s, want reports %v", path, w.Body.String(), want)
		}
	}
}

// firstReports is the reports of the first Delivery of a page.
func firstReports(b []byte) (any, error) {
	var p struct{ Data []struct{ Reports any } }
	if err := json.Unmarshal(b, &p); err != nil || len(p.Data) == 0 {
		return nil, err
	}
	return p.Data[0].Reports, nil
}
