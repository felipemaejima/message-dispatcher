package ports

import "context"

// Consumer hands each queued message to handler until ctx is cancelled. The
// message in flight finishes (ack or nack) before Consume returns.
type Consumer interface {
	Consume(ctx context.Context, handler func([]byte) error) error
}
