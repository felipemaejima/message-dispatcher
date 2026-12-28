package rabbitmq

import (
	"context"
	"errors"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

type Consumer struct {
	url   string
	queue string
}

func NewConsumer(url, queue string) *Consumer {
	return &Consumer{url: url, queue: queue}
}

// Consume declares the queue (idempotent, quorum) and consumes it until ctx is
// cancelled. Closing the channel on return requeues the unacked prefetched messages.
func (c *Consumer) Consume(ctx context.Context, handler func([]byte) error) error {
	// 10 s for dial and handshake, so a SIGTERM during boot still exits within the 30 s grace.
	conn, err := amqp.DialConfig(c.url, amqp.Config{Locale: "en_US", Dial: amqp.DefaultDial(10 * time.Second)})
	if err != nil {
		return err
	}
	defer conn.Close()

	ch, err := conn.Channel()
	if err != nil {
		return err
	}
	defer ch.Close()

	_, err = ch.QueueDeclare(c.queue, true, false, false, false, amqp.Table{"x-queue-type": "quorum"})
	if err != nil {
		return err
	}

	msgs, err := ch.Consume(c.queue, "", false, false, false, false, nil)
	if err != nil {
		return err
	}

	for {
		// Checked first: select picks at random when a message is also ready.
		if ctx.Err() != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case msg, ok := <-msgs:
			if !ok {
				return errors.New("rabbitmq: delivery channel closed")
			}
			if handler(msg.Body) != nil {
				// todo jogar para fila dlq
				msg.Nack(false, false)
				continue
			}
			msg.Ack(false)
		}
	}
}
