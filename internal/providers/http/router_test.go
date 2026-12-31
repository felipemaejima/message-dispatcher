package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/felipemaejima/message-dispatcher/docs/api"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
	"github.com/gin-gonic/gin"
)

func newTestLogger() *slog.Logger { return slog.New(slog.NewJSONHandler(io.Discard, nil)) }

func newTestRouter() *gin.Engine { return router(newTestLogger(), testServices()) }

// newLoggedRouter is newTestRouter with its JSON log, at debug, kept in the returned buffer.
func newLoggedRouter() (*gin.Engine, *bytes.Buffer) {
	var logs bytes.Buffer
	return router(slog.New(slog.NewJSONHandler(&logs, atDebug)), testServices()), &logs
}

// atDebug writes every level, as an operator with LOG_LEVEL=debug sees.
var atDebug = &slog.HandlerOptions{Level: slog.LevelDebug}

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
	r, logs := newLoggedRouter()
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
	r, logs := newLoggedRouter()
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
	if line := requestLine(t, logs); line["status"] != 500.0 || line["request_id"] != "req-panic" {
		t.Errorf("request line %v, want status 500 and request_id req-panic", line)
	}
}

// requestLine returns the one "request" line in a JSON log.
func requestLine(t *testing.T, logs *bytes.Buffer) map[string]any {
	t.Helper()
	var found map[string]any
	for _, raw := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n")) {
		var line map[string]any
		if err := json.Unmarshal(raw, &line); err != nil {
			t.Fatalf("log line %q is not JSON: %v", raw, err)
		}
		if line["msg"] == "request" {
			if found != nil {
				t.Fatalf("two request lines in %s", logs.String())
			}
			found = line
		}
	}
	if found == nil {
		t.Fatalf("no request line in %s", logs.String())
	}
	return found
}

func TestOperatorSeesEachRequestLineAtTheLevelOfItsStatusAndThe500sCause(t *testing.T) {
	for _, tc := range []struct {
		path, level string
		status      float64
		route       string
		err         bool
	}{
		{"/v1/openapi.yaml", "DEBUG", 200, "/v1/openapi.yaml", false},
		{"/v1/nope", "INFO", 404, "unmatched", false},
		{"/v1/boom", "ERROR", 500, "/v1/boom", true},
		{"/v1/panic", "ERROR", 500, "/v1/panic", false},
	} {
		r, logs := newLoggedRouter()
		r.GET("/v1/boom", handle(func(*gin.Context) error { return errors.New("dial postgres") }))
		r.GET("/v1/panic", func(*gin.Context) { panic("boom") })

		do(r, httptest.NewRequest(http.MethodGet, tc.path, nil))

		line := requestLine(t, logs)
		if line["level"] != tc.level || line["status"] != tc.status || line["route"] != tc.route {
			t.Errorf("%s: request line %v, want level %s, status %v and route %s", tc.path, line, tc.level, tc.status, tc.route)
		}
		if _, ok := line["error"]; ok != tc.err {
			t.Errorf("%s: request line %v, want error only on the 500 that is not a panic", tc.path, line)
		}
		if panicked := strings.Contains(logs.String(), `"level":"ERROR","msg":"panic"`); panicked != (tc.path == "/v1/panic") {
			t.Errorf("%s: log %s, want a panic line only beside the panic", tc.path, logs.String())
		}
	}
}

func TestOperatorSeesNoErrorOnARequestLineBelow500(t *testing.T) {
	r, logs := newLoggedRouter()
	r.GET("/v1/teapot", func(c *gin.Context) { // as Gin's render does when the write fails
		_ = c.Error(errors.New("write: broken pipe"))
		c.Status(http.StatusTeapot)
	})

	do(r, httptest.NewRequest(http.MethodGet, "/v1/teapot", nil))

	if line := requestLine(t, logs); line["status"] != 418.0 || line["error"] != nil {
		t.Errorf("request line %v, want 418 without error", line)
	}
}

func TestOperatorReadingTheRequestLogNeverSeesTheKeyTheIdempotencyKeyTheRecipientNorTheQuery(t *testing.T) {
	const message = `{"content": {"email": {"subject": "Oi", "html": "<p>Secret body</p>"}},
		"to": [{"external_id": "u-carol", "addresses": {"email": "carol@example.com"}, "attributes": {"plan": "gold-tier"}}]}`
	var logs bytes.Buffer
	s := testServices()
	publisher := &portstest.Publisher{}
	s.Publisher = publisher
	r := router(slog.New(slog.NewJSONHandler(&logs, atDebug)), s)
	send := func(method, target, key, body string) int {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Idempotency-Key", "order-carol-77")
		return do(r, req).Code
	}

	codes := []int{
		send(http.MethodPost, "/v1/direct-messages", publishKey, message),                                 // 202
		send(http.MethodGet, "/v1/projects?recipient=u-carol&channel=carol@example.com", instanceKey, ""), // 200
		send(http.MethodGet, "/v1/deliveries/u-carol", manageKey, ""),                                     // 404
		send(http.MethodGet, "/v1/recipients/u-carol%40example.com", manageKey, ""),                       // 404
	}
	publisher.Err = errors.New("amqp: no route")
	codes = append(codes, send(http.MethodPost, "/v1/direct-messages", publishKey, message)) // 503, the replay that fails to publish

	if want := []int{202, 200, 404, 404, 503}; !slices.Equal(codes, want) {
		t.Fatalf("statuses %v, want %v", codes, want)
	}
	for _, secret := range []string{publishKey[4:], instanceKey[4:], manageKey[4:], "Bearer", "order-carol", "u-carol", "carol@example.com",
		"gold-tier", "Secret body", "recipient=", "/v1/deliveries/u", "/v1/recipients/u"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("log leaks %q: %s", secret, logs.String())
		}
	}
	if !strings.Contains(logs.String(), `"route":"/v1/recipients/:external_id"`) {
		t.Errorf("log without the route template /v1/recipients/:external_id: %s", logs.String())
	}
	if n := strings.Count(logs.String(), `"msg":"request"`); n != 5 {
		t.Errorf("%d request lines, want 5: %s", n, logs.String())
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
	r.GET("/v1/test/:external_id", func(c *gin.Context) { got = c.Param("external_id") })

	w := do(r, httptest.NewRequest(http.MethodGet, "/v1/test/a%2Fb", nil))

	if w.Code != http.StatusOK || got != "a/b" {
		t.Errorf("status %d, param %q, want 200 and a/b", w.Code, got)
	}
}

// panicsOnRequestLine is a log handler that breaks while writing the request line.
type panicsOnRequestLine struct{ slog.Handler }

func (h panicsOnRequestLine) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "request" {
		panic("log handler broke")
	}
	return h.Handler.Handle(ctx, r)
}

func TestIntegratedSystemGets500CorrelatedByRequestIDWhenTheRequestLogPanics(t *testing.T) {
	var logs bytes.Buffer
	r := router(slog.New(panicsOnRequestLine{slog.NewJSONHandler(&logs, atDebug)}), testServices())
	r.GET("/v1/silent", func(*gin.Context) {})
	req := httptest.NewRequest(http.MethodGet, "/v1/silent", nil)
	req.Header.Set("X-Request-Id", "req-log-panic")

	w := do(r, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("status %d, want 500", w.Code)
	}
	if body := problemBody(t, w); body["type"] != problemsURL+"internal" || body["request_id"] != "req-log-panic" {
		t.Errorf("body %v, want internal with request_id req-log-panic", body)
	}
	if got := w.Header().Get("X-Request-Id"); got != "req-log-panic" {
		t.Errorf("X-Request-Id %q, want req-log-panic", got)
	}
	if !strings.Contains(logs.String(), "log handler broke") || !strings.Contains(logs.String(), "req-log-panic") {
		t.Errorf("operator cannot find the panic by its request_id in the log: %s", logs.String())
	}
}

func TestIntegratedSystemCallingARouteThatAbortsGetsTheConnectionDroppedByNetHTTP(t *testing.T) {
	r, logs := newLoggedRouter()
	r.GET("/v1/abort", func(*gin.Context) { panic(http.ErrAbortHandler) })
	w := httptest.NewRecorder()

	defer func() {
		if v := recover(); v != http.ErrAbortHandler {
			t.Errorf("panic %v, want http.ErrAbortHandler for net/http to drop the connection", v)
		}
		if w.Body.Len() != 0 || strings.Contains(logs.String(), "goroutine") {
			t.Errorf("body %q, log %s: want neither a body nor a stack", w.Body.String(), logs.String())
		}
	}()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/abort", nil))
}

func TestIntegratedSystemCallingARouteThatPanicsAfterAnsweringGetsOnlyThatAnswer(t *testing.T) {
	r, logs := newLoggedRouter()
	r.GET("/v1/partial", func(c *gin.Context) {
		c.String(http.StatusOK, "partial")
		panic("after the answer")
	})

	w := do(r, httptest.NewRequest(http.MethodGet, "/v1/partial", nil))

	if w.Code != http.StatusOK || w.Body.String() != "partial" {
		t.Errorf("status %d, body %q, want 200 and only partial", w.Code, w.Body.String())
	}
	if !strings.Contains(logs.String(), "after the answer") {
		t.Errorf("operator cannot find the panic in the log: %s", logs.String())
	}
	if line := requestLine(t, logs); line["status"] != 200.0 {
		t.Errorf("request line %v, want the status already sent, 200", line)
	}
}
