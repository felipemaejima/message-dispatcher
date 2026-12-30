package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
	"github.com/gin-gonic/gin"
)

// The keys the test services know, in clear.
const (
	instanceKey        = "mdi_active00000000000000000000000000000000000"
	revokedInstanceKey = "mdi_revoked0000000000000000000000000000000000"
	publishKey         = "mdk_publish0000000000000000000000000000000000"
	manageKey          = "mdk_manage00000000000000000000000000000000000"
	adminKey           = "mdk_admin000000000000000000000000000000000000"
	revokedProjectKey  = "mdk_revoked0000000000000000000000000000000000"
)

var keyIDs = map[string]string{
	instanceKey:        "00000000-0000-0000-0000-000000000001",
	revokedInstanceKey: "00000000-0000-0000-0000-000000000002",
	publishKey:         "00000000-0000-0000-0000-000000000003",
	manageKey:          "00000000-0000-0000-0000-000000000004",
	adminKey:           "00000000-0000-0000-0000-000000000005",
	revokedProjectKey:  "00000000-0000-0000-0000-000000000006",
}

func storedKey(key, project string, scope domain.Scope, revoked bool) portstest.Key {
	k := portstest.Key{Key: domain.Key{ID: keyIDs[key], Project: project, Scope: scope, Prefix: domain.KeyPrefix(key)}, Hash: domain.HashKey(key)}
	if revoked {
		at := time.Now()
		k.RevokedAt = &at
	}
	return k
}

// testServices know the keys above, all of Project acme, and the Projects
// p000..p119 plus a-b, ab and a0, stored out of order.
func testServices() Services {
	keys := &portstest.Keys{Stored: []portstest.Key{
		storedKey(instanceKey, "", "", false),
		storedKey(revokedInstanceKey, "", "", true),
		storedKey(publishKey, "acme", domain.ScopePublish, false),
		storedKey(manageKey, "acme", domain.ScopeManage, false),
		storedKey(adminKey, "acme", domain.ScopeAdmin, false),
		storedKey(revokedProjectKey, "acme", domain.ScopeAdmin, true),
	}}
	projects := &portstest.Projects{}
	for _, slug := range []string{"ab", "a-b", "a0"} {
		projects.Stored = append(projects.Stored, domain.Project{Slug: slug, CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)})
	}
	for i := 119; i >= 0; i-- {
		projects.Stored = append(projects.Stored, domain.Project{Slug: fmt.Sprintf("p%03d", i), CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)})
	}
	return Services{Keys: keys, Projects: application.NewProjects(projects), AuditLog: &portstest.AuditLog{}, Publisher: &portstest.Publisher{},
		IdempotencyKeys: &portstest.IdempotencyKeys{}, Recipients: application.NewRecipients(&portstest.Recipients{})}
}

// withPublishRoute adds, only in the test, a publish route: the real ones arrive
// with the specs that own them. GET /v1/audit-log is the real manage route.
func withPublishRoute(r *gin.Engine, s Services) *gin.Engine {
	r.GET("/v1/test/publish", authenticate(s.Keys), projectKeyCovering(domain.ScopePublish), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	return r
}

func get(r http.Handler, path, authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Request-Id", "req-auth")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	return do(r, req)
}

func TestCallerWithoutAnActiveKeyGetsTheSameUnauthorizedAnswer(t *testing.T) {
	r := newTestRouter()
	var first string
	for _, authorization := range []string{
		"",
		"Basic " + instanceKey,
		"Bearer",
		"Bearer ",
		"Bearer mdi_unknown",
		"Bearer " + revokedInstanceKey,
		"Bearer " + revokedProjectKey,
	} {
		w := get(r, "/v1/projects", authorization)

		if w.Code != http.StatusUnauthorized {
			t.Errorf("%q: status %d, want 401", authorization, w.Code)
		}
		if got := w.Header().Get("WWW-Authenticate"); got != "Bearer" {
			t.Errorf("%q: WWW-Authenticate %q, want Bearer", authorization, got)
		}
		if body := problemBody(t, w); body["type"] != problemsURL+"unauthorized" {
			t.Errorf("%q: body %v, want unauthorized", authorization, body)
		}
		if first == "" {
			first = w.Body.String()
		} else if w.Body.String() != first {
			t.Errorf("%q: body %s differs from %s: it tells why", authorization, w.Body.String(), first)
		}
	}
}

func TestIntegratedSystemWithAProjectKeyCannotReachTheProjectsRoutes(t *testing.T) {
	for _, key := range []string{publishKey, manageKey, adminKey} {
		w := get(newTestRouter(), "/v1/projects", "Bearer "+key)

		if w.Code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", key[:12], w.Code)
		}
		if body := problemBody(t, w); body["type"] != problemsURL+"forbidden" {
			t.Errorf("%s: body %v, want forbidden", key[:12], body)
		}
	}
}

func TestCallerReachesAProjectRouteOnlyWithAProjectKeyWhoseScopeCoversIt(t *testing.T) {
	s := testServices()
	r := withPublishRoute(router(newTestLogger(), s), s)
	const manage = "/v1/audit-log?from=2026-01-01T00:00:00Z"
	for _, c := range []struct {
		path, key string
		want      int
	}{
		{manage, instanceKey, http.StatusForbidden},
		{"/v1/test/publish", instanceKey, http.StatusForbidden},
		{manage, publishKey, http.StatusForbidden},
		{"/v1/test/publish", manageKey, http.StatusForbidden},
		{manage, manageKey, http.StatusOK},
		{"/v1/test/publish", publishKey, http.StatusNoContent},
		{manage, adminKey, http.StatusOK},
		{"/v1/test/publish", adminKey, http.StatusNoContent},
		{manage, revokedProjectKey, http.StatusUnauthorized},
	} {
		w := get(r, c.path, "Bearer "+c.key)

		if w.Code != c.want {
			t.Errorf("%s with %s: status %d, want %d", c.path, c.key[:12], w.Code, c.want)
		}
		if c.want == http.StatusForbidden && problemBody(t, w)["type"] != problemsURL+"forbidden" {
			t.Errorf("%s with %s: body %s, want forbidden", c.path, c.key[:12], w.Body.String())
		}
	}
}

func TestOperatorFindsTheKeyIDButNeverTheKeyInTheRequestLog(t *testing.T) {
	for key, want := range map[string]map[string]any{
		instanceKey: {"key_id": keyIDs[instanceKey]},
		manageKey:   {"key_id": keyIDs[manageKey], "project": "acme"},
	} {
		r, logs := newLoggedRouter()

		get(r, "/v1/projects", "Bearer "+key)

		line := requestLine(t, logs)
		for k, v := range want {
			if line[k] != v {
				t.Errorf("%s: request line %v, want %s %v", key[:12], line, k, v)
			}
		}
		if _, ok := line["project"]; !ok && want["project"] != nil || ok && want["project"] == nil {
			t.Errorf("%s: request line %v, want project only for a Project key", key[:12], line)
		}
		if strings.Contains(logs.String(), key[4:]) || strings.Contains(logs.String(), "Bearer") {
			t.Errorf("%s: log leaks the key or the header: %s", key[:12], logs.String())
		}
	}
}

// failingKeys is a key store that cannot be reached.
type failingKeys struct{ portstest.Keys }

func (failingKeys) KeyByHash(context.Context, []byte) (domain.Key, error) {
	return domain.Key{}, errors.New("dial postgres: refused")
}

func TestCallerGets500NotUnauthorizedWhenTheKeysCannotBeRead(t *testing.T) {
	s := testServices()
	s.Keys = &failingKeys{}

	w := get(router(newTestLogger(), s), "/v1/projects", "Bearer "+instanceKey)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("status %d, want 500", w.Code)
	}
}

type projectsPage struct {
	Data []struct {
		Slug      string `json:"slug"`
		CreatedAt string `json:"created_at"`
	} `json:"data"`
	NextCursor *string `json:"next_cursor"`
}

func TestOperatorListsTheProjectsBySlugPageByPage(t *testing.T) {
	r := newTestRouter()
	var slugs []string
	query := url.Values{"limit": {"50"}}
	for range 10 {
		w := get(r, "/v1/projects?"+query.Encode(), "Bearer "+instanceKey)
		if w.Code != http.StatusOK {
			t.Fatalf("status %d, body %s", w.Code, w.Body.String())
		}
		var p projectsPage
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatalf("body %s: %v", w.Body.String(), err)
		}
		for _, item := range p.Data {
			slugs = append(slugs, item.Slug)
			if item.CreatedAt != "2026-01-02T03:04:05Z" {
				t.Errorf("%s: created_at %q, want RFC 3339", item.Slug, item.CreatedAt)
			}
		}
		if p.NextCursor == nil {
			break
		}
		query.Set("cursor", *p.NextCursor)
	}

	if len(slugs) != 123 || !slices.IsSorted(slugs) || slugs[0] != "a-b" || slugs[1] != "a0" || slugs[2] != "ab" {
		t.Errorf("walked %d slugs starting %v, want 123 in byte order from a-b, a0, ab", len(slugs), slugs[:min(3, len(slugs))])
	}
}

func TestOperatorSeesEachProjectAsSlugAndCreatedAtOnly(t *testing.T) {
	w := get(newTestRouter(), "/v1/projects?limit=1", "Bearer "+instanceKey)

	if !strings.HasPrefix(w.Body.String(), `{"data":[{"slug":"a-b","created_at":"2026-01-02T03:04:05Z"}],"next_cursor":"`) {
		t.Errorf("body %s, want only slug and created_at", w.Body.String())
	}
}

func TestRouteMountedWithoutAuthenticateLetsNoOneThroughAsTheInstanceKey(t *testing.T) {
	r := newTestRouter()
	ok := func(c *gin.Context) { c.Status(http.StatusNoContent) }
	r.GET("/v1/test/instance", onlyInstanceKey, ok)
	r.GET("/v1/test/project", projectKeyCovering(domain.ScopePublish), ok)

	for _, path := range []string{"/v1/test/instance", "/v1/test/project"} {
		if w := get(r, path, "Bearer "+instanceKey); w.Code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", path, w.Code)
		}
	}
}
