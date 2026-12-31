package metrics

import (
	"testing"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

func TestOperatorSeesEachOutcomeUnderTheLabelOfTheTelemetryTable(t *testing.T) {
	for out, want := range map[domain.Outcome]string{
		domain.Ack:                              "ack",
		domain.RetryAttempt(3):                  "retry",
		domain.RetryRateLimit:                   "deferred",
		domain.RetryPostgres:                    "requeued",
		domain.Requeue:                          "requeued",
		domain.DeadLetter(domain.ReasonInvalid): "dead_letter",
	} {
		if got := OutcomeLabel(out); got != want {
			t.Errorf("%+v: outcome %q, quer %q", out, got, want)
		}
	}
}
