// Package rabbitmq is the RabbitMQ adapter of the Publisher and Consumer ports:
// amqp091-go stays inside this folder.
package rabbitmq

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	amqp "github.com/rabbitmq/amqp091-go"
)

var (
	consumerOutcomes = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dispatcher_consumer_outcomes_total",
		Help: "Outcomes the worker applied to the broker, by queue.",
	}, []string{"outcome", "queue"})
	rejectedPublications = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dispatcher_rejected_publications_total",
		Help: "Messages the worker dead-lettered, Publications, flow_batch and delivery_report alike, by reason and queue.",
	}, []string{"reason", "queue"})
)

// prefetch is how many messages a replica handles at once, one goroutine each.
// Calibrated on benchmark S1: docs/benchmarks/2026-12-29-s1-prefetch.md.
const prefetch = 400

// DeliveryLimit is the most returns by reject a message takes before the broker
// dead-letters it as poison: retry(attempt, n) rejects at most MaxAttempts-1
// times, so only a message that drops the worker many times reaches it.
const DeliveryLimit = 20

// settleWait is how long Consume waits, after the last outcome, before closing
// its channel: 50 times the margin measured on RabbitMQ 4.3 with prefetch settlements at once.
const settleWait = time.Second

// queues are the queues the topology declares and Consume consumes.
var queues = [...]domain.Queue{domain.QueueDefault, domain.QueueBulk}

// ReasonHeader carries the dead-letter reason on a message in <queue>.dead.
const ReasonHeader = "x-dispatcher-reason"

// Broker is one connection per process to RabbitMQ, on the queue, the bulk
// queue and their dead-letter queue: the Publisher of serve and the Consumer of work.
type Broker struct {
	url   string
	queue string

	mu   sync.Mutex
	conn *amqp.Connection

	consuming atomic.Int32 // queues consuming now, inside Consume
}

var (
	_ ports.Publisher = (*Broker)(nil)
	_ ports.Consumer  = (*Broker)(nil)
)

// Dial opens the connection and declares the topology, idempotently: queue,
// queue.bulk and queue.dead, all quorum, the first two with the same arguments,
// dead-lettering to the one queue.dead, with deliveryLimit and a delayed retry
// of every returned message: it waits
// min(minDelay × max(1, delivery-count), maxDelay) before it is ready again.
// Without the broker it fails, and the process does not start.
func Dial(url, queue string, minDelay, maxDelay time.Duration, deliveryLimit int) (*Broker, error) {
	b := &Broker{url: url, queue: queue}
	conn, err := b.connection()
	if err != nil {
		return nil, err
	}
	ch, err := conn.Channel()
	if err != nil {
		return nil, err
	}
	defer ch.Close()
	if _, err := ch.QueueDeclare(queue+".dead", true, false, false, false, amqp.Table{"x-queue-type": "quorum"}); err != nil {
		return nil, err
	}
	args := amqp.Table{"x-queue-type": "quorum",
		"x-dead-letter-exchange": "", "x-dead-letter-routing-key": queue + ".dead",
		"x-delayed-retry-type": "all", "x-delayed-retry-min": minDelay.Milliseconds(), "x-delayed-retry-max": maxDelay.Milliseconds(),
		"x-delivery-limit": int64(deliveryLimit)}
	for _, q := range queues {
		if _, err := ch.QueueDeclare(b.name(q), true, false, false, false, args); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// Close closes the connection.
func (b *Broker) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn == nil {
		return nil
	}
	return b.conn.Close()
}

// connection is the open connection, reopened when it dropped.
func (b *Broker) connection() (*amqp.Connection, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn != nil && !b.conn.IsClosed() {
		return b.conn, nil
	}
	// 10 s for dial and handshake, so a SIGTERM during boot still exits within the 30 s grace.
	conn, err := amqp.DialConfig(b.url, amqp.Config{Locale: "en_US", Dial: amqp.DefaultDial(10 * time.Second)})
	if err != nil {
		return nil, err
	}
	b.conn = conn
	return conn, nil
}

// Ping is serve's /health check of the broker, outside the Publisher port: nil
// with the connection open, otherwise it reopens it as a publish would. The
// dial ignores ctx (it has its own 10 s); /health bounds the wait.
func (b *Broker) Ping(context.Context) error {
	_, err := b.connection()
	return err
}

// Publish puts body on queue, persistent, and waits for the broker's
// confirm: an error if there is no route, the confirm is negative or ctx ends.
// A dropped connection is reopened first.
func (b *Broker) Publish(ctx context.Context, queue domain.Queue, body []byte) error {
	return b.publish(ctx, b.name(queue), body, nil)
}

// name is the queue's name on the broker: MESSAGES_QUEUE, or MESSAGES_QUEUE.bulk.
func (b *Broker) name(queue domain.Queue) string {
	if queue == domain.QueueBulk {
		return b.queue + ".bulk"
	}
	return b.queue
}

// publish sends with mandatory on a channel of its own, so a basic.return is
// this message's.
// ponytail: um channel AMQP por publish; pool de channels se o benchmark acusar.
func (b *Broker) publish(ctx context.Context, queue string, body []byte, headers amqp.Table) error {
	conn, err := b.connection()
	if err != nil {
		return err
	}
	ch, err := conn.Channel()
	if err != nil {
		return err
	}
	defer ch.Close()
	if err := ch.Confirm(false); err != nil {
		return err
	}
	returns := ch.NotifyReturn(make(chan amqp.Return, 1))
	confirm, err := ch.PublishWithDeferredConfirmWithContext(ctx, "", queue, true, false, amqp.Publishing{
		ContentType: "application/json", DeliveryMode: amqp.Persistent, Headers: headers, Body: body})
	if err != nil {
		return err
	}
	acked, err := confirm.WaitContext(ctx)
	switch {
	case err != nil:
		return err
	case !acked:
		return errors.New("rabbitmq: publish not confirmed")
	}
	// The broker sends basic.return before the basic.ack of the same message.
	select {
	case r := <-returns:
		return errors.New("rabbitmq: publish returned: " + r.ReplyText)
	default:
		return nil
	}
}

// Consume consumes queue and queue.bulk, each on a channel of its own with
// basic.qos prefetch, into the same handler: up to prefetch handlers at once per
// queue, each message on its own goroutine, and applies each outcome with its
// own ack on the channel it came from, so a return goes back to its queue. When
// ctx ends it cancels both consumers and waits for the handlers; when the
// connection drops, the handlers get the same cancellation, the broker
// requeues the unacked, and Consume returns an error once they finish. A
// retry(postgres) on either queue pauses: both consumers are cancelled as on
// ctx's end, and Consume returns ports.ErrConsumerPaused, unless ctx ended or
// the connection dropped too.
// ponytail: work sai e o restart reconecta; reconectar no adapter se o restart pesar.
// ponytail: mesmo prefetch nas duas filas; prefetch próprio da bulk se o head-of-line do S4 pedir.
func (b *Broker) Consume(ctx context.Context, handler func(ctx context.Context, body []byte) domain.Outcome) error {
	conn, err := b.connection()
	if err != nil {
		return err
	}
	open := func() (channel, error) {
		ch, err := conn.Channel()
		if err != nil {
			return nil, err
		}
		return ch, nil
	}
	return b.consume(ctx, open, conn.NotifyClose(make(chan *amqp.Error, 1)), handler)
}

// Consuming is work's /health check of the consumer, outside the Consumer port:
// true only while both queues are consuming inside Consume.
func (b *Broker) Consuming() bool { return b.consuming.Load() == int32(len(queues)) }

// channel is the part of an AMQP channel consume uses; the unit tests fake it.
type channel interface {
	Qos(prefetchCount, prefetchSize int, global bool) error
	Consume(queue, consumer string, autoAck, exclusive, noLocal, noWait bool, args amqp.Table) (<-chan amqp.Delivery, error)
	Cancel(consumer string, noWait bool) error
	Close() error
}

// consume is Consume over a channel from open per queue, with closed notifying
// the connection's drop.
func (b *Broker) consume(ctx context.Context, open func() (channel, error), closed <-chan *amqp.Error,
	handler func(ctx context.Context, body []byte) domain.Outcome) error {
	const tag = "dispatcher"
	var chs [len(queues)]channel
	var deliveries [len(queues)]<-chan amqp.Delivery
	for i, q := range queues {
		ch, err := open()
		if err != nil {
			return err
		}
		defer ch.Close() // requeues what was prefetched and not handed out
		if err := ch.Qos(prefetch, 0, false); err != nil {
			return err
		}
		if deliveries[i], err = ch.Consume(b.name(q), tag, false, false, false, false, nil); err != nil {
			return err
		}
		chs[i] = ch
		b.consuming.Add(1)
		defer b.consuming.Add(-1)
	}
	handlers, stop := context.WithCancel(ctx)
	defer stop()
	var wg sync.WaitGroup
	var lost error
	var paused atomic.Bool
	pause := make(chan struct{}, 1)
	handle := func(queue domain.Queue, d amqp.Delivery) {
		wg.Go(func() {
			out := handler(handlers, d.Body)
			apply(d, queue, out, b.deadLetter)
			if out == domain.RetryPostgres {
				paused.Store(true)
				select {
				case pause <- struct{}{}:
				default:
				}
			}
		})
	}
loop:
	for {
		if ctx.Err() != nil { // checked first: select picks at random when a message is also ready
			break loop
		}
		select {
		case <-ctx.Done():
			break loop
		case err := <-closed:
			lost = connectionLost(err)
			break loop
		case <-pause:
			break loop
		case d, ok := <-deliveries[0]:
			if !ok {
				lost = errors.New("rabbitmq: consumer closed")
				break loop
			}
			handle(queues[0], d)
		case d, ok := <-deliveries[1]:
			if !ok {
				lost = errors.New("rabbitmq: consumer closed")
				break loop
			}
			handle(queues[1], d)
		}
	}
	for _, ch := range chs { // on a lost connection it errs at once
		ch.Cancel(tag, false)
	}
	stop()
	wg.Wait()
	if lost == nil {
		// The broker may not have applied the last settlements yet, and the channel's close
		// would return those messages counted in the delivery-count.
		// ponytail: espera fixa, sem confirmação do broker; trocar por uma barreira se o RabbitMQ der uma.
		time.Sleep(settleWait)
	}
	// Read after the wait: a handler may return retry(postgres) after the loop broke.
	if lost == nil && ctx.Err() == nil && paused.Load() {
		return ports.ErrConsumerPaused
	}
	return lost
}

// connectionLost is the error of a dropped connection; err is nil on a graceful close.
func connectionLost(err *amqp.Error) error {
	lost := errors.New("rabbitmq: connection lost")
	if err != nil { // a nil *amqp.Error in errors.Join would panic once formatted
		return errors.Join(lost, err)
	}
	return lost
}

// apply acks, returns the message to the queue, or publishes it to queue.dead
// with the reason and acks once that is confirmed: if it is not, the message
// goes back by nack. retry(attempt, n) rejects only when n passes the
// x-delivery-count, so the count never exceeds the greatest failed Attempt;
// every other return is a nack, which does not count. It counts the outcome
// once its settlement is accepted, labelled with queue, the one d came from
// (docs/specs/telemetry.md#consumer).
func apply(d amqp.Delivery, queue domain.Queue, out domain.Outcome, deadLetter func(context.Context, []byte, domain.Reason) error) {
	var err error
	outcome := "requeued"
	switch {
	case out.Kind == domain.OutcomeAck:
		outcome, err = "ack", d.Ack(false)
	case out.Kind == domain.OutcomeDeadLetter:
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if deadLetter(ctx, d.Body, out.Reason) != nil {
			err = d.Nack(false, true)
			break
		}
		if err = d.Ack(false); err == nil {
			rejectedPublications.WithLabelValues(string(out.Reason), string(queue)).Inc()
		}
		outcome = "dead_letter"
	case out.Kind == domain.OutcomeRetry && out.Cause == domain.CauseAttempt:
		outcome = "retry"
		if int64(out.Attempt) > deliveryCount(d) {
			err = d.Reject(true)
		} else {
			err = d.Nack(false, true)
		}
	case out.Kind == domain.OutcomeRetry && out.Cause == domain.CauseRateLimit:
		outcome, err = "deferred", d.Nack(false, true)
	default:
		err = d.Nack(false, true)
	}
	if err == nil {
		consumerOutcomes.WithLabelValues(outcome, string(queue)).Inc()
	}
}

// deadLetter publishes body to queue.dead with its reason.
func (b *Broker) deadLetter(ctx context.Context, body []byte, reason domain.Reason) error {
	return b.publish(ctx, b.queue+".dead", body, amqp.Table{ReasonHeader: string(reason)})
}

// deliveryCount is the message's x-delivery-count, 0 when absent.
func deliveryCount(d amqp.Delivery) int64 {
	switch n := d.Headers["x-delivery-count"].(type) {
	case int64:
		return n
	case int32:
		return int64(n)
	case int:
		return int64(n)
	}
	return 0
}
