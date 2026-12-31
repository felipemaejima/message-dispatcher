package http

import (
	"context"
	"encoding/json"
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

// flowStores are the fake stores behind withFlows: the acme Templates receipt
// and welcome, the acme Groups vip and staff and the globex Group vip, and the
// Flows that cite them.
type flowStores struct {
	flows     *portstest.Flows
	templates *portstest.Templates
	groups    *portstest.Groups
}

// withFlows returns a router whose Flows, Templates and Groups are fresh fake
// stores, linked as the database links them, and which also knows globexKey.
func withFlows(t *testing.T) (*gin.Engine, flowStores) {
	t.Helper()
	st := flowStores{templates: &portstest.Templates{}, groups: &portstest.Groups{Stored: []domain.Group{
		storedGroup("acme", "staff"), storedGroup("acme", "vip"), storedGroup("globex", "vip")}}}
	st.flows = &portstest.Flows{Templates: st.templates, Groups: st.groups}
	st.templates.Flows, st.groups.Flows = st.flows, st.flows
	for _, key := range []string{"receipt", "welcome"} {
		tpl := domain.Template{Project: "acme", Key: key, Content: map[string]map[string]string{"email": {"subject": "Oi"}}}
		if _, err := st.templates.CreateTemplate(context.Background(), tpl, domain.AuditEntry{}); err != nil {
			t.Fatal(err)
		}
	}
	st.templates.Audit = nil
	s := testServices()
	keys := s.Keys.(*portstest.Keys)
	keys.Stored = append(keys.Stored, portstest.Key{Key: domain.Key{ID: "00000000-0000-0000-0000-000000000099", Project: "globex",
		Scope: domain.ScopeManage, Prefix: domain.KeyPrefix(globexKey)}, Hash: domain.HashKey(globexKey)})
	s.Flows = application.NewFlows(st.flows)
	s.Templates = withTemplatesServices(st.templates)
	s.Groups = application.NewGroups(st.groups)
	return router(newTestLogger(), s), st
}

const receipts = `{"key": "receipts", "event": "order.paid", "template": "receipt", "groups": ["vip", "staff"]}`

func TestManagerCreatesAFlowAndReadsItBackAtItsLocation(t *testing.T) {
	r, st := withFlows(t)
	before := time.Now().Truncate(time.Microsecond)

	w := postAs(r, "/v1/flows", "Bearer "+manageKey, receipts)

	if w.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s, want 201", w.Code, w.Body.String())
	}
	if location := w.Header().Get("Location"); location != "/v1/flows/receipts" {
		t.Errorf("Location %q, want /v1/flows/receipts", location)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %s: %v", w.Body.String(), err)
	}
	if len(body) != 6 || body["key"] != "receipts" || body["event"] != "order.paid" || body["template"] != "receipt" ||
		len(body["groups"].([]any)) != 2 || body["groups"].([]any)[0] != "staff" || body["groups"].([]any)[1] != "vip" {
		t.Errorf("body %v, want {key, event, template, groups in asc order, created_at, updated_at}", body)
	}
	if at, err := time.Parse(time.RFC3339Nano, body["created_at"].(string)); err != nil || at.Before(before) || at.After(time.Now()) ||
		body["updated_at"] != body["created_at"] {
		t.Errorf("created_at %v, updated_at %v (%v), want both the moment of the request", body["created_at"], body["updated_at"], err)
	}
	if len(st.flows.Audit) != 1 || st.flows.Audit[0].Action != domain.ActionCreate || st.flows.Audit[0].ResourceType != "flow" ||
		st.flows.Audit[0].ResourceID != "receipts" || st.flows.Audit[0].Before != nil || st.flows.Audit[0].After.(domain.Flow).Key != "receipts" {
		t.Errorf("audit %+v, want one flow create entry with the Flow after", st.flows.Audit)
	}

	read := get(r, "/v1/flows/receipts", "Bearer "+adminKey)

	if read.Code != http.StatusOK || read.Body.String() != w.Body.String() {
		t.Errorf("GET: status %d, body %s, want 200 with %s", read.Code, read.Body.String(), w.Body.String())
	}
}

func TestPublisherReachingTheFlowsGets403(t *testing.T) {
	r, st := withFlows(t)

	for _, w := range []*httptest.ResponseRecorder{
		postAs(r, "/v1/flows", "Bearer "+publishKey, receipts),
		get(r, "/v1/flows", "Bearer "+publishKey),
		get(r, "/v1/flows/receipts", "Bearer "+publishKey),
		patchAs(r, "/v1/flows/receipts", "Bearer "+publishKey, `{}`),
		deleteAs(r, "/v1/flows/receipts", "Bearer "+publishKey),
	} {
		if w.Code != http.StatusForbidden || problemBody(t, w)["type"] != problemsURL+"forbidden" {
			t.Errorf("status %d, body %s, want 403 forbidden", w.Code, w.Body.String())
		}
	}
	if len(st.flows.Stored) != 0 {
		t.Errorf("stored %v, want nothing", st.flows.Stored)
	}
}

func TestManagerCreatingAFlowOutOfTheRulesGets400ListingEachFieldAndNothingStored(t *testing.T) {
	for body, want := range map[string][]string{
		`{"key": "Receipts", "event": "order.paid", "template": "receipt"}`:                            {"key pattern"},
		`{"event": "order.paid", "template": "receipt"}`:                                               {"key pattern"},
		`{"key": "receipts", "event": "Order.Paid", "template": "receipt"}`:                            {"event pattern"},
		`{"key": "receipts", "event": ".paid", "template": "receipt"}`:                                 {"event pattern"},
		`{"key": "receipts", "event": "` + strings.Repeat("a", 129) + `", "template": "receipt"}`:      {"event pattern"},
		`{"key": "receipts", "template": "receipt"}`:                                                   {"event pattern"},
		`{"key": "receipts", "event": "order.paid"}`:                                                   {"template required"},
		`{"key": "receipts", "event": "order.paid", "template": "receipt", "groups": ["vip", "vip"]}`:  {"groups[1] unique"},
		`{"key": "receipts", "event": "order.paid", "template": "receipt", "groups": ["VIP", "staff"]}`: {"groups[0] pattern"},
		`{"key": "R", "event": "", "template": "", "groups": ["a b"]}`:                                 {"key pattern", "event pattern", "template required", "groups[0] pattern"},
		`{"key": "receipts", "event": "order.paid", "template": "receipt", "x": 1}`:                    {"<nil> unknown"},
	} {
		r, st := withFlows(t)

		w := postAs(r, "/v1/flows", "Bearer "+manageKey, body)

		if w.Code != http.StatusBadRequest || problemBody(t, w)["type"] != problemsURL+"validation" {
			t.Errorf("%.80s: status %d, body %s, want 400 validation", body, w.Code, w.Body.String())
			continue
		}
		if got := fieldErrors(t, w); !slices.Equal(got, want) {
			t.Errorf("%.80s: errors %q, want %q", body, got, want)
		}
		if len(st.flows.Stored) != 0 || len(st.flows.Audit) != 0 {
			t.Errorf("%.80s: stored %v, want nothing", body, st.flows.Stored)
		}
	}
}

func TestManagerCreatingAFlowNamingADeletedTemplateOrAMissingGroupGets422WithTheFieldAndNothingStored(t *testing.T) {
	for body, want := range map[string][]string{
		`{"key": "receipts", "event": "order.paid", "template": "gone"}`:                                   {"template unknown"},
		`{"key": "receipts", "event": "order.paid", "template": "Not\u0000ASlug"}`:                         {"template unknown"},
		`{"key": "receipts", "event": "order.paid", "template": "receipt", "groups": ["staff", "nobody"]}`: {"groups[1] unknown"},
		`{"key": "receipts", "event": "order.paid", "template": "gone", "groups": ["nobody"]}`:             {"template unknown", "groups[0] unknown"},
	} {
		r, st := withFlows(t)
		if w := postAs(r, "/v1/templates", "Bearer "+manageKey, `{"key": "gone", "content": {"email": {"subject": "x", "html": "<p>x</p>"}}}`); w.Code != http.StatusCreated {
			t.Fatalf("Template: status %d, body %s", w.Code, w.Body.String())
		}
		if w := deleteAs(r, "/v1/templates/gone", "Bearer "+manageKey); w.Code != http.StatusNoContent {
			t.Fatalf("Template: status %d, body %s", w.Code, w.Body.String())
		}

		w := postAs(r, "/v1/flows", "Bearer "+manageKey, body)

		if w.Code != http.StatusUnprocessableEntity || problemBody(t, w)["type"] != problemsURL+"invalid-configuration" {
			t.Errorf("%.80s: status %d, body %s, want 422 invalid-configuration", body, w.Code, w.Body.String())
			continue
		}
		if got := fieldErrors(t, w); !slices.Equal(got, want) {
			t.Errorf("%.80s: errors %q, want %q", body, got, want)
		}
		if len(st.flows.Stored) != 0 || len(st.flows.Audit) != 0 {
			t.Errorf("%.80s: stored %v, want nothing", body, st.flows.Stored)
		}
	}
}

func TestManagerCreatingAFlowKeyTakenInItsProjectGets409AndAnotherProjectMayUseIt(t *testing.T) {
	r, st := withFlows(t)
	if w := postAs(r, "/v1/templates", "Bearer "+globexKey, `{"key": "receipt", "content": {"email": {"subject": "x", "html": "<p>x</p>"}}}`); w.Code != http.StatusCreated {
		t.Fatalf("Template: status %d, body %s", w.Code, w.Body.String())
	}
	if w := postAs(r, "/v1/flows", "Bearer "+manageKey, receipts); w.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s", w.Code, w.Body.String())
	}

	taken := postAs(r, "/v1/flows", "Bearer "+adminKey, `{"key": "receipts", "event": "x", "template": "welcome"}`)
	elsewhere := postAs(r, "/v1/flows", "Bearer "+globexKey, `{"key": "receipts", "event": "order.paid", "template": "receipt", "groups": ["vip"]}`)

	if taken.Code != http.StatusConflict || problemBody(t, taken)["type"] != problemsURL+"already-exists" {
		t.Errorf("same Project: status %d, body %s, want 409 already-exists", taken.Code, taken.Body.String())
	}
	if elsewhere.Code != http.StatusCreated {
		t.Errorf("other Project: status %d, body %s, want 201", elsewhere.Code, elsewhere.Body.String())
	}
	if len(st.flows.Stored) != 2 || len(st.flows.Audit) != 2 {
		t.Errorf("stored %v, audit %v: want one Flow and one entry per Project", st.flows.Stored, st.flows.Audit)
	}
}

func TestManagerReachingAFlowOfAnotherProjectOrOutOfTheRuleGets404(t *testing.T) {
	r, st := withFlows(t)
	if w := postAs(r, "/v1/flows", "Bearer "+manageKey, receipts); w.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s", w.Code, w.Body.String())
	}

	for _, w := range []*httptest.ResponseRecorder{
		get(r, "/v1/flows/receipts", "Bearer "+globexKey),
		patchAs(r, "/v1/flows/receipts", "Bearer "+globexKey, `{"event": "other"}`),
		deleteAs(r, "/v1/flows/receipts", "Bearer "+globexKey),
		get(r, "/v1/flows/Receipts", "Bearer "+manageKey),
		patchAs(r, "/v1/flows/Receipts", "Bearer "+manageKey, `{"event": "other"}`),
		deleteAs(r, "/v1/flows/Receipts", "Bearer "+manageKey),
	} {
		if w.Code != http.StatusNotFound || problemBody(t, w)["type"] != problemsURL+"not-found" {
			t.Errorf("status %d, body %s, want 404 not-found", w.Code, w.Body.String())
		}
	}
	if len(st.flows.Stored) != 1 || len(st.flows.Audit) != 1 || st.flows.Stored[0].Event != "order.paid" {
		t.Errorf("stored %v, audit %v, want the acme Flow untouched", st.flows.Stored, st.flows.Audit)
	}
}
