package redis

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

func TestOperatorWithAMalformedRedisURLSeesServeRefuseWithoutThePassword(t *testing.T) {
	_, err := Dial(context.Background(), "redis://:s3cret@redis:notaport/0", "messages", time.Second, time.Second)

	if err == nil || !strings.Contains(err.Error(), "REDIS_URL") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("got %v, want an error naming REDIS_URL without the password", err)
	}
}

func TestWorkerReturningAMessageWaitsTheDelayOfItsOutcome(t *testing.T) {
	b := &Broker{minDelay: 2 * time.Minute, maxDelay: 30 * time.Minute}
	for _, tc := range []struct {
		out  domain.Outcome
		want time.Duration
	}{
		{domain.RetryAttempt(1), 2 * time.Minute},
		{domain.RetryAttempt(7), 14 * time.Minute},
		{domain.RetryAttempt(20), 30 * time.Minute}, // capped at the max
		{domain.RetryRateLimit, 2 * time.Minute},
		{domain.RetryPostgres, 2 * time.Minute},
		{domain.Requeue, 2 * time.Minute},
	} {
		if got := b.delay(tc.out); got != tc.want {
			t.Errorf("%+v: atraso %v, want %v", tc.out, got, tc.want)
		}
	}
}

func TestOperatorSeesEachOutcomeUnderTheLabelOfTheTelemetryTable(t *testing.T) {
	for out, want := range map[domain.Outcome]string{
		domain.Ack:                              "ack",
		domain.RetryAttempt(3):                  "retry",
		domain.RetryRateLimit:                   "deferred",
		domain.RetryPostgres:                    "requeued",
		domain.Requeue:                          "requeued",
		domain.DeadLetter(domain.ReasonInvalid): "dead_letter",
	} {
		if got := outcomeLabel(out); got != want {
			t.Errorf("%+v: outcome %q, want %q", out, got, want)
		}
	}
}
