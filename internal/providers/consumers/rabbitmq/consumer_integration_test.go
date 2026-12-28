package rabbitmq

import (
	"context"
	"os"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// brokerChannel opens a fresh channel on RABBITMQ_BROKER_URL, with an empty queue.
func brokerChannel(t *testing.T, queue string) (*amqp.Connection, *amqp.Channel) {
	t.Helper()
	if testing.Short() {
		t.Skip("integracao: exige RabbitMQ no ar")
	}
	url := os.Getenv("RABBITMQ_BROKER_URL")
	if url == "" {
		t.Skip("integracao: sem RABBITMQ_BROKER_URL no ambiente")
	}
	conn, err := amqp.Dial(url)
	if err != nil {
		t.Fatalf("erro conexão: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	ch, err := conn.Channel()
	if err != nil {
		t.Fatalf("erro channel: %v", err)
	}
	if _, err := ch.QueueDelete(queue, false, false, false); err != nil {
		t.Fatalf("erro limpando fila: %v", err)
	}
	return conn, ch
}

// waitQueue waits until the consumer has declared the queue and returns how many
// messages are ready in it.
func waitQueue(t *testing.T, conn *amqp.Connection, queue string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		ch, err := conn.Channel()
		if err != nil {
			t.Fatalf("erro channel: %v", err)
		}
		q, err := ch.QueueDeclarePassive(queue, true, false, false, false, nil)
		if err == nil {
			ch.Close()
			return q.Messages
		}
		if time.Now().After(deadline) {
			t.Fatalf("fila %s não foi declarada: %v", queue, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func publish(t *testing.T, ch *amqp.Channel, queue, body string) {
	t.Helper()
	err := ch.Publish("", queue, false, false, amqp.Publishing{ContentType: "application/json", Body: []byte(body)})
	if err != nil {
		t.Fatalf("erro publish: %v", err)
	}
}

func TestWorkerDeclaresQuorumQueueAndReceivesWhatIsPublished(t *testing.T) {
	queue := "test.notifications"
	conn, ch := brokerChannel(t, queue)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	received := make(chan []byte, 1)
	go func() {
		err := NewConsumer(os.Getenv("RABBITMQ_BROKER_URL"), queue).Consume(ctx, func(body []byte) error {
			received <- body
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	}()

	waitQueue(t, conn, queue)
	// Redeclaring as quorum only succeeds if the worker declared a quorum queue.
	if _, err := ch.QueueDeclare(queue, true, false, false, false, amqp.Table{"x-queue-type": "quorum"}); err != nil {
		t.Fatalf("fila não é quorum: %v", err)
	}
	payload := `{"channel":"email","subject":"teste"}`
	publish(t, ch, queue, payload)

	select {
	case body := <-received:
		if string(body) != payload {
			t.Fatalf("payload diferente\nesperado: %s\nrecebido: %s", payload, body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout aguardando mensagem")
	}
}

func TestWorkerStoppingFinishesTheMessageInFlightAndLeavesTheRestQueued(t *testing.T) {
	queue := "test.shutdown"
	conn, ch := brokerChannel(t, queue)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	inFlight := make(chan struct{})
	release := make(chan struct{})
	handled := 0
	done := make(chan error, 1)
	go func() {
		done <- NewConsumer(os.Getenv("RABBITMQ_BROKER_URL"), queue).Consume(ctx, func([]byte) error {
			handled++
			close(inFlight)
			<-release
			return nil
		})
	}()

	waitQueue(t, conn, queue)
	publish(t, ch, queue, "first")
	publish(t, ch, queue, "second")

	select {
	case <-inFlight:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout aguardando mensagem")
	}
	cancel()
	close(release)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Consume devolveu erro: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Consume não voltou após o cancelamento")
	}
	if handled != 1 {
		t.Errorf("handler chamado %d vezes, esperado 1", handled)
	}
	// The quorum queue applies the requeue after the channel closes, not before.
	deadline := time.Now().Add(5 * time.Second)
	for ready := waitQueue(t, conn, queue); ready != 1; ready = waitQueue(t, conn, queue) {
		if time.Now().After(deadline) {
			t.Fatalf("%d mensagens prontas na fila, esperado 1 (a primeira com ack, a segunda devolvida)", ready)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
