package rabbitmq

import (
	"testing"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	amqp "github.com/rabbitmq/amqp091-go"
)

// acknowledger is a fake AMQP channel that records how a message was settled.
type acknowledger struct{ settled string }

func (a *acknowledger) Ack(uint64, bool) error { a.settled = "ack"; return nil }
func (a *acknowledger) Nack(_ uint64, _, requeue bool) error {
	a.settled = "nack"
	if requeue {
		a.settled += " requeue"
	}
	return nil
}
func (a *acknowledger) Reject(_ uint64, requeue bool) error {
	a.settled = "reject"
	if requeue {
		a.settled += " requeue"
	}
	return nil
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

		(&Broker{}).apply(d, tc.out)

		if ack.settled != tc.want {
			t.Errorf("%s: settled %q, want %q", tc.name, ack.settled, tc.want)
		}
	}
}

func TestWorkerLosingTheBrokerByAGracefulCloseGetsALossItCanLog(t *testing.T) {
	// A graceful close notifies a nil *amqp.Error; errors.Join would keep it and panic once formatted.
	if got := connectionLost(nil).Error(); got != "rabbitmq: connection lost" {
		t.Errorf("connectionLost(nil) = %q, want %q", got, "rabbitmq: connection lost")
	}
}
