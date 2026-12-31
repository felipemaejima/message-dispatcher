// Package metrics holds the Consumer's metrics, shared by the broker adapters:
// the binary links them all, and one name registered twice would panic at boot.
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	ConsumerOutcomes = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dispatcher_consumer_outcomes_total",
		Help: "Outcomes the worker applied to the broker, by queue.",
	}, []string{"outcome", "queue"})
	RejectedPublications = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dispatcher_rejected_publications_total",
		Help: "Publications the worker dead-lettered, by reason and queue.",
	}, []string{"reason", "queue"})
)
