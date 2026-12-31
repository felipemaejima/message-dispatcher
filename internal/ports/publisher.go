package ports

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// Publisher puts a message on queue: nil only once the broker confirmed it
// routed and stored the message.
type Publisher interface {
	Publish(ctx context.Context, queue domain.Queue, body []byte) error
}
