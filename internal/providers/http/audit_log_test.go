package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
	"github.com/gin-gonic/gin"
)

// globexKey is a manage key of another Project, globex.
const globexKey = "mdk_globex00000000000000000000000000000000000"

// withAuditLog returns a router whose audit_log is rows and which also knows globexKey.
func withAuditLog(rows ...portstest.AuditRow) *gin.Engine {
	s := testServices()
	keys := s.Keys.(*portstest.Keys)
	keys.Stored = append(keys.Stored, portstest.Key{Key: domain.Key{ID: "00000000-0000-0000-0000-000000000099", Project: "globex",
		Scope: domain.ScopeManage, Prefix: domain.KeyPrefix(globexKey)}, Hash: domain.HashKey(globexKey)})
	s.AuditLog = &portstest.AuditLog{Stored: rows}
	return router(newTestLogger(), s)
}

// auditRow is a row of project made by the Instance key at the minute given of 2026-01-02 03h.
func auditRow(project string, id int64, minute int) portstest.AuditRow {
	return portstest.AuditRow{Project: project, AuditItem: domain.AuditItem{
		ID:           id,
		OccurredAt:   time.Date(2026, 1, 2, 3, minute, 0, 0, time.UTC),
		Actor:        domain.Actor{Type: "instance_key", ID: keyIDs[instanceKey]},
		Action:       "create",
		ResourceType: "project",
		ResourceID:   project,
		After:        json.RawMessage(`{"slug": "` + project + `"}`),
	}}
}

func TestIntegratedSystemReadsEachAuditRowOfItsProjectWithActorAndBeforeAndAfter(t *testing.T) {
	r := withAuditLog(auditRow("acme", 7, 4))

	w := get(r, "/v1/audit-log?from=2026-01-01T00:00:00Z", "Bearer "+manageKey)

	want := `{"data":[{"id":7,"occurred_at":"2026-01-02T03:04:00Z",` +
		`"actor":{"type":"instance_key","id":"` + keyIDs[instanceKey] + `"},` +
		`"action":"create","resource_type":"project","resource_id":"acme",` +
		`"before":null,"after":{"slug":"acme"}}],"next_cursor":null}`
	if w.Code != 200 || w.Body.String() != want {
		t.Errorf("status %d, body %s\nwant 200, %s", w.Code, w.Body.String(), want)
	}
}

func TestIntegratedSystemReadingTheAuditWithoutAValidFromOrToGets400(t *testing.T) {
	r := withAuditLog(auditRow("acme", 7, 4))
	for query, detail := range map[string]string{
		"":                                    "from is required, in RFC 3339",
		"?from=":                              "from is required, in RFC 3339",
		"?from=2026-01-01":                    "from is required, in RFC 3339",
		"?from=2026-01-01T00:00:00Z&to=today": "to must be RFC 3339",
	} {
		w := get(r, "/v1/audit-log"+query, "Bearer "+manageKey)

		body := problemBody(t, w)
		if w.Code != 400 || body["type"] != problemsURL+"validation" || body["detail"] != detail || body["errors"] != nil {
			t.Errorf("%q: status %d, body %v, want 400 validation %q", query, w.Code, body, detail)
		}
	}
}

// auditIDs is the ids of the page in w.
func auditIDs(t *testing.T, w *httptest.ResponseRecorder) []int64 {
	t.Helper()
	var p struct {
		Data []domain.AuditItem `json:"data"`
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

func TestIntegratedSystemReadsOnlyTheAuditOfItsKeysProjectWhateverTheRequestNames(t *testing.T) {
	byProjectKey := auditRow("acme", 3, 6)
	byProjectKey.Actor = domain.Actor{Type: "project_key", ID: keyIDs[adminKey]}
	r := withAuditLog(auditRow("acme", 1, 4), auditRow("globex", 2, 5), byProjectKey)

	for key, want := range map[string][]int64{manageKey: {3, 1}, adminKey: {3, 1}, globexKey: {2}} {
		req := httptest.NewRequest(http.MethodGet, "/v1/audit-log?from=2026-01-01T00:00:00Z&project=globex&project=acme", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("X-Project", "globex")

		if got := auditIDs(t, do(r, req)); !slices.Equal(got, want) {
			t.Errorf("%s: ids %v, want %v", key[:12], got, want)
		}
	}
}

func TestIntegratedSystemNarrowsTheAuditByIntervalResourceAndActor(t *testing.T) {
	key := auditRow("acme", 3, 6)
	key.Actor = domain.Actor{Type: "project_key", ID: keyIDs[adminKey]}
	key.Action, key.ResourceType, key.ResourceID = "revoke", "project_key", keyIDs[publishKey]
	r := withAuditLog(auditRow("acme", 1, 4), auditRow("acme", 2, 5), key)

	for query, want := range map[string][]int64{
		"from=2026-01-02T03:05:00Z":                              {3, 2},
		"from=2026-01-02T03:04:00Z&to=2026-01-02T03:06:00Z":      {2, 1},
		"from=2026-01-02T03:04:00Z&to=":                          {3, 2, 1},
		"from=2026-01-01T00:00:00Z&to=2026-01-02T03:04:00Z":      {},
		"from=2026-01-01T00:00:00Z&resource_type=project_key":    {3},
		"from=2026-01-01T00:00:00Z&resource_id=acme":             {2, 1},
		"from=2026-01-01T00:00:00Z&resource_id=":                 {3, 2, 1},
		"from=2026-01-01T00:00:00Z&actor_id=" + keyIDs[adminKey]: {3},
		"from=2026-01-01T00:00:00Z&actor_id=not-a-uuid":          {},
	} {
		if got := auditIDs(t, get(r, "/v1/audit-log?"+query, "Bearer "+manageKey)); !slices.Equal(got, want) {
			t.Errorf("%s: ids %v, want %v", query, got, want)
		}
	}
}

func TestIntegratedSystemWalksTheAuditNewestFirstPageByPage(t *testing.T) {
	var rows []portstest.AuditRow
	for id := range int64(7) { // ids 1..7, the last four in the same minute
		rows = append(rows, auditRow("acme", id+1, min(int(id), 3)))
	}
	r := withAuditLog(rows...)
	query := url.Values{"from": {"2026-01-01T00:00:00Z"}, "limit": {"2"}}
	var walked []int64
	for range 10 {
		w := get(r, "/v1/audit-log?"+query.Encode(), "Bearer "+manageKey)
		walked = append(walked, auditIDs(t, w)...)
		var p struct {
			NextCursor *string `json:"next_cursor"`
		}
		json.Unmarshal(w.Body.Bytes(), &p)
		if p.NextCursor == nil {
			break
		}
		query.Set("cursor", *p.NextCursor)
	}

	if want := []int64{7, 6, 5, 4, 3, 2, 1}; !slices.Equal(walked, want) {
		t.Errorf("walked %v, want %v", walked, want)
	}
	query.Set("resource_type", "project")
	if w := get(r, "/v1/audit-log?"+query.Encode(), "Bearer "+manageKey); w.Code != http.StatusBadRequest {
		t.Errorf("cursor with another filter: status %d, want 400", w.Code)
	}
}
