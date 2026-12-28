package http

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
	"github.com/gin-gonic/gin"
)

// withProjects returns a router whose Projects are the fake store given.
func withProjects(projects *portstest.Projects) *gin.Engine {
	s := testServices()
	s.Projects = application.NewProjects(projects)
	return router(newTestLogger(), s)
}

func postAs(r http.Handler, path, authorization, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	return do(r, req)
}

func TestOperatorListingProjectsWithAForgedCursorGets400(t *testing.T) {
	r := withProjects(&portstest.Projects{})
	req := httptest.NewRequest(http.MethodGet, "/v1/projects", nil)
	forged, _ := json.Marshal(cursor{Filters: filters(&gin.Context{Request: req}), Key: json.RawMessage(`"not a slug\u0000"`)})

	w := get(r, "/v1/projects?cursor="+base64.RawURLEncoding.EncodeToString(forged), "Bearer "+instanceKey)

	if w.Code != http.StatusBadRequest || problemBody(t, w)["detail"] != "cursor does not decode" {
		t.Errorf("status %d, body %s, want 400 cursor does not decode", w.Code, w.Body.String())
	}
}

func TestOperatorCreatesAProjectAndGetsItBackWithoutLocation(t *testing.T) {
	before := time.Now()

	w := postAs(withProjects(&portstest.Projects{}), "/v1/projects", "Bearer "+instanceKey, `{"slug": "acme-2"}`)

	if w.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s, want 201", w.Code, w.Body.String())
	}
	if loc := w.Header().Get("Location"); loc != "" {
		t.Errorf("Location %q, want none: a Project has no item route", loc)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %s: %v", w.Body.String(), err)
	}
	if len(body) != 2 || body["slug"] != "acme-2" {
		t.Errorf("body %v, want only slug and created_at", body)
	}
	createdAt, err := time.Parse(time.RFC3339Nano, body["created_at"].(string))
	if err != nil || createdAt.Before(before.Truncate(time.Microsecond)) || createdAt.After(time.Now()) {
		t.Errorf("created_at %v (%v), want the moment of the request in RFC 3339", body["created_at"], err)
	}
}

func TestOperatorCreatingAProjectLeavesItsAuditEntryInTheProject(t *testing.T) {
	projects := &portstest.Projects{}

	w := postAs(withProjects(projects), "/v1/projects", "Bearer "+instanceKey, `{"slug": "acme-2"}`)

	if w.Code != http.StatusCreated || len(projects.Stored) != 1 || len(projects.Audit) != 1 {
		t.Fatalf("status %d, stored %v, audit %v: want the Project with one entry", w.Code, projects.Stored, projects.Audit)
	}
	want := domain.AuditEntry{
		Project:      "acme-2",
		Actor:        domain.Actor{Type: "instance_key", ID: keyIDs[instanceKey]},
		Action:       "create",
		ResourceType: "project",
		ResourceID:   "acme-2",
		Before:       nil,
		After:        projects.Stored[0],
		OccurredAt:   projects.Stored[0].CreatedAt, // one clock for the row and its entry
	}
	if got := projects.Audit[0]; got != want {
		t.Errorf("audit entry %+v, want %+v", got, want)
	}
}

func TestOperatorCreatingAProjectWithASlugOutOfTheRuleGets400AndNothingStored(t *testing.T) {
	for _, body := range []string{
		`{"slug": "Acme"}`,
		`{"slug": "acme_2"}`,
		`{"slug": ""}`,
		`{}`,
		`{"slug": "` + strings.Repeat("a", 65) + `"}`,
	} {
		projects := &portstest.Projects{}

		w := postAs(withProjects(projects), "/v1/projects", "Bearer "+instanceKey, body)

		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", body, w.Code)
			continue
		}
		errs, _ := problemBody(t, w)["errors"].([]any)
		if len(errs) != 1 || errs[0].(map[string]any)["field"] != "slug" || errs[0].(map[string]any)["rule"] != "pattern" {
			t.Errorf("%s: errors %v, want slug pattern", body, errs)
		}
		if len(projects.Stored) != 0 || len(projects.Audit) != 0 {
			t.Errorf("%s: stored %v and audit %v, want nothing", body, projects.Stored, projects.Audit)
		}
	}
}

func TestOperatorCreatingAProjectWhoseSlugIsTakenGets409AndNoSecondEntry(t *testing.T) {
	projects := &portstest.Projects{}
	r := withProjects(projects)
	postAs(r, "/v1/projects", "Bearer "+instanceKey, `{"slug": "acme-2"}`)

	w := postAs(r, "/v1/projects", "Bearer "+instanceKey, `{"slug": "acme-2"}`)

	if w.Code != http.StatusConflict {
		t.Fatalf("status %d, body %s, want 409", w.Code, w.Body.String())
	}
	if body := problemBody(t, w); body["type"] != problemsURL+"already-exists" {
		t.Errorf("body %v, want already-exists", body)
	}
	if len(projects.Stored) != 1 || len(projects.Audit) != 1 {
		t.Errorf("stored %v and audit %v, want only the first creation", projects.Stored, projects.Audit)
	}
}
