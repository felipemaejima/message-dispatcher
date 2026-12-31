package rabbitmq

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/brokers/metrics"
	"github.com/prometheus/client_golang/prometheus/testutil"
	amqp "github.com/rabbitmq/amqp091-go"
)

// acknowledger is a fake AMQP channel that records how a message was settled,
// and refuses every settlement when failing, as a closed channel does.
type acknowledger struct {
	settled string
	failing bool
}

func (a *acknowledger) settle(how string) error {
	if a.failing {
		return amqp.ErrClosed
	}
	a.settled = how
	return nil
}

func (a *acknowledger) Ack(uint64, bool) error { return a.settle("ack") }
func (a *acknowledger) Nack(_ uint64, _, requeue bool) error {
	if requeue {
		return a.settle("nack requeue")
	}
	return a.settle("nack")
}
func (a *acknowledger) Reject(_ uint64, requeue bool) error {
	if requeue {
		return a.settle("reject requeue")
	}
	return a.settle("reject")
}

// deadLettered is a publish to queue.dead the broker confirms.
func deadLettered(context.Context, []byte, domain.Reason) error { return nil }

// deadLetterRefused is a publish to queue.dead the broker does not confirm.
func deadLetterRefused(context.Context, []byte, domain.Reason) error {
	return errors.New("rabbitmq: publish not confirmed")
}

func TestWorkerRetryingADeliveryRejectsOnlyWhenItsAttemptPassesTheDeliveryCount(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count any // x-delivery-count; nil when absent
		out   domain.Outcome
		want  string
	}{
		{"new message, attempt 1", nil, domain.RetryAttempt(1), "reject requeue"},
		{"attempt above the count", int64(2), domain.RetryAttempt(3), "reject requeue"},
		{"attempt equal to the count", int64(3), domain.RetryAttempt(3), "nack requeue"},
		{"attempt below the count", int64(4), domain.RetryAttempt(1), "nack requeue"},
		{"rate limit", nil, domain.RetryRateLimit, "nack requeue"},
		{"postgres", int64(1), domain.RetryPostgres, "nack requeue"},
		{"requeue", nil, domain.Requeue, "nack requeue"},
		{"ack", nil, domain.Ack, "ack"},
	} {
		ack := &acknowledger{}
		d := amqp.Delivery{Acknowledger: ack, Headers: amqp.Table{}}
		if tc.count != nil {
			d.Headers["x-delivery-count"] = tc.count
		}

		apply(d, domain.QueueDefault, tc.out, deadLettered)

		if ack.settled != tc.want {
			t.Errorf("%s: settled %q, want %q", tc.name, ack.settled, tc.want)
		}
	}
}

func TestOperatorCountsEachOutcomeTheWorkerAppliedToTheBroker(t *testing.T) {
	for _, tc := range []struct {
		name       string
		count      any // x-delivery-count; nil when absent
		out        domain.Outcome
		deadLetter func(context.Context, []byte, domain.Reason) error
		want       string
	}{
		{"ack", nil, domain.Ack, deadLettered, "ack"},
		{"retry by reject", nil, domain.RetryAttempt(1), deadLettered, "retry"},
		{"retry by nack", int64(3), domain.RetryAttempt(2), deadLettered, "retry"},
		{"rate limit", nil, domain.RetryRateLimit, deadLettered, "deferred"},
		{"postgres", nil, domain.RetryPostgres, deadLettered, "requeued"},
		{"SIGTERM leftover", nil, domain.Requeue, deadLettered, "requeued"},
		{"dead-letter confirmed", nil, domain.DeadLetter(domain.ReasonInvalid), deadLettered, "dead_letter"},
		{"dead-letter not confirmed, back by nack", nil, domain.DeadLetter(domain.ReasonInvalid), deadLetterRefused, "requeued"},
	} {
		for _, queue := range []domain.Queue{domain.QueueDefault, domain.QueueBulk} {
			d := amqp.Delivery{Acknowledger: &acknowledger{}, Headers: amqp.Table{}}
			if tc.count != nil {
				d.Headers["x-delivery-count"] = tc.count
			}
			before := testutil.ToFloat64(metrics.ConsumerOutcomes.WithLabelValues(tc.want, string(queue)))

			apply(d, queue, tc.out, tc.deadLetter)

			if got := testutil.ToFloat64(metrics.ConsumerOutcomes.WithLabelValues(tc.want, string(queue))) - before; got != 1 {
				t.Errorf("%s on %s: outcome %q grew by %v, want 1", tc.name, queue, tc.want, got)
			}
		}
	}
}

func TestOperatorCountsEachPublicationTheWorkerDeadLetteredByItsReason(t *testing.T) {
	for _, reason := range []domain.Reason{domain.ReasonMalformed, domain.ReasonTooLarge, domain.ReasonInvalid} {
		for _, queue := range []domain.Queue{domain.QueueDefault, domain.QueueBulk} {
			before := testutil.ToFloat64(metrics.RejectedPublications.WithLabelValues(string(reason), string(queue)))

			apply(amqp.Delivery{Acknowledger: &acknowledger{}}, queue, domain.DeadLetter(reason), deadLettered)

			if got := testutil.ToFloat64(metrics.RejectedPublications.WithLabelValues(string(reason), string(queue))) - before; got != 1 {
				t.Errorf("rejected %q on %s grew by %v, want 1", reason, queue, got)
			}
		}
	}
}

func TestOperatorDoesNotCountARejectionWhoseDeadLetterWentBackToTheQueue(t *testing.T) {
	before := testutil.ToFloat64(metrics.RejectedPublications.WithLabelValues(string(domain.ReasonUnknownType), "default"))

	apply(amqp.Delivery{Acknowledger: &acknowledger{}}, domain.QueueDefault, domain.DeadLetter(domain.ReasonUnknownType), deadLetterRefused)

	if got := testutil.ToFloat64(metrics.RejectedPublications.WithLabelValues(string(domain.ReasonUnknownType), "default")) - before; got != 0 {
		t.Errorf("rejected %q grew by %v, want 0", domain.ReasonUnknownType, got)
	}
}

func TestOperatorDoesNotCountAnOutcomeTheBrokerNeverGotOnAClosedChannel(t *testing.T) {
	before := testutil.ToFloat64(metrics.ConsumerOutcomes.WithLabelValues("dead_letter", "default"))
	rejected := testutil.ToFloat64(metrics.RejectedPublications.WithLabelValues(string(domain.ReasonOutOfWindow), "default"))

	apply(amqp.Delivery{Acknowledger: &acknowledger{failing: true}}, domain.QueueDefault, domain.DeadLetter(domain.ReasonOutOfWindow), deadLettered)

	if got := testutil.ToFloat64(metrics.ConsumerOutcomes.WithLabelValues("dead_letter", "default")) - before; got != 0 {
		t.Errorf("outcome dead_letter grew by %v, want 0", got)
	}
	if got := testutil.ToFloat64(metrics.RejectedPublications.WithLabelValues(string(domain.ReasonOutOfWindow), "default")) - rejected; got != 0 {
		t.Errorf("rejected %q grew by %v, want 0", domain.ReasonOutOfWindow, got)
	}
}

func TestWorkerLosingTheBrokerByAGracefulCloseGetsALossItCanLog(t *testing.T) {
	// A graceful close notifies a nil *amqp.Error; errors.Join would keep it and panic once formatted.
	if got := connectionLost(nil).Error(); got != "rabbitmq: connection lost" {
		t.Errorf("connectionLost(nil) = %q, want %q", got, "rabbitmq: connection lost")
	}
}

// fakeChannel is an AMQP channel consuming one queue: deliveries is what the
// broker pushes, and Consume waits for gate when it is set.
type fakeChannel struct {
	deliveries chan amqp.Delivery
	gate       chan struct{}
	consuming  chan struct{} // closed once Consume is called

	queue     string
	prefetch  int
	cancelled bool
}

func newFakeChannel() *fakeChannel {
	return &fakeChannel{deliveries: make(chan amqp.Delivery, 10), consuming: make(chan struct{})}
}

func (c *fakeChannel) Qos(prefetchCount, _ int, _ bool) error { c.prefetch = prefetchCount; return nil }
func (c *fakeChannel) Consume(queue, _ string, _, _, _, _ bool, _ amqp.Table) (<-chan amqp.Delivery, error) {
	c.queue = queue
	close(c.consuming)
	if c.gate != nil {
		<-c.gate
	}
	return c.deliveries, nil
}
func (c *fakeChannel) Cancel(string, bool) error { c.cancelled = true; return nil }
func (c *fakeChannel) Close() error              { return nil }

// consumeOn runs Consume of a Broker on queue messages over the fake channels,
// one per queue in order, and returns the Broker and Consume's result.
func consumeOn(ctx context.Context, handler func(context.Context, []byte) domain.Outcome, chs ...*fakeChannel) (*Broker, <-chan error) {
	b := &Broker{queue: "messages"}
	opened := 0
	open := func() (channel, error) {
		opened++
		return chs[opened-1], nil
	}
	done := make(chan error, 1)
	go func() { done <- b.consume(ctx, open, make(chan *amqp.Error), handler) }()
	return b, done
}

// wait is Consume's result, or a failure after 5 s.
func wait(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Consume não voltou")
		return nil
	}
}

func TestWorkerConsumesTheNormalAndTheBulkQueueIntoTheSameHandler(t *testing.T) {
	normal, bulk := newFakeChannel(), newFakeChannel()
	normalAck, bulkAck := &acknowledger{}, &acknowledger{}
	normal.deliveries <- amqp.Delivery{Acknowledger: normalAck, Body: []byte("direct message")}
	bulk.deliveries <- amqp.Delivery{Acknowledger: bulkAck, Body: []byte("flow batch")}
	ackedDefault := testutil.ToFloat64(metrics.ConsumerOutcomes.WithLabelValues("ack", "default"))
	ackedBulk := testutil.ToFloat64(metrics.ConsumerOutcomes.WithLabelValues("ack", "bulk"))
	handled := make(chan string, 2)
	ctx, cancel := context.WithCancel(context.Background())

	_, done := consumeOn(ctx, func(_ context.Context, body []byte) domain.Outcome {
		handled <- string(body)
		return domain.Ack
	}, normal, bulk)
	got := map[string]bool{}
	for range 2 {
		select {
		case body := <-handled:
			got[body] = true
		case <-time.After(5 * time.Second):
			t.Fatalf("handler got %v, want both messages", got)
		}
	}
	cancel()

	if err := wait(t, done); err != nil {
		t.Fatalf("Consume returned %v, want nil", err)
	}
	if normal.queue != "messages" || bulk.queue != "messages.bulk" || normal.prefetch != prefetch || bulk.prefetch != prefetch {
		t.Errorf("consumed %q with prefetch %d and %q with %d, want messages and messages.bulk with %d each",
			normal.queue, normal.prefetch, bulk.queue, bulk.prefetch, prefetch)
	}
	if normalAck.settled != "ack" || bulkAck.settled != "ack" {
		t.Errorf("settled %q and %q, want each acked on its own channel", normalAck.settled, bulkAck.settled)
	}
	if testutil.ToFloat64(metrics.ConsumerOutcomes.WithLabelValues("ack", "default"))-ackedDefault != 1 ||
		testutil.ToFloat64(metrics.ConsumerOutcomes.WithLabelValues("ack", "bulk"))-ackedBulk != 1 {
		t.Error("ack outcome did not grow by 1 on each queue label")
	}
	if !normal.cancelled || !bulk.cancelled {
		t.Errorf("cancelled %v and %v, want both consumers cancelled on SIGTERM", normal.cancelled, bulk.cancelled)
	}
}

func TestWorkerHittingAPostgresFailureOnOneQueuePausesBothOnceTheirHandlersFinish(t *testing.T) {
	normal, bulk := newFakeChannel(), newFakeChannel()
	normal.deliveries <- amqp.Delivery{Acknowledger: &acknowledger{}, Body: []byte("in flight")}
	var finished atomic.Bool
	started := make(chan struct{})

	_, done := consumeOn(context.Background(), func(hctx context.Context, body []byte) domain.Outcome {
		if string(body) == "postgres down" {
			return domain.RetryPostgres
		}
		close(started)
		<-hctx.Done() // the pause stops it as a SIGTERM would
		time.Sleep(50 * time.Millisecond)
		finished.Store(true)
		return domain.Requeue
	}, normal, bulk)
	<-started
	bulk.deliveries <- amqp.Delivery{Acknowledger: &acknowledger{}, Body: []byte("postgres down")}

	if err := wait(t, done); !errors.Is(err, ports.ErrConsumerPaused) {
		t.Fatalf("Consume returned %v, want ports.ErrConsumerPaused", err)
	}
	if !finished.Load() {
		t.Error("Consume returned before the normal queue's handler finished")
	}
	if !normal.cancelled || !bulk.cancelled {
		t.Errorf("cancelled %v and %v, want both consumers cancelled by the pause", normal.cancelled, bulk.cancelled)
	}
}

func TestOperatorSeesTheConsumerActiveOnlyWithBothQueuesConsuming(t *testing.T) {
	normal, bulk := newFakeChannel(), newFakeChannel()
	bulk.gate = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())

	b, done := consumeOn(ctx, func(context.Context, []byte) domain.Outcome { return domain.Ack }, normal, bulk)
	<-bulk.consuming // the normal queue consumes; the bulk one not yet

	if b.Consuming() {
		t.Error("Consuming() true with only the normal queue consuming, want false: /health lists consumer in failing")
	}
	close(bulk.gate)
	deadline := time.Now().Add(5 * time.Second)
	for !b.Consuming() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !b.Consuming() {
		t.Error("Consuming() false with both queues consuming, want true")
	}
	cancel()
	wait(t, done)
	if b.Consuming() {
		t.Error("Consuming() true after Consume returned, want false")
	}
}
