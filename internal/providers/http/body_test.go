package http

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/gin-gonic/gin"
)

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
	if !strings.Contains(logs.String(), "re_s3cret") || !strings.Contains(logs.String(), "body_test.go") {
		t.Errorf("operator cannot find the panic and its stack in the log: %s", logs.String())
	}
}

// recipientsRequest stands for a request body of a later spec.
type recipientsRequest struct {
	Name string `json:"name"`
	To   []struct {
		ExternalID string `json:"external_id" binding:"required"`
	} `json:"to" binding:"dive"`
}

// post sends body to a route, registered only here, that binds a recipientsRequest.
func post(body string) *httptest.ResponseRecorder {
	r := newTestRouter()
	r.POST("/v1/recipients", handle(func(c *gin.Context) error {
		var req recipientsRequest
		return bind(c, &req)
	}))
	return do(r, httptest.NewRequest(http.MethodPost, "/v1/recipients", strings.NewReader(body)))
}

func TestIntegratedSystemSendingABodyOver1MiBGets413(t *testing.T) {
	w := post(`{"name":"` + strings.Repeat("x", 1<<20) + `"}`)

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status %d, want 413", w.Code)
	}
	if body := problemBody(t, w); body["type"] != problemsURL+"payload-too-large" {
		t.Errorf("body %v, want payload-too-large", body)
	}
}

func TestIntegratedSystemSendingABodyOfExactly1MiBIsAccepted(t *testing.T) {
	prefix, suffix := `{"name":"`, `"}`
	w := post(prefix + strings.Repeat("x", 1<<20-len(prefix)-len(suffix)) + suffix)

	if w.Code != http.StatusOK {
		t.Errorf("status %d, want 200: %s", w.Code, w.Body.String())
	}
}

// validationErrors fails unless w is a 400 validation without detail, and returns its errors as JSON.
func validationErrors(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	if w.Code != http.StatusBadRequest {
		t.Errorf("status %d, want 400", w.Code)
	}
	body := problemBody(t, w)
	if body["type"] != problemsURL+"validation" || body["detail"] != nil {
		t.Errorf("body %v, want validation without detail", body)
	}
	errs, _ := json.Marshal(body["errors"])
	return string(errs)
}

func TestIntegratedSystemSendingMalformedJSONGetsOneErrorWithoutField(t *testing.T) {
	for _, body := range []string{``, `{"name":`, `{"name": 1}`, `[]`} {
		if got := validationErrors(t, post(body)); got != `[{"rule":"json"}]` {
			t.Errorf("body %q: errors %s, want one json error without field", body, got)
		}
	}
}

func TestIntegratedSystemSendingAnUnknownFieldGets400(t *testing.T) {
	if got := validationErrors(t, post(`{"name":"a","nmae":"b"}`)); got != `[{"rule":"unknown"}]` {
		t.Errorf("errors %s, want one unknown error without field", got)
	}
}

func TestIntegratedSystemBreakingABindingRuleGetsTheFieldByItsJSONPath(t *testing.T) {
	w := post(`{"to":[{"external_id":"a"},{"external_id":"b"},{"external_id":"c"},{"external_id":""}]}`)

	if got := validationErrors(t, w); got != `[{"field":"to[3].external_id","rule":"required"}]` {
		t.Errorf("errors %s, want to[3].external_id required", got)
	}
}

func TestIntegratedSystemBreakingADomainInvariantGetsTheSameErrorsAsABindingRule(t *testing.T) {
	r := newTestRouter()
	r.POST("/v1/recipients", handle(func(*gin.Context) error {
		return fmt.Errorf("create recipient: %w", domain.FieldErrors{{Field: "to[3].external_id", Rule: "too_long"}, {Rule: "empty"}})
	}))

	w := do(r, httptest.NewRequest(http.MethodPost, "/v1/recipients", nil))

	if got := validationErrors(t, w); got != `[{"field":"to[3].external_id","rule":"too_long"},{"rule":"empty"}]` {
		t.Errorf("errors %s, want the domain's field errors", got)
	}
}
