package http

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/felipemaejima/message-dispatcher/docs/api"
	"github.com/gin-gonic/gin"
	"github.com/goccy/go-yaml"
)

var ginParam = regexp.MustCompile(`[:*](\w+)`)

// drift lists, both ways, the operations that are routes without a path in the
// OpenAPI or paths without a route. Paths are relative to the /v1 server.
func drift(t *testing.T, routes gin.RoutesInfo, spec []byte) []string {
	t.Helper()
	var doc struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(spec, &doc); err != nil {
		t.Fatalf("openapi.yaml: %v", err)
	}
	documented := map[string]bool{}
	for path, ops := range doc.Paths {
		for method := range ops {
			if slices.Contains([]string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}, method) {
				documented[strings.ToUpper(method)+" "+path] = true
			}
		}
	}
	var out []string
	for _, r := range routes {
		op := r.Method + " " + ginParam.ReplaceAllString(strings.TrimPrefix(r.Path, "/v1"), "{$1}")
		if !documented[op] {
			out = append(out, "route without path: "+op)
		}
		delete(documented, op)
	}
	for op := range documented {
		out = append(out, "path without route: "+op)
	}
	return out
}

func TestContributorSeesRoutesAndOpenAPIAgree(t *testing.T) {
	if d := drift(t, newTestRouter().Routes(), api.OpenAPI); len(d) > 0 {
		t.Errorf("docs/api/openapi.yaml and the router drifted:\n%s", strings.Join(d, "\n"))
	}
}

func TestContributorAddingARouteWithoutItsPathSeesTheDrift(t *testing.T) {
	r := newTestRouter()
	r.DELETE("/v1/projects/:project", func(*gin.Context) {})

	d := drift(t, r.Routes(), api.OpenAPI)

	if !slices.Equal(d, []string{"route without path: DELETE /projects/{project}"}) {
		t.Errorf("got %q", d)
	}
}

func TestContributorDocumentingAPathWithoutItsRouteSeesTheDrift(t *testing.T) {
	spec := []byte(strings.Replace(string(api.OpenAPI), "paths:\n", "paths:\n  /projects/{id}:\n    parameters: []\n    get:\n      responses: {}\n", 1))

	d := drift(t, newTestRouter().Routes(), spec)

	if !slices.Equal(d, []string{"path without route: GET /projects/{id}"}) {
		t.Errorf("got %q", d)
	}
}
