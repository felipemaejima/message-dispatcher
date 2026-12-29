// Package telemetry is the internal port of serve and work, apart from the
// API: GET /metrics and GET /health, without authentication.
package telemetry

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// buildInfo is 1 with the binary's version.
// ponytail: registry padrão; registry por processo se as séries zeradas incomodarem.
var buildInfo = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Name: "dispatcher_build_info",
	Help: "Always 1, labelled with the version of the binary.",
}, []string{"version"})

// checkTimeout bounds each check, run in sequence: within the 3 s of the healthcheck subcommand.
const checkTimeout = time.Second

// Check is one /health check: Name goes in failing when Func errs.
type Check struct {
	Name string
	Func func(context.Context) error
}

// Listen opens addr and serves /metrics and /health on it until the server
// closes. An address net.Listen refuses is the error: the process does not start.
func Listen(addr, version string, checks []Check) (*http.Server, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: handler(version, checks), ReadHeaderTimeout: 5 * time.Second}
	go srv.Serve(ln)
	return srv, nil
}

func handler(version string, checks []Check) http.Handler {
	buildInfo.WithLabelValues(version).Set(1)
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		var answer struct {
			Status  string   `json:"status"`
			Failing []string `json:"failing,omitempty"`
		}
		for _, c := range checks {
			if check(r.Context(), c.Func) != nil {
				answer.Failing = append(answer.Failing, c.Name)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if answer.Failing != nil {
			answer.Status = "unavailable"
			w.WriteHeader(http.StatusServiceUnavailable)
		} else {
			answer.Status = "ok"
		}
		json.NewEncoder(w).Encode(answer)
	})
	return mux
}

// check runs f within checkTimeout, also when f ignores its context.
func check(ctx context.Context, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
