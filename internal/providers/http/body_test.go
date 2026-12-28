package http

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/gin-gonic/gin"
)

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

func TestIntegratedSystemPaddingAValidBodyPast1MiBGets413(t *testing.T) {
	w := post(`{"name":"a"}` + strings.Repeat(" ", 1<<20))

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status %d, want 413", w.Code)
	}
}

func TestIntegratedSystemSendingOver1MiBToARouteReadingTheRawBodyGets413(t *testing.T) {
	r := newTestRouter()
	r.POST("/v1/webhook", handle(func(c *gin.Context) error {
		_, err := io.ReadAll(c.Request.Body)
		return err
	}))

	w := do(r, httptest.NewRequest(http.MethodPost, "/v1/webhook", strings.NewReader(strings.Repeat("x", 1<<20+1))))

	if body := problemBody(t, w); w.Code != http.StatusRequestEntityTooLarge || body["type"] != problemsURL+"payload-too-large" {
		t.Errorf("status %d, body %v, want 413 payload-too-large", w.Code, body)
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
	for _, body := range []string{``, `{"name":`, `{"name": 1}`, `[]`, `{"name":"a"} xyz`, `{"name":"a"}{}`} {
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

// hiddenRequest has a field encoding/json skips and one keyed "-".
type hiddenRequest struct {
	Hidden string `json:"-" binding:"required"`
	Dash   string `json:"-," binding:"required"`
}

func TestIntegratedSystemBreakingARuleOnAFieldKeptOutOfJSONGetsItsGoName(t *testing.T) {
	r := newTestRouter()
	r.POST("/v1/recipients", handle(func(c *gin.Context) error {
		var req hiddenRequest
		return bind(c, &req)
	}))

	w := do(r, httptest.NewRequest(http.MethodPost, "/v1/recipients", strings.NewReader(`{}`)))

	if got := validationErrors(t, w); got != `[{"field":"Hidden","rule":"required"},{"field":"-","rule":"required"}]` {
		t.Errorf("errors %s, want Hidden by its Go name and the key \"-\"", got)
	}
}

type paging struct {
	Limit int `json:"limit" binding:"max=500"`
}

// Sorting is exported: encoding/json cannot allocate an embedded pointer to an unexported struct.
type Sorting struct {
	Order string `json:"order" binding:"required"`
}

type owner struct {
	Name string `json:"name" binding:"required"`
}

// listRequest embeds structs the way encoding/json reads them: paging and Sorting
// lend their fields to the top level, owner keeps its own key.
type listRequest struct {
	paging
	*Sorting
	owner `json:"owner"`
}

func TestIntegratedSystemBreakingARuleOnAnEmbeddedFieldGetsItsJSONPath(t *testing.T) {
	r := newTestRouter()
	r.POST("/v1/deliveries/search", handle(func(c *gin.Context) error {
		var req listRequest
		return bind(c, &req)
	}))

	w := do(r, httptest.NewRequest(http.MethodPost, "/v1/deliveries/search", strings.NewReader(`{"limit":501,"order":"","owner":{}}`)))

	want := `[{"field":"limit","rule":"max"},{"field":"order","rule":"required"},{"field":"owner.name","rule":"required"}]`
	if got := validationErrors(t, w); got != want {
		t.Errorf("errors %s, want %s", got, want)
	}
}
