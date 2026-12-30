package http

import (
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

// withGroups returns a router whose Groups are the fake store given and which
// also knows globexKey.
func withGroups(groups *portstest.Groups) *gin.Engine {
	s := testServices()
	keys := s.Keys.(*portstest.Keys)
	keys.Stored = append(keys.Stored, portstest.Key{Key: domain.Key{ID: "00000000-0000-0000-0000-000000000099", Project: "globex",
		Scope: domain.ScopeManage, Prefix: domain.KeyPrefix(globexKey)}, Hash: domain.HashKey(globexKey)})
	s.Groups = application.NewGroups(groups)
	return router(newTestLogger(), s)
}

func TestIntegratedSystemCreatesAGroupAndReadsItBackAtItsLocation(t *testing.T) {
	groups := &portstest.Groups{}
	r := withGroups(groups)
	before := time.Now().Truncate(time.Microsecond)

	w := postAs(r, "/v1/groups", "Bearer "+manageKey, `{"key": "vip-customers"}`)

	if w.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s, want 201", w.Code, w.Body.String())
	}
	if location := w.Header().Get("Location"); location != "/v1/groups/vip-customers" {
		t.Errorf("Location %q, want /v1/groups/vip-customers", location)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %s: %v", w.Body.String(), err)
	}
	if len(body) != 2 || body["key"] != "vip-customers" {
		t.Errorf("body %v, want {key, created_at}", body)
	}
	if at, err := time.Parse(time.RFC3339Nano, body["created_at"].(string)); err != nil || at.Before(before) || at.After(time.Now()) {
		t.Errorf("created_at %v (%v), want the moment of the request", body["created_at"], err)
	}
	if len(groups.Audit) != 1 || groups.Audit[0].Action != domain.ActionCreate || groups.Audit[0].ResourceType != "group" ||
		groups.Audit[0].ResourceID != "vip-customers" || groups.Audit[0].Before != nil {
		t.Errorf("audit %+v, want one group create entry", groups.Audit)
	}

	read := get(r, "/v1/groups/vip-customers", "Bearer "+manageKey)

	if read.Code != http.StatusOK || read.Body.String() != w.Body.String() {
		t.Errorf("GET: status %d, body %s, want 200 with %s", read.Code, read.Body.String(), w.Body.String())
	}
}

// storedGroup is the Group key of project.
func storedGroup(project, key string) domain.Group {
	return domain.Group{Project: project, Key: key, CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func TestIntegratedSystemCreatingAGroupWithAKeyOutOfTheRuleGets400AndNothingStored(t *testing.T) {
	for body, want := range map[string][]string{
		`{"key": "VIP"}`:                             {"key pattern"},
		`{"key": "vip customers"}`:                   {"key pattern"},
		`{"key": "` + strings.Repeat("a", 65) + `"}`: {"key pattern"},
		`{}`:                     {"key pattern"},
		`{"key": "vip", "x": 1}`: {"<nil> unknown"},
	} {
		groups := &portstest.Groups{}

		w := postAs(withGroups(groups), "/v1/groups", "Bearer "+manageKey, body)

		if w.Code != http.StatusBadRequest || problemBody(t, w)["type"] != problemsURL+"validation" {
			t.Errorf("%.80s: status %d, body %s, want 400 validation", body, w.Code, w.Body.String())
			continue
		}
		if got := fieldErrors(t, w); !slices.Equal(got, want) {
			t.Errorf("%.80s: errors %q, want %q", body, got, want)
		}
		if len(groups.Stored) != 0 || len(groups.Audit) != 0 {
			t.Errorf("%.80s: stored %v, want nothing", body, groups.Stored)
		}
	}
}

func TestIntegratedSystemCreatingAGroupKeyTakenInItsProjectGets409AndAnotherProjectMayUseIt(t *testing.T) {
	groups := &portstest.Groups{Stored: []domain.Group{storedGroup("acme", "vip")}}
	r := withGroups(groups)

	taken := postAs(r, "/v1/groups", "Bearer "+adminKey, `{"key": "vip"}`)
	elsewhere := postAs(r, "/v1/groups", "Bearer "+globexKey, `{"key": "vip"}`)

	if taken.Code != http.StatusConflict || problemBody(t, taken)["type"] != problemsURL+"already-exists" {
		t.Errorf("same Project: status %d, body %s, want 409 already-exists", taken.Code, taken.Body.String())
	}
	if elsewhere.Code != http.StatusCreated {
		t.Errorf("other Project: status %d, body %s, want 201", elsewhere.Code, elsewhere.Body.String())
	}
	if len(groups.Stored) != 2 || len(groups.Audit) != 1 {
		t.Errorf("stored %v, audit %v: want the globex one added, with one entry", groups.Stored, groups.Audit)
	}
}

func TestIntegratedSystemReachingAGroupOfAnotherProjectOrOutOfTheRuleGets404(t *testing.T) {
	groups := &portstest.Groups{Stored: []domain.Group{storedGroup("globex", "vip")}}
	r := withGroups(groups)

	for _, w := range []*httptest.ResponseRecorder{
		get(r, "/v1/groups/vip", "Bearer "+manageKey),
		get(r, "/v1/groups/VIP", "Bearer "+manageKey),
		deleteAs(r, "/v1/groups/vip", "Bearer "+manageKey),
	} {
		if w.Code != http.StatusNotFound || problemBody(t, w)["type"] != problemsURL+"not-found" {
			t.Errorf("status %d, body %s, want 404 not-found", w.Code, w.Body.String())
		}
	}
	if len(groups.Stored) != 1 || len(groups.Audit) != 0 {
		t.Errorf("stored %v, audit %v, want the globex Group untouched", groups.Stored, groups.Audit)
	}
}

func TestIntegratedSystemDeletingAGroupFreesItsKeyAndAuditsTheDeletion(t *testing.T) {
	groups := &portstest.Groups{Stored: []domain.Group{storedGroup("acme", "vip")}}
	r := withGroups(groups)

	w := deleteAs(r, "/v1/groups/vip", "Bearer "+manageKey)

	if w.Code != http.StatusNoContent || len(groups.Stored) != 0 {
		t.Fatalf("status %d, stored %v, want 204 and nothing stored", w.Code, groups.Stored)
	}
	entry := groups.Audit[0]
	if before, _ := json.Marshal(entry.Before); entry.Action != "delete" || entry.ResourceType != "group" || entry.ResourceID != "vip" ||
		entry.After != nil || string(before) != `{"key":"vip","created_at":"2026-01-02T03:04:05Z"}` {
		t.Errorf("audit %+v (before %s), want delete of group vip with its read form before", entry, before)
	}
	if again := postAs(r, "/v1/groups", "Bearer "+manageKey, `{"key": "vip"}`); again.Code != http.StatusCreated {
		t.Errorf("re-creating: status %d, want 201, the key free at once", again.Code)
	}
}

func TestIntegratedSystemListsItsProjectsGroupsByKeyPageByPage(t *testing.T) {
	groups := &portstest.Groups{Stored: []domain.Group{storedGroup("acme", "b"), storedGroup("globex", "a0"),
		storedGroup("acme", "a-1"), storedGroup("acme", "c"), storedGroup("acme", "a")}}
	r := withGroups(groups)

	var keys []string
	path := "/v1/groups?limit=2"
	for range 3 {
		w := get(r, path, "Bearer "+manageKey)
		var p struct {
			Data []struct {
				Key string `json:"key"`
			} `json:"data"`
			NextCursor *string `json:"next_cursor"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatalf("GET %s: status %d, body %s", path, w.Code, w.Body.String())
		}
		for _, d := range p.Data {
			keys = append(keys, d.Key)
		}
		if p.NextCursor == nil {
			break
		}
		path = "/v1/groups?limit=2&cursor=" + *p.NextCursor
	}

	if want := []string{"a", "a-1", "b", "c"}; !slices.Equal(keys, want) {
		t.Errorf("listed %v, want %v", keys, want)
	}
}

func deleteWithBodyAs(r http.Handler, path, authorization, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authorization)
	return do(r, req)
}

// groupWithRecipients is the store of the acme Group vip, with members, beside
// the acme Recipients registered.
func groupWithRecipients(registered []string, members ...string) *portstest.Groups {
	recipients := &portstest.Recipients{}
	for _, id := range registered {
		recipients.Stored = append(recipients.Stored, storedRecipient("acme", id))
	}
	groups := &portstest.Groups{Stored: []domain.Group{storedGroup("acme", "vip")}, Recipients: recipients}
	for _, id := range members {
		groups.Members = append(groups.Members, portstest.Member{Project: "acme", Group: "vip", ExternalID: id})
	}
	return groups
}

// members lists, page by page of two, the external_ids GET /v1/groups/vip/members answers.
func members(t *testing.T, r http.Handler) []string {
	t.Helper()
	ids := []string{}
	path := "/v1/groups/vip/members?limit=2"
	for {
		w := get(r, path, "Bearer "+manageKey)
		var p struct {
			Data       []map[string]any `json:"data"`
			NextCursor *string          `json:"next_cursor"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatalf("GET %s: status %d, body %s", path, w.Code, w.Body.String())
		}
		for _, d := range p.Data {
			if len(d) != 1 {
				t.Errorf("member %v, want only {external_id}", d)
			}
			ids = append(ids, d["external_id"].(string))
		}
		if p.NextCursor == nil {
			return ids
		}
		path = "/v1/groups/vip/members?limit=2&cursor=" + *p.NextCursor
	}
}

func TestIntegratedSystemAddsMembersInBatchListsThemByExternalIDAndAuditsOnlyTheOnesThatJoined(t *testing.T) {
	groups := groupWithRecipients([]string{"u1", "u2", "U3", "a/b"}, "u1")
	r := withGroups(groups)

	w := postAs(r, "/v1/groups/vip/members", "Bearer "+manageKey, `{"external_ids": ["u2", "u1", "a/b", "U3"]}`)

	if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Fatalf("status %d, body %s, want 204", w.Code, w.Body.String())
	}
	if got, want := members(t, r), []string{"U3", "a/b", "u1", "u2"}; !slices.Equal(got, want) {
		t.Errorf("members %v, want %v", got, want)
	}
	if len(groups.Audit) != 1 {
		t.Fatalf("audit %+v, want one entry for the batch", groups.Audit)
	}
	entry := groups.Audit[0]
	if after, _ := json.Marshal(entry.After); entry.Action != "add_members" || entry.ResourceType != "group" || entry.ResourceID != "vip" ||
		entry.Before != nil || string(after) != `{"external_ids":["U3","a/b","u2"]}` {
		t.Errorf("audit %+v (after %s), want add_members of group vip with only the ones that joined, in order", entry, after)
	}

	again := postAs(r, "/v1/groups/vip/members", "Bearer "+manageKey, `{"external_ids": ["u1", "u2"]}`)

	if again.Code != http.StatusNoContent || len(groups.Audit) != 1 {
		t.Errorf("adding members again: status %d, audit %+v, want 204 and no new entry", again.Code, groups.Audit)
	}
}

func TestIntegratedSystemRemovesMembersInBatchAndAuditsOnlyTheOnesThatLeft(t *testing.T) {
	groups := groupWithRecipients([]string{"u1", "u2", "u3"}, "u1", "u2")
	r := withGroups(groups)

	w := deleteWithBodyAs(r, "/v1/groups/vip/members", "Bearer "+manageKey, `{"external_ids": ["u3", "u2"]}`)

	if w.Code != http.StatusNoContent {
		t.Fatalf("status %d, body %s, want 204", w.Code, w.Body.String())
	}
	if got := members(t, r); !slices.Equal(got, []string{"u1"}) {
		t.Errorf("members %v, want [u1]", got)
	}
	entry := groups.Audit[0]
	if before, _ := json.Marshal(entry.Before); len(groups.Audit) != 1 || entry.Action != "remove_members" || entry.ResourceID != "vip" ||
		entry.After != nil || string(before) != `{"external_ids":["u2"]}` {
		t.Errorf("audit %+v (before %s), want one remove_members with only u2 before", groups.Audit, before)
	}

	again := deleteWithBodyAs(r, "/v1/groups/vip/members", "Bearer "+manageKey, `{"external_ids": ["u3"]}`)

	if again.Code != http.StatusNoContent || len(groups.Audit) != 1 {
		t.Errorf("removing a non-member: status %d, audit %+v, want 204 and no new entry", again.Code, groups.Audit)
	}
}

func TestIntegratedSystemNamingAnUnregisteredMemberGets422WithTheMissingInOrderAndNothingChanges(t *testing.T) {
	for _, send := range []func(http.Handler, string, string, string) *httptest.ResponseRecorder{postAs, deleteWithBodyAs} {
		groups := groupWithRecipients([]string{"u1", "u2"}, "u1")
		r := withGroups(groups)

		w := send(r, "/v1/groups/vip/members", "Bearer "+manageKey, `{"external_ids": ["u2", "zz", "u1", "a/b"]}`)

		body := problemBody(t, w)
		if w.Code != http.StatusUnprocessableEntity || body["type"] != problemsURL+"unknown-recipients" {
			t.Errorf("status %d, body %s, want 422 unknown-recipients", w.Code, w.Body.String())
		}
		if missing, _ := json.Marshal(body["missing"]); string(missing) != `["a/b","zz"]` {
			t.Errorf("missing %s, want [\"a/b\",\"zz\"]", missing)
		}
		if got := members(t, r); !slices.Equal(got, []string{"u1"}) || len(groups.Audit) != 0 {
			t.Errorf("members %v, audit %+v, want [u1] untouched and no entry", got, groups.Audit)
		}
	}
}

func TestIntegratedSystemSendingAMemberListOutOfTheRuleGets400AndNothingChanges(t *testing.T) {
	over := make([]string, 1001)
	for i := range over {
		over[i] = fmt.Sprintf("u%d", i)
	}
	tooMany, _ := json.Marshal(map[string]any{"external_ids": over})
	for body, want := range map[string][]string{
		`{"external_ids": []}`:                    {"external_ids min"},
		`{}`:                                      {"external_ids min"},
		string(tooMany):                           {"external_ids max"},
		`{"external_ids": ["u1", "u2", "u1"]}`:    {"external_ids[2] unique"},
		`{"external_ids": ["", "u\u0001"]}`:       {"external_ids[0] min", "external_ids[1] control"},
		`{"external_ids": ["u1"], "extra": true}`: {"<nil> unknown"},
	} {
		for _, send := range []func(http.Handler, string, string, string) *httptest.ResponseRecorder{postAs, deleteWithBodyAs} {
			groups := groupWithRecipients([]string{"u1", "u2"}, "u1")

			w := send(withGroups(groups), "/v1/groups/vip/members", "Bearer "+manageKey, body)

			if w.Code != http.StatusBadRequest || problemBody(t, w)["type"] != problemsURL+"validation" {
				t.Errorf("%.60s: status %d, body %.200s, want 400 validation", body, w.Code, w.Body.String())
				continue
			}
			if got := fieldErrors(t, w); !slices.Equal(got, want) {
				t.Errorf("%.60s: errors %q, want %q", body, got, want)
			}
			if len(groups.Members) != 1 || len(groups.Audit) != 0 {
				t.Errorf("%.60s: members %v, want [u1] untouched", body, groups.Members)
			}
		}
	}
}

func TestIntegratedSystemReachingTheMembersOfAGroupThatIsNotInItsProjectGets404BeforeTheList(t *testing.T) {
	groups := groupWithRecipients([]string{"u1"})
	groups.Stored = append(groups.Stored, storedGroup("globex", "other"))
	r := withGroups(groups)

	for _, path := range []string{"/v1/groups/none/members", "/v1/groups/other/members", "/v1/groups/NONE/members"} {
		for _, w := range []*httptest.ResponseRecorder{
			get(r, path, "Bearer "+manageKey),
			postAs(r, path, "Bearer "+manageKey, `{"external_ids": ["u1"]}`),
			deleteWithBodyAs(r, path, "Bearer "+manageKey, `{"external_ids": ["u1"]}`),
			postAs(r, path, "Bearer "+manageKey, `{"external_ids": []}`),
			deleteWithBodyAs(r, path, "Bearer "+manageKey, `{"external_ids": ["unregistered"]}`),
			postAs(r, path, "Bearer "+manageKey, `{"external_ids": [`),
			deleteWithBodyAs(r, path, "Bearer "+manageKey, `{"external_ids": ["u1"], "extra": 1}`),
			get(r, path+"?cursor=not-a-cursor", "Bearer "+manageKey),
			get(r, path+"?limit=0", "Bearer "+manageKey),
		} {
			if w.Code != http.StatusNotFound || problemBody(t, w)["type"] != problemsURL+"not-found" {
				t.Errorf("%s: status %d, body %s, want 404 not-found", path, w.Code, w.Body.String())
			}
		}
	}
	if len(groups.Members) != 0 || len(groups.Audit) != 0 {
		t.Errorf("members %v, audit %+v, want nothing written", groups.Members, groups.Audit)
	}
}

func TestPublishKeyReachesNoGroupRoute(t *testing.T) {
	groups := groupWithRecipients([]string{"u1"}, "u1")
	r := withGroups(groups)

	for _, w := range []*httptest.ResponseRecorder{
		postAs(r, "/v1/groups", "Bearer "+publishKey, `{"key": "other"}`),
		get(r, "/v1/groups", "Bearer "+publishKey),
		get(r, "/v1/groups/vip", "Bearer "+publishKey),
		deleteAs(r, "/v1/groups/vip", "Bearer "+publishKey),
		postAs(r, "/v1/groups/vip/members", "Bearer "+publishKey, `{"external_ids": ["u1"]}`),
		deleteWithBodyAs(r, "/v1/groups/vip/members", "Bearer "+publishKey, `{"external_ids": ["u1"]}`),
		get(r, "/v1/groups/vip/members", "Bearer "+publishKey),
	} {
		if w.Code != http.StatusForbidden || problemBody(t, w)["type"] != problemsURL+"forbidden" {
			t.Errorf("status %d, body %s, want 403 forbidden", w.Code, w.Body.String())
		}
	}
	if len(groups.Stored) != 1 || len(groups.Members) != 1 || len(groups.Audit) != 0 {
		t.Errorf("stored %v, members %v, want nothing changed", groups.Stored, groups.Members)
	}
}
