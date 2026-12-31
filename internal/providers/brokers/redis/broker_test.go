package redis

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/providers/brokers/metrics"
	"github.com/prometheus/client_golang/prometheus/testutil"
	goredis "github.com/redis/go-redis/v9"
)

func TestOperatorWithAMalformedRedisURLSeesServeRefuseWithoutThePassword(t *testing.T) {
	_, err := Dial(context.Background(), "redis://:s3cret@redis:notaport/0", "messages", time.Second, time.Second, time.Second, time.Second)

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

func TestOperatorDoesNotCountAnOutcomeWhoseEXECFailed(t *testing.T) {
	// A closed port: every command fails, as on a dropped connection.
	b := &Broker{client: goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1}), queue: "messages"}
	defer b.Close()
	for _, out := range []domain.Outcome{domain.Ack, domain.RetryAttempt(1), domain.DeadLetter(domain.ReasonInvalid)} {
		outcomes := testutil.ToFloat64(metrics.ConsumerOutcomes.WithLabelValues(outcomeLabel(out), "default"))
		rejected := testutil.ToFloat64(metrics.RejectedPublications.WithLabelValues(string(domain.ReasonInvalid), "default"))

		err := b.apply(domain.QueueDefault, "1-0", []byte(`{}`), out)

		if err == nil {
			t.Errorf("%+v: apply on a Redis down returned nil, want the error", out)
		}
		if testutil.ToFloat64(metrics.ConsumerOutcomes.WithLabelValues(outcomeLabel(out), "default")) != outcomes ||
			testutil.ToFloat64(metrics.RejectedPublications.WithLabelValues(string(domain.ReasonInvalid), "default")) != rejected {
			t.Errorf("%+v: counted an outcome Redis never took", out)
		}
	}
}

func TestWorkerWhoseHeartbeatRedisRefusesStopsAsOnALostConnection(t *testing.T) {
	// A closed port: every command fails, as on a dropped connection.
	b := &Broker{client: goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1}), queue: "messages", heartbeat: time.Millisecond}
	defer b.Close()
	inHand := &held{ids: map[string]bool{"1-0": true}}
	done := make(chan error, 1)

	go func() { done <- b.beat(domain.QueueDefault, inHand, make(chan struct{})) }()

	select {
	case err := <-done:
		if err == nil {
			t.Error("beat on a Redis down returned nil, want the error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("beat kept going on a Redis down")
	}
}
