package rabbitmq

import (
	"context"
	"errors"
	"testing"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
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
			before := testutil.ToFloat64(consumerOutcomes.WithLabelValues(tc.want, string(queue)))

			apply(d, queue, tc.out, tc.deadLetter)

			if got := testutil.ToFloat64(consumerOutcomes.WithLabelValues(tc.want, string(queue))) - before; got != 1 {
				t.Errorf("%s on %s: outcome %q grew by %v, want 1", tc.name, queue, tc.want, got)
			}
		}
	}
}

func TestOperatorCountsEachPublicationTheWorkerDeadLetteredByItsReason(t *testing.T) {
	for _, reason := range []domain.Reason{domain.ReasonMalformed, domain.ReasonTooLarge, domain.ReasonInvalid} {
		for _, queue := range []domain.Queue{domain.QueueDefault, domain.QueueBulk} {
			before := testutil.ToFloat64(rejectedPublications.WithLabelValues(string(reason), string(queue)))

			apply(amqp.Delivery{Acknowledger: &acknowledger{}}, queue, domain.DeadLetter(reason), deadLettered)

			if got := testutil.ToFloat64(rejectedPublications.WithLabelValues(string(reason), string(queue))) - before; got != 1 {
				t.Errorf("rejected %q on %s grew by %v, want 1", reason, queue, got)
			}
		}
	}
}

func TestOperatorDoesNotCountARejectionWhoseDeadLetterWentBackToTheQueue(t *testing.T) {
	before := testutil.ToFloat64(rejectedPublications.WithLabelValues(string(domain.ReasonUnknownType), "default"))

	apply(amqp.Delivery{Acknowledger: &acknowledger{}}, domain.QueueDefault, domain.DeadLetter(domain.ReasonUnknownType), deadLetterRefused)

	if got := testutil.ToFloat64(rejectedPublications.WithLabelValues(string(domain.ReasonUnknownType), "default")) - before; got != 0 {
		t.Errorf("rejected %q grew by %v, want 0", domain.ReasonUnknownType, got)
	}
}

func TestOperatorDoesNotCountAnOutcomeTheBrokerNeverGotOnAClosedChannel(t *testing.T) {
	before := testutil.ToFloat64(consumerOutcomes.WithLabelValues("dead_letter", "default"))
	rejected := testutil.ToFloat64(rejectedPublications.WithLabelValues(string(domain.ReasonOutOfWindow), "default"))

	apply(amqp.Delivery{Acknowledger: &acknowledger{failing: true}}, domain.QueueDefault, domain.DeadLetter(domain.ReasonOutOfWindow), deadLettered)

	if got := testutil.ToFloat64(consumerOutcomes.WithLabelValues("dead_letter", "default")) - before; got != 0 {
		t.Errorf("outcome dead_letter grew by %v, want 0", got)
	}
	if got := testutil.ToFloat64(rejectedPublications.WithLabelValues(string(domain.ReasonOutOfWindow), "default")) - rejected; got != 0 {
		t.Errorf("rejected %q grew by %v, want 0", domain.ReasonOutOfWindow, got)
	}
}

func TestWorkerLosingTheBrokerByAGracefulCloseGetsALossItCanLog(t *testing.T) {
	// A graceful close notifies a nil *amqp.Error; errors.Join would keep it and panic once formatted.
	if got := connectionLost(nil).Error(); got != "rabbitmq: connection lost" {
		t.Errorf("connectionLost(nil) = %q, want %q", got, "rabbitmq: connection lost")
	}
}
