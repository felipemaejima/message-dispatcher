package ports

import (
	"context"
	"errors"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// Consumer hands each queued message to handler, several at once, and applies
// the domain.Outcome it returns. When ctx is cancelled it stops consuming,
// cancels the ctx the handlers got (start no new Provider call) and returns
// once the last outcome is applied. A domain.RetryPostgres stops consuming too,
// without cancelling the handlers, which finish as they would, and then
// returns ErrConsumerPaused.
type Consumer interface {
	Consume(ctx context.Context, handler func(ctx context.Context, body []byte) domain.Outcome) error
}

// ErrConsumerPaused: a handler returned domain.RetryPostgres, so Consume
// stopped consuming; the caller calls it again once Postgres answers.
var ErrConsumerPaused = errors.New("consumer paused: postgres failed")
