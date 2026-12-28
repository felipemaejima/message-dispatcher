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

// otherProjectKey is a key of Project other, next to the test keys of acme.
const (
	otherProjectKey   = "mdk_other00000000000000000000000000000000000"
	otherProjectKeyID = "00000000-0000-0000-0000-000000000007"
)

// withProjectKeys returns a router on testServices whose Projects are acme and
// other, plus the keys fake, which holds the audit entries of the key writes.
func withProjectKeys() (*gin.Engine, *portstest.Keys) {
	s := testServices()
	keys := s.Keys.(*portstest.Keys)
	other := storedKey(otherProjectKey, "other", domain.ScopeAdmin, false)
	other.ID = otherProjectKeyID
	keys.Stored = append(keys.Stored, other)
	projects := &portstest.Projects{Stored: []domain.Project{{Slug: "acme"}, {Slug: "other"}}}
	s.ProjectKeys = application.NewProjectKeys(keys, projects)
	return router(newTestLogger(), s), keys
}

func TestOperatorIssuesAProjectKeyThatAuthenticatesAndIsShownOnlyThere(t *testing.T) {
	r, _ := withProjectKeys()
	before := time.Now()

	w := postAs(r, "/v1/projects/acme/keys", "Bearer "+instanceKey, `{"scope": "manage"}`)

	if w.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s, want 201", w.Code, w.Body.String())
	}
	if loc := w.Header().Get("Location"); loc != "" {
		t.Errorf("Location %q, want none: a Project key has no item route", loc)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %s: %v", w.Body.String(), err)
	}
	key, _ := body["key"].(string)
	if len(body) != 5 || body["scope"] != "manage" || body["id"] == "" || !strings.HasPrefix(key, "mdk_") || len(key) != 47 || body["prefix"] != key[:min(12, len(key))] {
		t.Errorf("body %v, want only id, prefix, scope manage, an mdk_ key and created_at", body)
	}
	createdAt, err := time.Parse(time.RFC3339Nano, body["created_at"].(string))
	if err != nil || createdAt.Before(before.Truncate(time.Microsecond)) || createdAt.After(time.Now()) {
		t.Errorf("created_at %v (%v), want the moment of the request", body["created_at"], err)
	}
	// a Project key is refused /v1/projects with 403, not the 401 of an unknown key
	if w := get(r, "/v1/projects", "Bearer "+key); w.Code != http.StatusForbidden {
		t.Errorf("the issued key gets %d on /v1/projects, want 403: it does not authenticate", w.Code)
	}
}

func TestOperatorIssuingAProjectKeyLeavesItsAuditEntryWithoutTheSecret(t *testing.T) {
	r, keys := withProjectKeys()

	w := postAs(r, "/v1/projects/acme/keys", "Bearer "+instanceKey, `{"scope": "publish"}`)

	if w.Code != http.StatusCreated || len(keys.Audit) != 1 {
		t.Fatalf("status %d, audit %v: want the key with one entry", w.Code, keys.Audit)
	}
	var issued struct{ ID, Key string }
	json.Unmarshal(w.Body.Bytes(), &issued)
	got := keys.Audit[0]
	stored, _ := got.After.(domain.Key)
	if got.Project != "acme" || got.Actor != (domain.Actor{Type: "instance_key", ID: keyIDs[instanceKey]}) || got.Action != "create" ||
		got.ResourceType != "project_key" || got.ResourceID != issued.ID || got.Before != nil || !got.OccurredAt.Equal(stored.CreatedAt) {
		t.Errorf("audit entry %+v, want acme's create of project_key %s by the Instance key, no before, at its created_at", got, issued.ID)
	}
	after, _ := json.Marshal(got.After)
	var fields map[string]any
	json.Unmarshal(after, &fields)
	if stored.ID != issued.ID || len(fields) != 5 || fields["revoked_at"] != nil || strings.Contains(string(after), issued.Key) {
		t.Errorf("after %s, want only id, prefix, scope, created_at and revoked_at, never the key", after)
	}
}

func TestOperatorIssuingAKeyWithAnUnknownScopeGets400AndNothingStored(t *testing.T) {
	for _, body := range []string{`{"scope": "root"}`, `{"scope": ""}`, `{}`, `{"scope": "Admin"}`} {
		r, keys := withProjectKeys()
		stored := len(keys.Stored)

		w := postAs(r, "/v1/projects/acme/keys", "Bearer "+instanceKey, body)

		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", body, w.Code)
			continue
		}
		errs, _ := problemBody(t, w)["errors"].([]any)
		if len(errs) != 1 || errs[0].(map[string]any)["field"] != "scope" || errs[0].(map[string]any)["rule"] != "oneof" {
			t.Errorf("%s: errors %v, want scope oneof", body, errs)
		}
		if len(keys.Stored) != stored || len(keys.Audit) != 0 {
			t.Errorf("%s: stored %d keys and audit %v, want nothing new", body, len(keys.Stored)-stored, keys.Audit)
		}
	}
}

func TestOperatorIssuingAKeyInAnUnknownProjectGets404(t *testing.T) {
	r, keys := withProjectKeys()

	w := postAs(r, "/v1/projects/ghost/keys", "Bearer "+instanceKey, `{"scope": "manage"}`)

	if w.Code != http.StatusNotFound || problemBody(t, w)["type"] != problemsURL+"not-found" {
		t.Errorf("status %d, body %s, want 404 not-found", w.Code, w.Body.String())
	}
	if len(keys.Audit) != 0 {
		t.Errorf("audit %v, want none", keys.Audit)
	}
}

func TestOperatorRevokesAProjectKeyThatGets401OnTheNextRequest(t *testing.T) {
	r, _ := withProjectKeys()
	if w := get(r, "/v1/projects", "Bearer "+manageKey); w.Code != http.StatusForbidden {
		t.Fatalf("before the revocation the key gets %d, want 403", w.Code)
	}

	w := deleteAs(r, "/v1/projects/acme/keys/"+keyIDs[manageKey], "Bearer "+instanceKey)

	if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Fatalf("status %d, body %s, want 204 without a body", w.Code, w.Body.String())
	}
	if w := get(r, "/v1/projects", "Bearer "+manageKey); w.Code != http.StatusUnauthorized {
		t.Errorf("after the revocation the key gets %d, want 401", w.Code)
	}
}

func TestOperatorRevokingAKeyTwiceGets204AndOneAuditEntryWithTheFirstRevokedAt(t *testing.T) {
	r, keys := withProjectKeys()
	path := "/v1/projects/acme/keys/" + keyIDs[manageKey]
	deleteAs(r, path, "Bearer "+instanceKey)
	if len(keys.Audit) != 1 {
		t.Fatalf("audit %v, want the entry of the revocation", keys.Audit)
	}
	got := keys.Audit[0]
	before, _ := got.Before.(domain.Key)
	after, _ := got.After.(domain.Key)
	if got.Project != "acme" || got.Actor != (domain.Actor{Type: "instance_key", ID: keyIDs[instanceKey]}) || got.Action != "revoke" ||
		got.ResourceType != "project_key" || got.ResourceID != keyIDs[manageKey] ||
		before.ID != keyIDs[manageKey] || before.RevokedAt != nil || after.ID != keyIDs[manageKey] || after.RevokedAt == nil ||
		!got.OccurredAt.Equal(*after.RevokedAt) {
		t.Fatalf("audit entry %+v, want acme's revoke of the manage key, active before and revoked after, at its revoked_at", got)
	}
	first := *after.RevokedAt

	w := deleteAs(r, path, "Bearer "+instanceKey)

	if w.Code != http.StatusNoContent {
		t.Errorf("status %d, want 204 for a key already revoked", w.Code)
	}
	if len(keys.Audit) != 1 {
		t.Errorf("audit %v, want no second entry: nothing changed", keys.Audit)
	}
	for _, k := range keys.Stored {
		if k.ID == keyIDs[manageKey] && (k.RevokedAt == nil || !k.RevokedAt.Equal(first)) {
			t.Errorf("revoked_at %v, want the first one, %v", k.RevokedAt, first)
		}
	}
}

func TestOperatorRevokingAKeyNotOfTheProjectGets404AndRevokesNothing(t *testing.T) {
	for _, id := range []string{otherProjectKeyID, keyIDs[instanceKey], "00000000-0000-0000-0000-000000000099", "not-a-uuid"} {
		r, keys := withProjectKeys()

		w := deleteAs(r, "/v1/projects/acme/keys/"+id, "Bearer "+instanceKey)

		if w.Code != http.StatusNotFound || problemBody(t, w)["type"] != problemsURL+"not-found" {
			t.Errorf("%s: status %d, body %s, want 404 not-found", id, w.Code, w.Body.String())
		}
		if len(keys.Audit) != 0 {
			t.Errorf("%s: audit %v, want none", id, keys.Audit)
		}
	}
	r, _ := withProjectKeys()
	deleteAs(r, "/v1/projects/acme/keys/"+otherProjectKeyID, "Bearer "+instanceKey)
	if w := get(r, "/v1/projects", "Bearer "+otherProjectKey); w.Code != http.StatusForbidden {
		t.Errorf("the other Project's key gets %d after the 404, want 403: the 404 revoked it", w.Code)
	}
}

// listedKeys walks GET path with the Instance key, limit keys a page, and returns every key listed.
func listedKeys(t *testing.T, r http.Handler, path string, limit int) []map[string]any {
	t.Helper()
	var all []map[string]any
	cursor := ""
	for range 10 {
		w := get(r, fmt.Sprintf("%s?limit=%d&cursor=%s", path, limit, cursor), "Bearer "+instanceKey)
		if w.Code != http.StatusOK {
			t.Fatalf("status %d, body %s, want 200", w.Code, w.Body.String())
		}
		var p struct {
			Data       []map[string]any `json:"data"`
			NextCursor *string          `json:"next_cursor"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatalf("body %s: %v", w.Body.String(), err)
		}
		all = append(all, p.Data...)
		if p.NextCursor == nil {
			return all
		}
		cursor = *p.NextCursor
	}
	t.Fatal("more than 10 pages")
	return nil
}

func TestOperatorListsTheProjectsKeysOldestFirstRevokedIncludedWithoutSecrets(t *testing.T) {
	r, keys := withProjectKeys()
	day := func(d int) time.Time { return time.Date(2026, 1, d, 0, 0, 0, 0, time.UTC) }
	for i, k := range keys.Stored {
		switch k.ID {
		case keyIDs[publishKey]:
			keys.Stored[i].CreatedAt = day(3)
		case keyIDs[manageKey], keyIDs[adminKey]:
			keys.Stored[i].CreatedAt = day(2) // same moment: id breaks the tie
		case keyIDs[revokedProjectKey]:
			keys.Stored[i].CreatedAt = day(1)
		}
	}

	for _, limit := range []int{1, 50} {
		listed := listedKeys(t, r, "/v1/projects/acme/keys", limit)

		var ids []string
		for _, k := range listed {
			ids = append(ids, k["id"].(string))
			if len(k) != 5 || k["prefix"] == nil || k["scope"] == nil || k["created_at"] == nil {
				t.Errorf("limit %d: key %v, want only id, prefix, scope, created_at and revoked_at", limit, k)
			}
			if revoked := k["id"] == keyIDs[revokedProjectKey]; revoked != (k["revoked_at"] != nil) {
				t.Errorf("limit %d: key %v, want revoked_at only on the revoked key", limit, k)
			}
		}
		want := []string{keyIDs[revokedProjectKey], keyIDs[manageKey], keyIDs[adminKey], keyIDs[publishKey]}
		if !slices.Equal(ids, want) {
			t.Errorf("limit %d: listed %v, want acme's keys by created_at then id, %v", limit, ids, want)
		}
	}
}

func TestOperatorListingTheKeysOfAnUnknownProjectGets404(t *testing.T) {
	r, _ := withProjectKeys()

	w := get(r, "/v1/projects/ghost/keys", "Bearer "+instanceKey)

	if w.Code != http.StatusNotFound || problemBody(t, w)["type"] != problemsURL+"not-found" {
		t.Errorf("status %d, body %s, want 404 not-found", w.Code, w.Body.String())
	}
}

func TestOperatorListingKeysWithAForgedCursorGets400(t *testing.T) {
	r, _ := withProjectKeys()
	path := "/v1/projects/acme/keys"
	req := httptest.NewRequest(http.MethodGet, path, nil)
	forged, _ := json.Marshal(cursor{Filters: filters(&gin.Context{Request: req}), Key: json.RawMessage(`{"created_at": "2026-01-01T00:00:00Z", "id": "not-a-uuid"}`)})

	w := get(r, path+"?cursor="+base64.RawURLEncoding.EncodeToString(forged), "Bearer "+instanceKey)

	if w.Code != http.StatusBadRequest {
		t.Errorf("status %d, body %s, want 400", w.Code, w.Body.String())
	}
}

func deleteAs(r http.Handler, path, authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, path, nil)
	req.Header.Set("Authorization", authorization)
	return do(r, req)
}
