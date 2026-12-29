package rabbitmq

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	amqp "github.com/rabbitmq/amqp091-go"
)

// brokerOn dials a Broker on a queue of its own, fresh, and returns it with a
// channel to look at the queues.
func brokerOn(t *testing.T) (*Broker, *amqp.Channel, string) {
	t.Helper()
	if testing.Short() {
		t.Skip("integracao: exige RabbitMQ no ar")
	}
	url := os.Getenv("RABBITMQ_BROKER_URL")
	if url == "" {
		t.Skip("integracao: sem RABBITMQ_BROKER_URL no ambiente")
	}
	queue := fmt.Sprintf("test.%s.%d", t.Name(), time.Now().UnixNano())
	b, err := Dial(url, queue)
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
	b, ch, queue := brokerOn(t)

	if err := b.Publish(context.Background(), []byte(`{"version":2}`)); err != nil {
		t.Fatalf("erro no publish: %v", err)
	}

	if n := ready(t, ch, queue, 1); n != 1 {
		t.Errorf("%d mensagens na fila, quer 1", n)
	}
	// Redeclaring with the same arguments only succeeds if Dial declared exactly these.
	args := amqp.Table{"x-queue-type": "quorum", "x-dead-letter-exchange": "", "x-dead-letter-routing-key": queue + ".dead"}
	if _, err := ch.QueueDeclare(queue, true, false, false, false, args); err != nil {
		t.Fatalf("fila com outros argumentos: %v", err)
	}
}

func TestAPIPublishingWithoutARouteGetsAnError(t *testing.T) {
	b, ch, queue := brokerOn(t)
	if _, err := ch.QueueDelete(queue, false, false, false); err != nil {
		t.Fatal(err)
	}

	if err := b.Publish(context.Background(), []byte(`{}`)); err == nil {
		t.Error("publish sem rota voltou nil, quer erro")
	}
}

func TestWorkerDeadLetteringAMessagePutsItOnTheDeadQueueWithTheReason(t *testing.T) {
	b, ch, queue := brokerOn(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- b.Consume(ctx, func(context.Context, []byte) domain.Outcome {
			return domain.DeadLetter(domain.ReasonUnsupportedVersion)
		})
	}()

	if err := b.Publish(context.Background(), []byte(`{"channel":"resend"}`)); err != nil {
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
	b, ch, queue := brokerOn(t)
	for range 3 {
		if err := b.Publish(context.Background(), []byte(`{}`)); err != nil {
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
