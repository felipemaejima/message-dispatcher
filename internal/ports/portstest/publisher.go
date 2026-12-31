package portstest

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Publisher is an in-memory ports.Publisher; not safe for concurrent use.
// Published holds each body it took and Queues the queue of each, in the same
// order; Err, when set, fails every Publish.
type Publisher struct {
	Published [][]byte
	Queues    []domain.Queue
	Err       error
}

var _ ports.Publisher = (*Publisher)(nil)

func (p *Publisher) Publish(_ context.Context, queue domain.Queue, body []byte) error {
	if p.Err != nil {
		return p.Err
	}
	p.Published = append(p.Published, body)
	p.Queues = append(p.Queues, queue)
	return nil
}
