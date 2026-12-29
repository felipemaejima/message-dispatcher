package telemetry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func ok(context.Context) error { return nil }

// get asks the telemetry port for path and returns the status and the body.
func get(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	body, _ := io.ReadAll(rec.Body)
	return rec.Code, string(body)
}

func TestOperatorProbingAHealthyProcessGetsOK(t *testing.T) {
	status, body := get(t, handler("dev", []Check{{"postgres", ok}, {"broker", ok}}), "/health")

	if status != http.StatusOK || body != `{"status":"ok"}`+"\n" {
		t.Errorf("GET /health = %d %q, want 200 {\"status\":\"ok\"}", status, body)
	}
}

func TestOperatorProbingAProcessWithFailingChecksGets503NamingThemInOrder(t *testing.T) {
	down := func(context.Context) error { return errors.New("dial tcp postgres:5432: connection refused") }

	status, body := get(t, handler("dev", []Check{{"postgres", down}, {"broker", ok}, {"consumer", down}}), "/health")

	if want := `{"status":"unavailable","failing":["postgres","consumer"]}` + "\n"; status != http.StatusServiceUnavailable || body != want {
		t.Errorf("GET /health = %d %q, want 503 %q", status, body, want)
	}
}

func TestOperatorProbingAProcessWhoseCheckHangsGets503AfterOneSecond(t *testing.T) {
	hang := make(chan struct{})
	defer close(hang)
	stuck := func(context.Context) error { <-hang; return nil } // ignores its context, like a dial without one
	start := time.Now()

	status, body := get(t, handler("dev", []Check{{"postgres", ok}, {"broker", stuck}}), "/health")

	if took := time.Since(start); took < time.Second || took > 1500*time.Millisecond {
		t.Errorf("GET /health took %v, want about 1s", took)
	}
	if want := `{"status":"unavailable","failing":["broker"]}` + "\n"; status != http.StatusServiceUnavailable || body != want {
		t.Errorf("GET /health = %d %q, want 503 %q", status, body, want)
	}
}

func TestPrometheusScrapingGetsTheBuildInfoAndTheGoCollectors(t *testing.T) {
	status, body := get(t, handler("v2.0.0", nil), "/metrics")

	for _, want := range []string{`dispatcher_build_info{version="v2.0.0"} 1`, "go_goroutines", "process_cpu_seconds_total"} {
		if status != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("GET /metrics = %d, body without %s", status, want)
		}
	}
}
