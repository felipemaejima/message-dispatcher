package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
)

// deliveryIDs is the ids of the page of Deliveries in w.
func deliveryIDs(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	var p struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &p) != nil {
		t.Fatalf("status %d, body %s, want a page", w.Code, w.Body.String())
	}
	ids := []string{}
	for _, d := range p.Data {
		ids = append(ids, d.ID)
	}
	return ids
}

// storedDelivery is a Delivery of project to the Recipient externalID, occurred at the minute given of 2026-12-27 14h.
func storedDelivery(project, externalID string, minute int) portstest.StoredDelivery {
	at := time.Date(2026, 12, 27, 14, minute, 0, 0, time.UTC)
	return portstest.StoredDelivery{Project: project, Delivery: domain.Delivery{
		ID: domain.DeliveryID(project, publicationID, "", "e:"+externalID, "email"), PublicationID: publicationID, OccurredAt: at,
		Channel: "email", RecipientExternalID: externalID, Status: domain.StatusSent, CreatedAt: at, UpdatedAt: at}}
}

func TestWhoManagesTheProjectSeesItsDeliveriesOfThePeriodNewestFirst(t *testing.T) {
	h := storedHistory() // two Deliveries of acme at 14:03:00.123456
	h.ReadDeliveries = append(h.ReadDeliveries, storedDelivery("acme", "u2", 5), storedDelivery("globex", "u3", 4),
		storedDelivery("acme", "u4", 10))
	same := []string{h.ReadDeliveries[0].ID.String(), h.ReadDeliveries[1].ID.String()}
	slices.Sort(same)

	w := readHistory(h, manageKey, "/v1/deliveries?from=2026-12-27T14:00:00Z&to=2026-12-27T14:10:00Z")

	want := []string{h.ReadDeliveries[2].ID.String(), same[1], same[0]}
	if got := deliveryIDs(t, w); !slices.Equal(got, want) {
		t.Errorf("ids %v, want %v", got, want)
	}
}

func TestIntegratedSystemWithAPublishKeyCannotScanTheDeliveries(t *testing.T) {
	for key, want := range map[string]int{publishKey: http.StatusForbidden, instanceKey: http.StatusForbidden, adminKey: http.StatusOK} {
		if w := readHistory(storedHistory(), key, "/v1/deliveries?from=2026-12-27T00:00:00Z"); w.Code != want {
			t.Errorf("%s: status %d, body %s, want %d", key[:12], w.Code, w.Body.String(), want)
		}
	}
}

func TestWhoManagesTheProjectScanningTheDeliveriesWithoutAValidFromOrToGets400(t *testing.T) {
	for query, detail := range map[string]string{
		"":                                    "from is required, in RFC 3339",
		"?from=2026-12-27":                    "from is required, in RFC 3339",
		"?from=2026-12-27T00:00:00Z&to=today": "to must be RFC 3339",
	} {
		w := readHistory(storedHistory(), manageKey, "/v1/deliveries"+query)

		body := problemBody(t, w)
		if w.Code != http.StatusBadRequest || body["type"] != problemsURL+"validation" || body["detail"] != detail {
			t.Errorf("%q: status %d, body %v, want 400 validation %q", query, w.Code, body, detail)
		}
	}
}

func TestWhoManagesTheProjectNarrowsTheDeliveriesByStatusReasonChannelRecipientPublicationOrFlow(t *testing.T) {
	h := storedHistory() // u1 sent and a skipped missing_address, both by email, of publicationID
	other := storedDelivery("acme", "u2", 5)
	other.Channel, other.PublicationID = "sms", uuid.MustParse("1f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b")
	other.Flow, other.Template = "receipts", domain.TemplateRef{Key: "receipt", Version: 1}
	h.ReadDeliveries = append(h.ReadDeliveries, other)
	sent, skipped := h.ReadDeliveries[0].ID.String(), h.ReadDeliveries[1].ID.String()
	both := []string{sent, skipped} // same occurred_at: by id desc
	slices.Sort(both)
	slices.Reverse(both)
	period := "/v1/deliveries?from=2026-12-27T14:00:00Z&"

	for filter, want := range map[string][]string{
		"status=skipped":                        {skipped},
		"reason=missing_address":                {skipped},
		"channel=sms":                           {other.ID.String()},
		"recipient=u1":                          {sent},
		"publication=" + publicationID.String(): both,
		"status=sent&channel=email":             {sent},
		"flow=receipts":                         {other.ID.String()},
		"status=failed":                         {},
	} {
		if got := deliveryIDs(t, readHistory(h, manageKey, period+filter)); !slices.Equal(got, want) {
			t.Errorf("%s: ids %v, want %v", filter, got, want)
		}
	}
}

func TestWhoManagesTheProjectFilteringByAPublicationThatIsNoUUIDOrByANULOrInvalidUTF8Gets400(t *testing.T) {
	for _, filter := range []string{"publication=not-a-uuid", "recipient=%00", "channel=a%00b", "status=%00", "reason=%00",
		"recipient=%ff", "channel=%c3%28", "status=%ff", "flow=%00", "flow=%ff"} {
		w := readHistory(storedHistory(), manageKey, "/v1/deliveries?from=2026-12-27T00:00:00Z&"+filter)

		if w.Code != http.StatusBadRequest || problemBody(t, w)["type"] != problemsURL+"validation" {
			t.Errorf("%s: status %d, body %s, want 400 validation", filter, w.Code, w.Body.String())
		}
	}
}

func TestWhoManagesTheProjectWalksTheDeliveriesNewestFirstPageByPage(t *testing.T) {
	h := &portstest.History{}
	for i, minute := range []int{1, 2, 2, 2, 3} { // three in the same minute: the cursor splits the tie by id
		h.ReadDeliveries = append(h.ReadDeliveries, storedDelivery("acme", "u"+string(rune('a'+i)), minute))
	}
	ids := make([]string, len(h.ReadDeliveries))
	for i, d := range h.ReadDeliveries {
		ids[i] = d.ID.String()
	}
	tie := ids[1:4]
	slices.Sort(tie)
	slices.Reverse(tie)
	want := append(append([]string{ids[4]}, tie...), ids[0])
	query := url.Values{"from": {"2026-12-27T14:00:00Z"}, "limit": {"2"}}
	var walked []string
	for range 10 {
		w := readHistory(h, manageKey, "/v1/deliveries?"+query.Encode())
		walked = append(walked, deliveryIDs(t, w)...)
		var p struct {
			NextCursor *string `json:"next_cursor"`
		}
		json.Unmarshal(w.Body.Bytes(), &p)
		if p.NextCursor == nil {
			break
		}
		query.Set("cursor", *p.NextCursor)
	}

	if !slices.Equal(walked, want) {
		t.Errorf("walked %v, want %v", walked, want)
	}
}
