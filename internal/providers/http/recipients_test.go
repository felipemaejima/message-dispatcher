package http

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
	"github.com/gin-gonic/gin"
)

// withRecipients returns a router whose Recipients are the fake store given and
// which also knows globexKey.
func withRecipients(recipients *portstest.Recipients) *gin.Engine {
	s := testServices()
	keys := s.Keys.(*portstest.Keys)
	keys.Stored = append(keys.Stored, portstest.Key{Key: domain.Key{ID: "00000000-0000-0000-0000-000000000099", Project: "globex",
		Scope: domain.ScopeManage, Prefix: domain.KeyPrefix(globexKey)}, Hash: domain.HashKey(globexKey)})
	s.Recipients = application.NewRecipients(recipients)
	return router(newTestLogger(), s)
}

func TestIntegratedSystemRegistersARecipientWithASlashAndReadsItBackAtItsLocation(t *testing.T) {
	r := withRecipients(&portstest.Recipients{})
	before := time.Now().Truncate(time.Microsecond)

	w := postAs(r, "/v1/recipients", "Bearer "+manageKey, `{"external_id": "a/b", "addresses": {"email": "a@b.com"}, "attributes": {"plan": "free"}}`)

	if w.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s, want 201", w.Code, w.Body.String())
	}
	location := w.Header().Get("Location")
	if location != "/v1/recipients/a%2Fb" {
		t.Errorf("Location %q, want /v1/recipients/a%%2Fb", location)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %s: %v", w.Body.String(), err)
	}
	if len(body) != 5 || body["external_id"] != "a/b" || body["addresses"].(map[string]any)["email"] != "a@b.com" ||
		body["attributes"].(map[string]any)["plan"] != "free" || body["created_at"] != body["updated_at"] {
		t.Errorf("body %v, want the read form of the Recipient", body)
	}
	if at, err := time.Parse(time.RFC3339Nano, body["created_at"].(string)); err != nil || at.Before(before) || at.After(time.Now()) {
		t.Errorf("created_at %v (%v), want the moment of the request", body["created_at"], err)
	}

	read := get(r, location, "Bearer "+manageKey)

	if read.Code != http.StatusOK || read.Body.String() != w.Body.String() {
		t.Errorf("GET %s: status %d, body %s, want 200 with %s", location, read.Code, read.Body.String(), w.Body.String())
	}
}

func TestIntegratedSystemReachesEachRecipientAtItsLocationAndNoNeighbour(t *testing.T) {
	for id, neighbour := range map[string]string{"a/b+c": "a/b c", "a+b": "a b", "100%": "100%25", "a%2Fb": "a/b"} {
		recipients := &portstest.Recipients{Stored: []domain.RegisteredRecipient{storedRecipient("acme", neighbour)}}
		r := withRecipients(recipients)

		location := postAs(r, "/v1/recipients", "Bearer "+manageKey, `{"external_id": "`+id+`"}`).Header().Get("Location")

		for _, w := range []*httptest.ResponseRecorder{
			get(r, location, "Bearer "+manageKey),
			patchAs(r, location, "Bearer "+manageKey, `{"attributes": {"plan": "pro"}}`),
		} {
			var body map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &body); w.Code != http.StatusOK || err != nil || body["external_id"] != id {
				t.Errorf("%s at %s: status %d, body %s, want 200 with %q", id, location, w.Code, w.Body.String(), id)
			}
		}
		if w := deleteAs(r, location, "Bearer "+manageKey); w.Code != http.StatusNoContent {
			t.Errorf("DELETE %s: status %d, body %s, want 204", location, w.Code, w.Body.String())
		}
		if len(recipients.Stored) != 1 || recipients.Stored[0].ExternalID != neighbour || len(recipients.Stored[0].Attributes) != 0 {
			t.Errorf("%s: stored %v, want only %q, untouched", id, recipients.Stored, neighbour)
		}
	}
}

func TestIntegratedSystemEscapingAPlusInThePathReachesTheRecipientWithIt(t *testing.T) {
	r := withRecipients(&portstest.Recipients{Stored: []domain.RegisteredRecipient{storedRecipient("acme", "a+b"), storedRecipient("acme", "a/b+c")}})

	for path, id := range map[string]string{"/v1/recipients/a%2Bb": "a+b", "/v1/recipients/a%2Fb%2Bc": "a/b+c"} {
		w := get(r, path, "Bearer "+manageKey)

		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); w.Code != http.StatusOK || err != nil || body["external_id"] != id {
			t.Errorf("GET %s: status %d, body %s, want 200 with %q", path, w.Code, w.Body.String(), id)
		}
	}
}

func TestPublishKeyReachesNoRecipientRoute(t *testing.T) {
	r := withRecipients(&portstest.Recipients{Stored: []domain.RegisteredRecipient{storedRecipient("acme", "u1")}})

	for _, w := range []*httptest.ResponseRecorder{
		postAs(r, "/v1/recipients", "Bearer "+publishKey, `{"external_id": "u2"}`),
		get(r, "/v1/recipients", "Bearer "+publishKey),
		get(r, "/v1/recipients/u1", "Bearer "+publishKey),
		patchAs(r, "/v1/recipients/u1", "Bearer "+publishKey, `{"attributes": {"plan": "pro"}}`),
		deleteAs(r, "/v1/recipients/u1", "Bearer "+publishKey),
	} {
		if w.Code != http.StatusForbidden || problemBody(t, w)["type"] != problemsURL+"forbidden" {
			t.Errorf("status %d, body %s, want 403 forbidden", w.Code, w.Body.String())
		}
	}
}

// storedRecipient is the Recipient externalID of project, with an email and a phone.
func storedRecipient(project, externalID string) domain.RegisteredRecipient {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return domain.RegisteredRecipient{Project: project, ExternalID: externalID,
		Addresses: map[string]string{"email": "a@b.com", "phone": "+5511999999999"}, Attributes: map[string]any{}, CreatedAt: at, UpdatedAt: at}
}

// jsonList is a JSON array of n ones.
func jsonList(n int) string { return "[" + strings.TrimSuffix(strings.Repeat("1,", n), ",") + "]" }

// manyKeys is a JSON object of n keys, named prefix and a number.
func manyKeys(prefix string, n int) string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf(`"%s%d": 1`, prefix, i)
	}
	return "{" + strings.Join(keys, ",") + "}"
}

func TestIntegratedSystemRegisteringARecipientOutOfTheRulesGets400ListingEachFieldAndNothingStored(t *testing.T) {
	for body, want := range map[string][]string{
		`{"external_id": "u1", "attributes": {"tags": ` + jsonList(1001) + `}}`:           {"attributes.tags too_many_items"},
		`{"external_id": "u1", "attributes": ` + manyKeys("k", 1001) + `}`:                {"attributes too_many_items"},
		`{"external_id": "u1", "attributes": {"a\u0000": ` + jsonList(1001) + `}}`:        {"attributes nul"},
		`{"external_id": "` + strings.Repeat("é", 256) + `"}`:                             {"external_id max"},
		`{"external_id": "u\u0001"}`:                                                      {"external_id control"},
		`{"external_id": "u\u0085"}`:                                                      {"external_id control"},
		`{}`:                                                                              {"external_id min"},
		`{"external_id": "u1", "addresses": {"e-mail": "a@b.com"}}`:                       {"addresses.e-mail pattern"},
		`{"external_id": "u1", "addresses": {"email": ""}}`:                               {"addresses.email required"},
		`{"external_id": "u1", "addresses": {"email": null}}`:                             {"addresses.email required"},
		`{"external_id": "u1", "addresses": {"phone": 5511999999999}}`:                    {"addresses.phone type"},
		`{"external_id": "u1", "addresses": {"email": "a\u0000b"}}`:                       {"addresses.email control"},
		`{"external_id": "", "addresses": {"Email": 1, "phone": "+55"}}`:                  {"external_id min", "addresses.Email pattern", "addresses.Email type"},
		`{"external_id": "u1", "name": "Carol"}`:                                          {"<nil> unknown"},
		`{"external_id": "u1", "attributes": {"a": {"b": ["x\u0000"]}}}`:                  {"attributes nul"},
		`{"external_id": "u1", "attributes": {"n": [1e131071]}}`:                          {"attributes range"},
		`{"external_id": "u1", "addresses": {"Email": "a"}, "attributes": {"n": 1e-100}}`: {"addresses.Email pattern", "attributes range"},
		`{"external_id": "u1", "attributes": ["plan"]}`:                                   {"<nil> json"},
		`{"external_id": "u1", "addresses": "a@b.com"}`:                                   {"<nil> json"},
		`{"external_id": "` + strings.Repeat("é", 255) + `", "addresses": {"x": "1"}} {}`: {"<nil> json"},
	} {
		recipients := &portstest.Recipients{}

		w := postAs(withRecipients(recipients), "/v1/recipients", "Bearer "+manageKey, body)

		if w.Code != http.StatusBadRequest || problemBody(t, w)["type"] != problemsURL+"validation" {
			t.Errorf("%.80s: status %d, body %s, want 400 validation", body, w.Code, w.Body.String())
			continue
		}
		if got := fieldErrors(t, w); !slices.Equal(got, want) {
			t.Errorf("%.80s: errors %q, want %q", body, got, want)
		}
		if len(recipients.Stored) != 0 || len(recipients.Audit) != 0 {
			t.Errorf("%.80s: stored %v, want nothing", body, recipients.Stored)
		}
	}
}

func TestIntegratedSystemRegisteringAnExternalIDTakenInItsProjectGets409AndAnotherProjectMayUseIt(t *testing.T) {
	recipients := &portstest.Recipients{Stored: []domain.RegisteredRecipient{storedRecipient("acme", "u1")}}
	r := withRecipients(recipients)

	taken := postAs(r, "/v1/recipients", "Bearer "+adminKey, `{"external_id": "u1"}`)
	elsewhere := postAs(r, "/v1/recipients", "Bearer "+globexKey, `{"external_id": "u1"}`)

	if taken.Code != http.StatusConflict || problemBody(t, taken)["type"] != problemsURL+"already-exists" {
		t.Errorf("same Project: status %d, body %s, want 409 already-exists", taken.Code, taken.Body.String())
	}
	if elsewhere.Code != http.StatusCreated {
		t.Errorf("other Project: status %d, body %s, want 201", elsewhere.Code, elsewhere.Body.String())
	}
	if len(recipients.Stored) != 2 || len(recipients.Audit) != 1 {
		t.Errorf("stored %v, audit %v: want the globex one added, with one entry", recipients.Stored, recipients.Audit)
	}
}

func TestIntegratedSystemReadingARecipientOfAnotherProjectOrOutOfTheRuleGets404(t *testing.T) {
	r := withRecipients(&portstest.Recipients{Stored: []domain.RegisteredRecipient{storedRecipient("globex", "u1")}})

	for _, path := range []string{"/v1/recipients/u1", "/v1/recipients/u%01", "/v1/recipients/u%FF", "/v1/recipients/" + strings.Repeat("a", 256)} {
		for _, w := range []*httptest.ResponseRecorder{
			get(r, path, "Bearer "+manageKey),
			patchAs(r, path, "Bearer "+manageKey, `{"attributes": {"plan": "pro"}}`),
			deleteAs(r, path, "Bearer "+manageKey),
		} {
			if w.Code != http.StatusNotFound || problemBody(t, w)["type"] != problemsURL+"not-found" {
				t.Errorf("%.40s: status %d, body %s, want 404 not-found", path, w.Code, w.Body.String())
			}
		}
	}
}

func TestIntegratedSystemRegisteringWithoutAddressesNorAttributesReadsEmptyObjectsAndLeavesItsAuditEntry(t *testing.T) {
	recipients := &portstest.Recipients{}

	w := postAs(withRecipients(recipients), "/v1/recipients", "Bearer "+adminKey, `{"external_id": "u1", "attributes": null}`)

	if w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"addresses":{},"attributes":{}`) {
		t.Fatalf("status %d, body %s, want 201 with addresses and attributes {}", w.Code, w.Body.String())
	}
	if len(recipients.Audit) != 1 {
		t.Fatalf("audit %v, want one entry", recipients.Audit)
	}
	entry := recipients.Audit[0]
	after, _ := json.Marshal(entry.After)
	if entry.Project != "acme" || entry.Actor != (domain.Actor{Type: "project_key", ID: keyIDs[adminKey]}) || entry.Action != "create" ||
		entry.ResourceType != "recipient" || entry.ResourceID != "u1" || entry.Before != nil || !entry.OccurredAt.Equal(recipients.Stored[0].CreatedAt) {
		t.Errorf("audit entry %+v, want create of recipient u1 by the admin key at the creation instant", entry)
	}
	if string(after) != w.Body.String() {
		t.Errorf("audit after %s, want the read form the client got, %s", after, w.Body.String())
	}
}

func TestIntegratedSystemDeletingARecipientFreesItsExternalIDAndAuditsTheDeletion(t *testing.T) {
	recipients := &portstest.Recipients{Stored: []domain.RegisteredRecipient{storedRecipient("acme", "a/b")}}
	r := withRecipients(recipients)

	w := deleteAs(r, "/v1/recipients/a%2Fb", "Bearer "+manageKey)

	if w.Code != http.StatusNoContent || len(recipients.Stored) != 0 {
		t.Fatalf("status %d, stored %v, want 204 and nothing stored", w.Code, recipients.Stored)
	}
	entry := recipients.Audit[0]
	before, _ := json.Marshal(entry.Before)
	if entry.Action != "delete" || entry.ResourceType != "recipient" || entry.ResourceID != "a/b" || entry.After != nil ||
		!strings.Contains(string(before), `"addresses":{"email":"a@b.com","phone":"+5511999999999"}`) {
		t.Errorf("audit %+v (before %s), want delete of recipient a/b with the read form before", entry, before)
	}
	if again := postAs(r, "/v1/recipients", "Bearer "+manageKey, `{"external_id": "a/b"}`); again.Code != http.StatusCreated {
		t.Errorf("re-registering: status %d, want 201, the external_id free at once", again.Code)
	}
}

func TestIntegratedSystemListsItsProjectsRecipientsByExternalIDPageByPage(t *testing.T) {
	recipients := &portstest.Recipients{}
	for _, id := range []string{"u2", "globex-only", "U1", "u10", "u1"} {
		project := "acme"
		if id == "globex-only" {
			project = "globex"
		}
		recipients.Stored = append(recipients.Stored, storedRecipient(project, id))
	}
	r := withRecipients(recipients)

	var ids []string
	path := "/v1/recipients?limit=2"
	for range 3 {
		w := get(r, path, "Bearer "+manageKey)
		var p struct {
			Data []struct {
				ExternalID string `json:"external_id"`
			} `json:"data"`
			NextCursor *string `json:"next_cursor"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatalf("GET %s: status %d, body %s", path, w.Code, w.Body.String())
		}
		for _, d := range p.Data {
			ids = append(ids, d.ExternalID)
		}
		if p.NextCursor == nil {
			break
		}
		path = "/v1/recipients?limit=2&cursor=" + *p.NextCursor
	}

	if want := []string{"U1", "u1", "u10", "u2"}; !slices.Equal(ids, want) {
		t.Errorf("listed %v, want %v", ids, want)
	}
}

func TestIntegratedSystemListingRecipientsWithAForgedCursorGets400(t *testing.T) {
	r := withRecipients(&portstest.Recipients{})
	req := httptest.NewRequest(http.MethodGet, "/v1/recipients", nil)
	forged, _ := json.Marshal(cursor{Filters: filters(&gin.Context{Request: req}), Key: json.RawMessage(`"u\u0001"`)})

	w := get(r, "/v1/recipients?cursor="+base64.RawURLEncoding.EncodeToString(forged), "Bearer "+manageKey)

	if w.Code != http.StatusBadRequest || problemBody(t, w)["type"] != problemsURL+"validation" {
		t.Errorf("status %d, body %s, want 400 validation", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemPatchingARecipientRemovesAnAddressAddsAnAttributeAndAuditsOnlyAChange(t *testing.T) {
	recipients := &portstest.Recipients{Stored: []domain.RegisteredRecipient{storedRecipient("acme", "u1")}}
	r := withRecipients(recipients)
	const patch = `{"addresses": {"phone": null}, "attributes": {"plan": "pro"}}`
	before := time.Now().Truncate(time.Microsecond)

	w := patchAs(r, "/v1/recipients/u1", "Bearer "+manageKey, patch)

	if w.Code != http.StatusOK {
		t.Fatalf("status %d, body %s, want 200", w.Code, w.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if a := body["addresses"].(map[string]any); len(a) != 1 || a["email"] != "a@b.com" {
		t.Errorf("addresses %v, want only the email", a)
	}
	if a := body["attributes"].(map[string]any); len(a) != 1 || a["plan"] != "pro" {
		t.Errorf("attributes %v, want the plan", a)
	}
	if at, err := time.Parse(time.RFC3339Nano, body["updated_at"].(string)); err != nil || at.Before(before) || body["created_at"] != "2026-01-02T03:04:05Z" {
		t.Errorf("updated_at %v, created_at %v: want the moment of the request and the creation kept", body["updated_at"], body["created_at"])
	}
	if len(recipients.Audit) != 1 {
		t.Fatalf("audit %v, want one entry", recipients.Audit)
	}
	entry := recipients.Audit[0]
	beforeJSON, _ := json.Marshal(entry.Before)
	afterJSON, _ := json.Marshal(entry.After)
	if entry.Project != "acme" || entry.Actor != (domain.Actor{Type: "project_key", ID: keyIDs[manageKey]}) || entry.Action != "update" ||
		entry.ResourceType != "recipient" || entry.ResourceID != "u1" || !strings.Contains(string(beforeJSON), `"phone":"+5511999999999"`) ||
		string(afterJSON) != w.Body.String() || !entry.OccurredAt.Equal(recipients.Stored[0].UpdatedAt) {
		t.Errorf("audit %+v (before %s, after %s), want update of recipient u1, before the old read form, after the new one", entry, beforeJSON, afterJSON)
	}

	again := patchAs(r, "/v1/recipients/u1", "Bearer "+manageKey, patch)

	if again.Code != http.StatusOK || again.Body.String() != w.Body.String() || len(recipients.Audit) != 1 {
		t.Errorf("repeated: status %d, body %s, audit %d entries: want 200 with the same Recipient and no new entry", again.Code, again.Body.String(), len(recipients.Audit))
	}
}

func TestIntegratedSystemPatchingWithNullEmptiesAFieldAndAnAbsentFieldStays(t *testing.T) {
	stored := storedRecipient("acme", "u1")
	stored.Attributes = map[string]any{"plan": "free", "prefs": map[string]any{"lang": "pt", "tz": "BRT"}}
	recipients := &portstest.Recipients{Stored: []domain.RegisteredRecipient{stored}}
	r := withRecipients(recipients)

	w := patchAs(r, "/v1/recipients/u1", "Bearer "+manageKey, `{"attributes": {"prefs": {"tz": null}, "tags": ["a"]}}`)

	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"addresses":{"email":"a@b.com","phone":"+5511999999999"}`) ||
		!strings.Contains(w.Body.String(), `"attributes":{"plan":"free","prefs":{"lang":"pt"},"tags":["a"]}`) {
		t.Errorf("status %d, body %s, want addresses kept and attributes merged", w.Code, w.Body.String())
	}

	w = patchAs(r, "/v1/recipients/u1", "Bearer "+manageKey, `{"addresses": null, "attributes": null}`)

	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"addresses":{},"attributes":{}`) {
		t.Errorf("status %d, body %s, want both emptied", w.Code, w.Body.String())
	}

	for _, noop := range []string{`{}`, `{"addresses": null}`, `{"addresses": {"phone": null}}`} {
		if w := patchAs(r, "/v1/recipients/u1", "Bearer "+manageKey, noop); w.Code != http.StatusOK || len(recipients.Audit) != 2 {
			t.Errorf("%s: status %d, audit %d entries, want 200 without a new entry", noop, w.Code, len(recipients.Audit))
		}
	}
}

func TestIntegratedSystemPatchingAnAttributeKeepsEveryDigitOfTheOthers(t *testing.T) {
	recipients := &portstest.Recipients{}
	r := withRecipients(recipients)
	postAs(r, "/v1/recipients", "Bearer "+manageKey, `{"external_id": "u1", "attributes": {"crm_id": 12345678901234567890, "score": 1.50}}`)

	w := patchAs(r, "/v1/recipients/u1", "Bearer "+manageKey, `{"attributes": {"plan": "pro"}}`)

	if !strings.Contains(w.Body.String(), `"attributes":{"crm_id":12345678901234567890,"plan":"pro","score":1.50}`) {
		t.Errorf("body %s, want crm_id and score as sent", w.Body.String())
	}
}

func TestIntegratedSystemPatchingARecipientOutOfTheRulesGets400AndNothingChanges(t *testing.T) {
	for body, want := range map[string][]string{
		`{"external_id": "u2"}`:                     {"<nil> unknown"},
		`{"addresses": {"e-mail": "a@b.com"}}`:      {"addresses.e-mail pattern"},
		`{"addresses": {"email": ""}}`:              {"addresses.email required"},
		`{"addresses": {"phone": 5511999999999}}`:   {"addresses.phone type"},
		`{"addresses": {"email": {"work": "x"}}}`:   {"addresses.email type"},
		`{"addresses": ["a@b.com"]}`:                {"<nil> json"},
		`{"attributes": "pro"}`:                     {"<nil> json"},
		`{"addresses": {"Email": null, "x": "\t"}}`: {"addresses.Email pattern", "addresses.x control"},
		`{"attributes": {"plan": {"n": 1e131071}}}`: {"attributes range"},
		`{"attributes": {"plan\u0000": "pro"}}`:     {"attributes nul"},
		`{"addresses": {"x": ""}, "attributes": {"n": 1` + strings.Repeat("0", 100) + `}}`: {"addresses.x required", "attributes range"},
	} {
		recipients := &portstest.Recipients{Stored: []domain.RegisteredRecipient{storedRecipient("acme", "u1")}}

		w := patchAs(withRecipients(recipients), "/v1/recipients/u1", "Bearer "+manageKey, body)

		if w.Code != http.StatusBadRequest || problemBody(t, w)["type"] != problemsURL+"validation" {
			t.Errorf("%s: status %d, body %s, want 400 validation", body, w.Code, w.Body.String())
			continue
		}
		if got := fieldErrors(t, w); !slices.Equal(got, want) {
			t.Errorf("%s: errors %q, want %q", body, got, want)
		}
		if len(recipients.Audit) != 0 || len(recipients.Stored[0].Addresses) != 2 {
			t.Errorf("%s: stored %v, want it unchanged", body, recipients.Stored)
		}
	}
}

// 900 keys stored and 200 new pass alone and sum 1,100: the result counts.
func TestIntegratedSystemPatchingAttributesWhoseMergePasses1000KeysGets400AndNothingChanges(t *testing.T) {
	stored := storedRecipient("acme", "u1")
	stored.Attributes = map[string]any{}
	for i := range 900 {
		stored.Attributes[fmt.Sprintf("old%d", i)] = json.Number("1")
	}
	recipients := &portstest.Recipients{Stored: []domain.RegisteredRecipient{stored}}
	r := withRecipients(recipients)

	w := patchAs(r, "/v1/recipients/u1", "Bearer "+manageKey, `{"attributes": `+manyKeys("new", 200)+`}`)

	if w.Code != http.StatusBadRequest || problemBody(t, w)["type"] != problemsURL+"validation" {
		t.Fatalf("status %d, body %.300s, want 400 validation", w.Code, w.Body.String())
	}
	if got := fieldErrors(t, w); !slices.Equal(got, []string{"attributes too_many_items"}) {
		t.Errorf("errors %q, want attributes too_many_items", got)
	}
	if len(recipients.Audit) != 0 || len(recipients.Stored[0].Attributes) != 900 {
		t.Errorf("%d attributes stored, audit %v, want the 900 unchanged", len(recipients.Stored[0].Attributes), recipients.Audit)
	}

	if w := patchAs(r, "/v1/recipients/u1", "Bearer "+manageKey, `{"attributes": `+manyKeys("new", 100)+`}`); w.Code != http.StatusOK {
		t.Errorf("1,000 keys: status %d, body %.300s, want 200", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemPatchingOnlyAnAddressOfARecipientStoredOverTheLimitGetsItChanged(t *testing.T) {
	stored := storedRecipient("acme", "u1")
	stored.Attributes = map[string]any{}
	for i := range 1100 {
		stored.Attributes[fmt.Sprintf("old%d", i)] = json.Number("1")
	}
	recipients := &portstest.Recipients{Stored: []domain.RegisteredRecipient{stored}}

	w := patchAs(withRecipients(recipients), "/v1/recipients/u1", "Bearer "+manageKey, `{"addresses": {"email": "new@b.com"}}`)

	if w.Code != http.StatusOK || recipients.Stored[0].Addresses["email"] != "new@b.com" {
		t.Errorf("status %d, body %.300s, want 200 with the email changed", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemPatchingAsMergePatchJSONIsReadAsJSON(t *testing.T) {
	recipients := &portstest.Recipients{Stored: []domain.RegisteredRecipient{storedRecipient("acme", "u1")}}
	for _, contentType := range []string{"application/merge-patch+json", "text/plain", ""} {
		req := httptest.NewRequest(http.MethodPatch, "/v1/recipients/u1", strings.NewReader(`{"attributes": {"ct": "`+contentType+`"}}`))
		req.Header.Set("Authorization", "Bearer "+manageKey)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}

		w := do(withRecipients(recipients), req)

		if w.Code != http.StatusOK || recipients.Stored[0].Attributes["ct"] != contentType {
			t.Errorf("%q: status %d, body %s, want 200 with the patch applied", contentType, w.Code, w.Body.String())
		}
	}
}
