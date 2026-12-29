package http

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
)

// requestsCounted is dispatcher_http_requests_total of one route, method and code.
func requestsCounted(route, method, code string) float64 {
	return testutil.ToFloat64(httpRequests.WithLabelValues(route, method, code))
}

// durationsObserved is how many dispatcher_http_request_duration_seconds samples one route and method has.
func durationsObserved(t *testing.T, route, method string) uint64 {
	t.Helper()
	var m dto.Metric
	if err := httpDuration.WithLabelValues(route, method).(prometheus.Metric).Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetHistogram().GetSampleCount()
}

func TestOperatorCountsARequestByItsRouteTemplateNeverItsPath(t *testing.T) {
	before := requestsCounted("/v1/publications/:id", "GET", "401")
	observed := durationsObserved(t, "/v1/publications/:id", "GET")

	do(newTestRouter(), httptest.NewRequest(http.MethodGet, "/v1/publications/0198c5e2-7a4b-7cc1-9f3e-2b1a4c5d6e7f", nil))

	if got := requestsCounted("/v1/publications/:id", "GET", "401") - before; got != 1 {
		t.Errorf("requests of /v1/publications/:id GET 401 grew by %v, want 1", got)
	}
	if got := durationsObserved(t, "/v1/publications/:id", "GET") - observed; got != 1 {
		t.Errorf("durations of /v1/publications/:id GET grew by %v, want 1", got)
	}
}

func TestOperatorCountsARequestToAMissingRouteAsUnmatched(t *testing.T) {
	before := requestsCounted("unmatched", "DELETE", "404")

	do(newTestRouter(), httptest.NewRequest(http.MethodDelete, "/v1/nope/42", nil))

	if got := requestsCounted("unmatched", "DELETE", "404") - before; got != 1 {
		t.Errorf("requests of unmatched DELETE 404 grew by %v, want 1", got)
	}
}

func TestOperatorCountsAnyNonStandardMethodUnderOneLabel(t *testing.T) {
	before := requestsCounted("unmatched", "other", "404")

	do(newTestRouter(), httptest.NewRequest("BREW", "/v1/projects", nil))
	do(newTestRouter(), httptest.NewRequest("X-RANDOM-1", "/v1/projects", nil))

	if got := requestsCounted("unmatched", "other", "404") - before; got != 2 {
		t.Errorf("requests of unmatched other 404 grew by %v, want 2", got)
	}
}
