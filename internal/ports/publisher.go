package ports

import "context"

// Publisher puts a Publication on the queue: nil only once the broker
// confirmed it routed and stored the message.
type Publisher interface {
	Publish(ctx context.Context, body []byte) error
}
