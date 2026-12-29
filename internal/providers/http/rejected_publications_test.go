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
	"github.com/gin-gonic/gin"
)

// withRejected returns a router whose history holds rows and which also knows globexKey.
func withRejected(rows ...domain.RejectedPublication) *gin.Engine {
	s := testServices()
	keys := s.Keys.(*portstest.Keys)
	keys.Stored = append(keys.Stored, portstest.Key{Key: domain.Key{ID: "00000000-0000-0000-0000-000000000099", Project: "globex",
		Scope: domain.ScopeManage, Prefix: domain.KeyPrefix(globexKey)}, Hash: domain.HashKey(globexKey)})
	s.HistoryReader = &portstest.History{Rejected: rows}
	return router(newTestLogger(), s)
}

// rejected is a rejection of project, out_of_window, received at the minute given of 2026-01-02 03h.
func rejected(project string, id int64, minute int) domain.RejectedPublication {
	return domain.RejectedPublication{ID: id, Project: project, ReceivedAt: time.Date(2026, 1, 2, 3, minute, 0, 0, time.UTC),
		Reason: domain.ReasonOutOfWindow}
}

// rejectedIDs is the ids of the page in w.
func rejectedIDs(t *testing.T, w *httptest.ResponseRecorder) []int64 {
	t.Helper()
	var p struct {
		Data []struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &p) != nil {
		t.Fatalf("status %d, body %s, want a page", w.Code, w.Body.String())
	}
	ids := []int64{}
	for _, i := range p.Data {
		ids = append(ids, i.ID)
	}
	return ids
}

func TestIntegratedSystemSeesWhyTheWorkerRefusedItsPublications(t *testing.T) {
	id := uuid.MustParse("0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b")
	invalid := rejected("acme", 8, 5)
	invalid.PublicationID, invalid.Reason, invalid.Errors = &id, domain.ReasonInvalid, domain.FieldErrors{{Field: "to", Rule: "min"}}
	r := withRejected(rejected("acme", 7, 4), invalid)

	for _, key := range []string{publishKey, manageKey, adminKey} {
		w := get(r, "/v1/rejected-publications?from=2026-01-01T00:00:00Z", "Bearer "+key)

		want := `{"data":[{"id":8,"received_at":"2026-01-02T03:05:00Z","publication_id":"` + id.String() + `",` +
			`"reason":"invalid","errors":[{"field":"to","rule":"min"}]},` +
			`{"id":7,"received_at":"2026-01-02T03:04:00Z","publication_id":null,"reason":"out_of_window","errors":null}],` +
			`"next_cursor":null}`
		if w.Code != 200 || w.Body.String() != want {
			t.Errorf("%s: status %d, body %s\nwant 200, %s", key[:12], w.Code, w.Body.String(), want)
		}
	}
}

func TestIntegratedSystemReadsOnlyTheRejectionsOfItsKeysProjectWithinTheInterval(t *testing.T) {
	r := withRejected(rejected("acme", 1, 4), rejected("globex", 2, 5), rejected("acme", 3, 6))

	for key, want := range map[string][]int64{publishKey: {3, 1}, globexKey: {2}} {
		if got := rejectedIDs(t, get(r, "/v1/rejected-publications?from=2026-01-01T00:00:00Z&project=globex", "Bearer "+key)); !slices.Equal(got, want) {
			t.Errorf("%s: ids %v, want %v", key[:12], got, want)
		}
	}
	if got := rejectedIDs(t, get(r, "/v1/rejected-publications?from=2026-01-02T03:04:00Z&to=2026-01-02T03:06:00Z", "Bearer "+publishKey)); !slices.Equal(got, []int64{1}) {
		t.Errorf("from 03:04 to 03:06: ids %v, want [1]", got)
	}
	if w := get(r, "/v1/rejected-publications?from=2026-01-01T00:00:00Z", "Bearer "+instanceKey); w.Code != http.StatusForbidden {
		t.Errorf("Instance key: status %d, want 403", w.Code)
	}
}

func TestIntegratedSystemReadingRejectionsWithoutAValidFromOrToGets400(t *testing.T) {
	r := withRejected(rejected("acme", 7, 4))
	for query, detail := range map[string]string{
		"":                                    "from is required, in RFC 3339",
		"?from=2026-01-01":                    "from is required, in RFC 3339",
		"?from=2026-01-01T00:00:00Z&to=today": "to must be RFC 3339",
	} {
		w := get(r, "/v1/rejected-publications"+query, "Bearer "+publishKey)

		body := problemBody(t, w)
		if w.Code != 400 || body["type"] != problemsURL+"validation" || body["detail"] != detail {
			t.Errorf("%q: status %d, body %v, want 400 validation %q", query, w.Code, body, detail)
		}
	}
}

func TestIntegratedSystemWalksTheRejectionsNewestFirstPageByPage(t *testing.T) {
	var rows []domain.RejectedPublication
	for id := range int64(5) { // ids 1..5, the last three in the same minute
		rows = append(rows, rejected("acme", id+1, min(int(id), 2)))
	}
	r := withRejected(rows...)
	query := url.Values{"from": {"2026-01-01T00:00:00Z"}, "limit": {"2"}}
	var walked []int64
	for range 10 {
		w := get(r, "/v1/rejected-publications?"+query.Encode(), "Bearer "+publishKey)
		walked = append(walked, rejectedIDs(t, w)...)
		var p struct {
			NextCursor *string `json:"next_cursor"`
		}
		json.Unmarshal(w.Body.Bytes(), &p)
		if p.NextCursor == nil {
			break
		}
		query.Set("cursor", *p.NextCursor)
	}

	if want := []int64{5, 4, 3, 2, 1}; !slices.Equal(walked, want) {
		t.Errorf("walked %v, want %v", walked, want)
	}
}
