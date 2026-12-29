package portstest

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Publisher is an in-memory ports.Publisher; not safe for concurrent use.
// Published holds each body it took; Err, when set, fails every Publish.
type Publisher struct {
	Published [][]byte
	Err       error
}

var _ ports.Publisher = (*Publisher)(nil)

func (p *Publisher) Publish(_ context.Context, body []byte) error {
	if p.Err != nil {
		return p.Err
	}
	p.Published = append(p.Published, body)
	return nil
}
