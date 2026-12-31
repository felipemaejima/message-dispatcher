package rabbitmq

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	amqp "github.com/rabbitmq/amqp091-go"
)

// minDelay and maxDelay are the short delayed retry the tests declare.
const (
	minDelay = time.Second
	maxDelay = 2 * time.Second
)

// brokerOn dials a Broker on a queue of its own, fresh, with the short delays
// and deliveryLimit, and returns it with a channel to look at the queues.
func brokerOn(t *testing.T, deliveryLimit int) (*Broker, *amqp.Channel, string) {
	t.Helper()
	if testing.Short() {
		t.Skip("integracao: exige RabbitMQ no ar")
	}
	url := os.Getenv("RABBITMQ_BROKER_URL")
	if url == "" {
		t.Skip("integracao: sem RABBITMQ_BROKER_URL no ambiente")
	}
	queue := fmt.Sprintf("test.%s.%d", t.Name(), time.Now().UnixNano())
	b, err := Dial(url, queue, minDelay, maxDelay, deliveryLimit)
	if err != nil {
		t.Fatalf("erro no Dial: %v", err)
	}
	t.Cleanup(func() { b.Close() })
	conn, err := amqp.Dial(url)
	if err != nil {
		t.Fatalf("erro conexão: %v", err)
	}
	ch, err := conn.Channel()
	if err != nil {
		t.Fatalf("erro channel: %v", err)
	}
	t.Cleanup(func() {
		ch.QueueDelete(queue, false, false, false)
		ch.QueueDelete(queue+".bulk", false, false, false)
		ch.QueueDelete(queue+".dead", false, false, false)
		conn.Close()
	})
	return b, ch, queue
}

// ready is how many messages wait in queue, polled until it is want or 5 s pass.
func ready(t *testing.T, ch *amqp.Channel, queue string, want int) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		q, err := ch.QueueDeclarePassive(queue, true, false, false, false, nil)
		if err != nil {
			t.Fatalf("fila %s: %v", queue, err)
		}
		if q.Messages == want || time.Now().After(deadline) {
			return q.Messages
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestAPIPublishingGetsTheMessageOnTheQuorumQueueWithItsDeadLetter(t *testing.T) {
	b, ch, queue := brokerOn(t, DeliveryLimit)

	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{"version":2}`)); err != nil {
		t.Fatalf("erro no publish: %v", err)
	}

	if n := ready(t, ch, queue, 1); n != 1 {
		t.Errorf("%d mensagens na fila, quer 1", n)
	}
	// Redeclaring with the same arguments only succeeds if Dial declared exactly these.
	if _, err := ch.QueueDeclare(queue, true, false, false, false, queueArgs(queue)); err != nil {
		t.Fatalf("fila com outros argumentos: %v", err)
	}
}

// queueArgs are the arguments both queues of the topology are declared with.
func queueArgs(queue string) amqp.Table {
	return amqp.Table{"x-queue-type": "quorum", "x-dead-letter-exchange": "", "x-dead-letter-routing-key": queue + ".dead",
		"x-delayed-retry-type": "all", "x-delayed-retry-min": int64(1000), "x-delayed-retry-max": int64(2000), "x-delivery-limit": int64(20)}
}

func TestOperatorStartingServeOrWorkGetsTheBulkQueueWithTheArgumentsOfTheNormalOne(t *testing.T) {
	b, ch, queue := brokerOn(t, DeliveryLimit) // Dial is the topology serve and work both run

	if err := b.Publish(context.Background(), domain.QueueBulk, []byte(`{}`)); err != nil {
		t.Fatalf("erro no publish na bulk: %v", err)
	}

	if n := ready(t, ch, queue+".bulk", 1); n != 1 {
		t.Errorf("%d mensagens na bulk, quer 1", n)
	}
	if n := ready(t, ch, queue, 0); n != 0 {
		t.Errorf("%d mensagens na normal, quer 0", n)
	}
	// The same arguments as the normal queue, dead-lettering to the one .dead.
	if _, err := ch.QueueDeclare(queue+".bulk", true, false, false, false, queueArgs(queue)); err != nil {
		t.Fatalf("bulk com outros argumentos: %v", err)
	}
}

func TestAPIHealthPingingADroppedConnectionReopensIt(t *testing.T) {
	b, ch, queue := brokerOn(t, DeliveryLimit)
	b.Close() // as if the connection dropped

	if err := b.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v, want the connection reopened", err)
	}
	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{}`)); err != nil || ready(t, ch, queue, 1) != 1 {
		t.Errorf("Publish after Ping: %v, want the message on the queue", err)
	}
}

func TestAPIHealthPingingABrokerThatIsDownGetsAnError(t *testing.T) {
	brokerOn(t, DeliveryLimit) // skips without RabbitMQ, like the rest of this file
	b := &Broker{url: "amqp://app:app@127.0.0.1:1/"}

	if err := b.Ping(context.Background()); err == nil {
		t.Error("Ping on a closed port: nil, want an error")
	}
}

func TestAPIPublishingWithoutARouteGetsAnError(t *testing.T) {
	b, ch, queue := brokerOn(t, DeliveryLimit)
	if _, err := ch.QueueDelete(queue, false, false, false); err != nil {
		t.Fatal(err)
	}

	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{}`)); err == nil {
		t.Error("publish sem rota voltou nil, quer erro")
	}
}

func TestWorkerDeadLetteringAMessagePutsItOnTheDeadQueueWithTheReason(t *testing.T) {
	b, ch, queue := brokerOn(t, DeliveryLimit)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- b.Consume(ctx, func(context.Context, []byte) domain.Outcome {
			return domain.DeadLetter(domain.ReasonUnsupportedVersion)
		})
	}()

	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{"channel":"resend"}`)); err != nil {
		t.Fatal(err)
	}

	if n := ready(t, ch, queue+".dead", 1); n != 1 {
		t.Fatalf("%d mensagens na .dead, quer 1", n)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Consume devolveu %v", err)
	}
	d, ok, err := ch.Get(queue+".dead", true)
	if err != nil || !ok || string(d.Body) != `{"channel":"resend"}` || d.Headers[ReasonHeader] != "unsupported_version" {
		t.Errorf("na .dead: %s %v (%v %v), quer o corpo com %s", d.Body, d.Headers, ok, err, ReasonHeader)
	}
	if n := ready(t, ch, queue, 0); n != 0 {
		t.Errorf("%d mensagens na fila, quer 0: a original levou ack", n)
	}
}

func TestWorkerStoppingFinishesTheMessagesInFlightAndLeavesTheRestQueued(t *testing.T) {
	b, ch, queue := brokerOn(t, DeliveryLimit)
	for range 3 {
		if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var handled, requeued atomic.Int32
	started := make(chan struct{}, 3)
	done := make(chan error, 1)
	go func() {
		done <- b.Consume(ctx, func(hctx context.Context, body []byte) domain.Outcome {
			started <- struct{}{}
			<-hctx.Done() // SIGTERM: the handler stops calling the Provider
			if handled.Add(1) == 1 {
				return domain.Ack
			}
			requeued.Add(1)
			return domain.Requeue
		})
	}()

	for range 3 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("timeout aguardando as mensagens")
		}
	}
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Consume devolveu erro: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Consume não voltou após o cancelamento")
	}
	if handled.Load() != 3 {
		t.Errorf("handler terminou %d vezes, quer 3", handled.Load())
	}
	if n := ready(t, ch, queue, 2); n != 2 {
		t.Errorf("%d mensagens prontas, quer 2 (uma com ack, duas devolvidas)", n)
	}
}

func TestWorkerHittingAPostgresFailureCancelsTheMessagesInFlightAsASIGTERMPausesAndResumesWhenCalledAgain(t *testing.T) {
	b, ch, queue := brokerOn(t, DeliveryLimit)
	for range 3 {
		if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	var handled, failing atomic.Int32
	started := make(chan struct{}, 3)
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- b.Consume(context.Background(), func(hctx context.Context, body []byte) domain.Outcome {
			started <- struct{}{}
			defer handled.Add(1)
			if failing.Add(1) == 1 {
				<-release
				return domain.RetryPostgres
			}
			<-hctx.Done() // the pause stops the others as a SIGTERM would
			return domain.Ack
		})
	}()
	for range 3 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("timeout aguardando as mensagens")
		}
	}

	close(release)

	select {
	case err := <-done:
		if !errors.Is(err, ports.ErrConsumerPaused) {
			t.Fatalf("Consume devolveu %v, quer ports.ErrConsumerPaused", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Consume não pausou")
	}
	if handled.Load() != 3 {
		t.Errorf("handler terminou %d vezes, quer 3", handled.Load())
	}
	d := getBack(t, ch, queue)
	if n, ok := d.Headers["x-delivery-count"]; ok && n != int64(0) {
		t.Errorf("x-delivery-count %#v, quer ausente ou 0: a pane não conta", n)
	}

	// Called again, as work does once Postgres answers, it consumes.
	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	handleOnce(t, b, domain.Ack)
}

func TestWorkerLosingTheBrokerCancelsTheMessagesInFlightAndReturnsTheLoss(t *testing.T) {
	b, _, _ := brokerOn(t, DeliveryLimit)
	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	inFlight := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- b.Consume(context.Background(), func(hctx context.Context, body []byte) domain.Outcome {
			close(inFlight)
			<-hctx.Done() // only the lost connection stops it
			return domain.Requeue
		})
	}()
	select {
	case <-inFlight:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout aguardando a mensagem")
	}

	b.Close()

	select {
	case err := <-done:
		if err == nil || errors.Is(err, ports.ErrConsumerPaused) || !strings.HasPrefix(err.Error(), "rabbitmq: ") {
			t.Fatalf("Consume devolveu %v, quer a perda da conexão", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Consume não voltou: o handler não foi cancelado")
	}
}

func TestWorkerPausingWithAFullPrefetchReturnsEveryMessageUncounted(t *testing.T) {
	b, ch, queue := brokerOn(t, DeliveryLimit)
	for range prefetch + 1 { // the last one comes when the first is nacked, around the cancel
		if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	var failing atomic.Int32
	started := make(chan struct{}, prefetch+1)
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- b.Consume(context.Background(), func(hctx context.Context, body []byte) domain.Outcome {
			started <- struct{}{}
			if failing.Add(1) == 1 {
				<-release
				return domain.RetryPostgres
			}
			<-hctx.Done()
			return domain.Requeue
		})
	}()
	for range prefetch {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("timeout aguardando o prefetch")
		}
	}

	close(release)

	if err := <-done; !errors.Is(err, ports.ErrConsumerPaused) {
		t.Fatalf("Consume devolveu %v, quer ports.ErrConsumerPaused", err)
	}
	for i := range prefetch + 1 {
		d := getBack(t, ch, queue)
		if n, ok := d.Headers["x-delivery-count"]; ok && n != int64(0) {
			t.Fatalf("mensagem %d com x-delivery-count %#v, quer ausente ou 0: a pausa não conta", i, n)
		}
	}
}

// handleOnce consumes queue until handler has run once, stops the consumer and
// returns when that outcome was applied.
func handleOnce(t *testing.T, b *Broker, out domain.Outcome) time.Time {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	handled := make(chan struct{})
	done := make(chan error, 1)
	var once atomic.Bool
	go func() {
		done <- b.Consume(ctx, func(context.Context, []byte) domain.Outcome {
			if once.CompareAndSwap(false, true) {
				close(handled)
			}
			return out
		})
	}()
	select {
	case <-handled:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout aguardando a mensagem")
	}
	settled := time.Now()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Consume devolveu %v", err)
	}
	return settled
}

// getBack polls queue until a message is ready again, for 10 s at most.
func getBack(t *testing.T, ch *amqp.Channel, queue string) amqp.Delivery {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		d, ok, err := ch.Get(queue, true)
		if err != nil {
			t.Fatalf("get %s: %v", queue, err)
		}
		if ok {
			return d
		}
		if time.Now().After(deadline) {
			t.Fatalf("nenhuma mensagem voltou a %s em 10 s", queue)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestWorkerRetryingTheFirstAttemptGetsTheMessageBackAfterTheMinDelayCounted(t *testing.T) {
	b, ch, queue := brokerOn(t, DeliveryLimit)
	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}

	settled := handleOnce(t, b, domain.RetryAttempt(1))
	d := getBack(t, ch, queue)

	if waited := time.Since(settled); waited < minDelay {
		t.Errorf("voltou em %v, quer ao menos %v", waited, minDelay)
	}
	if d.Headers["x-delivery-count"] != int64(1) {
		t.Errorf("x-delivery-count %#v, quer 1: o reject conta", d.Headers["x-delivery-count"])
	}
}

func TestWorkerDeferringANewMessageGetsItBackAfterTheMinDelayUncounted(t *testing.T) {
	b, ch, queue := brokerOn(t, DeliveryLimit)
	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}

	settled := handleOnce(t, b, domain.RetryRateLimit)
	d := getBack(t, ch, queue)

	if waited := time.Since(settled); waited < minDelay {
		t.Errorf("voltou em %v, quer ao menos %v: o nack sob all espera", waited, minDelay)
	}
	if n, ok := d.Headers["x-delivery-count"]; ok && n != int64(0) {
		t.Errorf("x-delivery-count %#v, quer ausente ou 0: o nack não conta", n)
	}
}

func TestWorkerRetryingPastTheDeliveryLimitHasTheBrokerDeadLetterTheMessage(t *testing.T) {
	b, ch, queue := brokerOn(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var n atomic.Int32
	go func() {
		done <- b.Consume(ctx, func(context.Context, []byte) domain.Outcome {
			return domain.RetryAttempt(int(n.Add(1))) // always above the count: a reject
		})
	}()
	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{"poison":true}`)); err != nil {
		t.Fatal(err)
	}

	d := getBack(t, ch, queue+".dead")
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Consume devolveu %v", err)
	}

	deaths, _ := d.Headers["x-death"].([]any)
	if string(d.Body) != `{"poison":true}` || len(deaths) == 0 || deaths[0].(amqp.Table)["reason"] != "delivery_limit" {
		t.Errorf("na .dead: %s %v, quer o corpo com x-death delivery_limit", d.Body, d.Headers)
	}
	if got := n.Load(); got != 2 {
		t.Errorf("handler rodou %d vezes, quer 2 (delivery-limit 1)", got)
	}
}

func TestWorkerRetryingAMessageFromTheBulkQueueGetsItBackOnTheBulkQueue(t *testing.T) {
	b, ch, queue := brokerOn(t, DeliveryLimit)
	if err := b.Publish(context.Background(), domain.QueueBulk, []byte(`{"bulk":true}`)); err != nil {
		t.Fatal(err)
	}

	handleOnce(t, b, domain.RetryAttempt(1)) // a reject
	d := getBack(t, ch, queue+".bulk")

	if string(d.Body) != `{"bulk":true}` || d.Headers["x-delivery-count"] != int64(1) {
		t.Errorf("na bulk: %s %v, quer o corpo com x-delivery-count 1", d.Body, d.Headers)
	}
	if n := ready(t, ch, queue, 0); n != 0 {
		t.Errorf("%d mensagens na normal, quer 0", n)
	}
}
