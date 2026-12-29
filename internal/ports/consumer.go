package ports

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// Consumer hands each queued message to handler, several at once, and applies
// the domain.Outcome it returns. When ctx is cancelled it stops consuming,
// cancels the ctx the handlers got (start no new Provider call) and returns
// once the last outcome is applied.
type Consumer interface {
	Consume(ctx context.Context, handler func(ctx context.Context, body []byte) domain.Outcome) error
}
