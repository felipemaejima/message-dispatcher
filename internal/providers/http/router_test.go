package http

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/felipemaejima/message-dispatcher/docs/api"
	"github.com/gin-gonic/gin"
)

func newTestRouter() *gin.Engine { return router(slog.New(slog.NewJSONHandler(io.Discard, nil))) }

func do(r http.Handler, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestIntegratedSystemDownloadsTheContractWithoutAuth(t *testing.T) {
	w := do(newTestRouter(), httptest.NewRequest(http.MethodGet, "/v1/openapi.yaml", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", w.Code)
	}
	if !bytes.Equal(w.Body.Bytes(), api.OpenAPI) || !bytes.HasPrefix(api.OpenAPI, []byte("openapi: 3.1")) {
		t.Errorf("body is not docs/api/openapi.yaml: %.80q", w.Body.String())
	}
}

func getContract(requestID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/v1/openapi.yaml", nil)
	if requestID != "" {
		req.Header.Set("X-Request-Id", requestID)
	}
	return do(newTestRouter(), req)
}

func TestIntegratedSystemGetsItsOwnRequestIDBack(t *testing.T) {
	for _, id := range []string{"a", "trace-01.B_c", strings.Repeat("x", 128)} {
		if got := getContract(id).Header().Get("X-Request-Id"); got != id {
			t.Errorf("sent %q, got back %q", id, got)
		}
	}
}

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestIntegratedSystemWithoutAValidRequestIDGetsAGeneratedUUID(t *testing.T) {
	seen := map[string]bool{}
	for _, id := range []string{"", "has space", "a/b", strings.Repeat("x", 129), "ação"} {
		got := getContract(id).Header().Get("X-Request-Id")
		if !uuidV4.MatchString(got) || seen[got] {
			t.Errorf("sent %q, got back %q, want a fresh UUID", id, got)
		}
		seen[got] = true
	}
}

const problemsURL = "https://github.com/felipemaejima/message-dispatcher/blob/main/docs/api/problems.md#"

// problemBody decodes an error response, failing unless it is RFC 9457 JSON.
func problemBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("Content-Type %q, want application/problem+json", ct)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q is not JSON: %v", w.Body.String(), err)
	}
	return body
}

func TestIntegratedSystemCallingAMissingRouteGetsNotFoundCorrelatedByRequestID(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/v1/nope", nil)
	req.Header.Set("X-Request-Id", "req-404")

	w := do(newTestRouter(), req)

	if w.Code != http.StatusNotFound {
		t.Errorf("status %d, want 404", w.Code)
	}
	want := map[string]any{"type": problemsURL + "not-found", "title": "Not Found", "status": 404.0, "request_id": "req-404"}
	if got := problemBody(t, w); !maps.Equal(got, want) {
		t.Errorf("body %v, want %v", got, want)
	}
	if got := w.Header().Get("X-Request-Id"); got != "req-404" {
		t.Errorf("X-Request-Id %q, want req-404", got)
	}
}

func TestIntegratedSystemHittingAnInternalFailureGets500WithoutTheInternalMessage(t *testing.T) {
	var logs bytes.Buffer
	r := router(slog.New(slog.NewJSONHandler(&logs, nil)))
	r.GET("/v1/boom", handle(func(*gin.Context) error { return errors.New("dial postgres://app:s3cret@db") }))

	w := do(r, httptest.NewRequest(http.MethodGet, "/v1/boom", nil))

	if w.Code != http.StatusInternalServerError {
		t.Errorf("status %d, want 500", w.Code)
	}
	body := problemBody(t, w)
	if body["type"] != problemsURL+"internal" || body["detail"] != nil {
		t.Errorf("body %v, want internal without detail", body)
	}
	if strings.Contains(w.Body.String(), "s3cret") {
		t.Errorf("body leaks the internal error: %s", w.Body.String())
	}
	if !strings.Contains(logs.String(), "dial postgres") {
		t.Errorf("operator cannot find the cause in the log: %s", logs.String())
	}
}

func TestIntegratedSystemHittingAPanicGets500WithoutTheInternalDetail(t *testing.T) {
	var logs bytes.Buffer
	r := router(slog.New(slog.NewJSONHandler(&logs, nil)))
	r.GET("/v1/panic", func(*gin.Context) { panic("api_key=re_s3cret") })
	req := httptest.NewRequest(http.MethodGet, "/v1/panic", nil)
	req.Header.Set("X-Request-Id", "req-panic")

	w := do(r, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("status %d, want 500", w.Code)
	}
	body := problemBody(t, w)
	if body["type"] != problemsURL+"internal" || body["detail"] != nil || body["request_id"] != "req-panic" {
		t.Errorf("body %v, want internal without detail, with request_id", body)
	}
	if strings.Contains(w.Body.String(), "s3cret") || strings.Contains(w.Body.String(), "goroutine") {
		t.Errorf("body leaks the panic: %s", w.Body.String())
	}
	if !strings.Contains(logs.String(), "re_s3cret") || !strings.Contains(logs.String(), "router_test.go") {
		t.Errorf("operator cannot find the panic and its stack in the log: %s", logs.String())
	}
}

func TestIntegratedSystemGetsTheProblemAHandlerChose(t *testing.T) {
	r := newTestRouter()
	r.GET("/v1/conflict", handle(func(*gin.Context) error {
		return fmt.Errorf("wrapped: %w", newProblem(http.StatusConflict, "conflict", "already exists"))
	}))

	w := do(r, httptest.NewRequest(http.MethodGet, "/v1/conflict", nil))

	if w.Code != http.StatusConflict {
		t.Errorf("status %d, want 409", w.Code)
	}
	if body := problemBody(t, w); body["status"] != 409.0 || body["detail"] != "already exists" || body["request_id"] != w.Header().Get("X-Request-Id") {
		t.Errorf("body %v, want 409 with detail and request_id", body)
	}
}

func TestIntegratedSystemAddressingAnIDWithASlashReachesTheHandlerUnescaped(t *testing.T) {
	r := newTestRouter()
	var got string
	r.GET("/v1/recipients/:external_id", func(c *gin.Context) { got = c.Param("external_id") })

	w := do(r, httptest.NewRequest(http.MethodGet, "/v1/recipients/a%2Fb", nil))

	if w.Code != http.StatusOK || got != "a/b" {
		t.Errorf("status %d, param %q, want 200 and a/b", w.Code, got)
	}
}
