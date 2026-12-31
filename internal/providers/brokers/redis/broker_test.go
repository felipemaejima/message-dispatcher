package redis

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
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
			t.Errorf("%+v: atraso %v, quer %v", tc.out, got, tc.want)
		}
	}
}

func TestOperatorDoesNotCountAnOutcomeWhoseEXECFailed(t *testing.T) {
	// A closed port: every command fails, as on a dropped connection.
	b := &Broker{client: goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1}), queue: "messages"}
	defer b.Close()
	for _, out := range []domain.Outcome{domain.Ack, domain.RetryAttempt(1), domain.DeadLetter(domain.ReasonInvalid)} {
		outcomes := testutil.ToFloat64(metrics.ConsumerOutcomes.WithLabelValues(metrics.OutcomeLabel(out), "default"))
		rejected := testutil.ToFloat64(metrics.RejectedPublications.WithLabelValues(string(domain.ReasonInvalid), "default"))

		err := b.apply(domain.QueueDefault, "1-0", []byte(`{}`), out)

		if err == nil {
			t.Errorf("%+v: apply on a Redis down returned nil, want the error", out)
		}
		if testutil.ToFloat64(metrics.ConsumerOutcomes.WithLabelValues(metrics.OutcomeLabel(out), "default")) != outcomes ||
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

func TestOperatorSeesTheMoverFailInTheLogWhileRedisRefusesIt(t *testing.T) {
	// A closed port, dialed once: every command fails at once, as on a dropped connection.
	b := &Broker{client: goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialerRetries: 1}), queue: "messages"}
	defer b.Close()
	var logs bytes.Buffer // read once MoveDelayed returned: no writer left
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	ctx, cancel := context.WithTimeout(context.Background(), 1900*time.Millisecond) // one tick

	b.MoveDelayed(ctx)
	cancel()

	queues := map[any]bool{}
	for _, raw := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n")) {
		var line map[string]any
		if json.Unmarshal(raw, &line) == nil && line["level"] == "WARN" && line["error"] != nil {
			queues[line["queue"]] = true
		}
	}
	if !queues["default"] || !queues["bulk"] {
		t.Errorf("log %s, quer um warn com queue e error por stream", logs.Bytes())
	}
}
