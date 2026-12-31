// Package metrics holds the Consumer's metrics and the outcome label, shared by
// the broker adapters: the binary links them all, and one name registered twice
// would panic at boot.
package metrics

import (
	"github.com/felipemaejima/message-dispatcher/internal/domain"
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
		Help: "Messages the worker dead-lettered, Publications, flow_batch and delivery_report alike, by reason and queue.",
	}, []string{"reason", "queue"})
)

// OutcomeLabel is the outcome label of out in ConsumerOutcomes
// (docs/specs/telemetry.md#consumer).
func OutcomeLabel(out domain.Outcome) string {
	switch {
	case out.Kind == domain.OutcomeAck:
		return "ack"
	case out.Kind == domain.OutcomeDeadLetter:
		return "dead_letter"
	case out.Kind == domain.OutcomeRetry && out.Cause == domain.CauseAttempt:
		return "retry"
	case out.Kind == domain.OutcomeRetry && out.Cause == domain.CauseRateLimit:
		return "deferred"
	}
	return "requeued"
}
