package portstest

import (
	"context"
	"slices"
	"strings"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Channels is an in-memory ports.Channels; not safe for concurrent use. Audit
// holds the entries the writes stored.
type Channels struct {
	Stored []domain.Channel
	Audit  []domain.AuditEntry
}

var _ ports.Channels = (*Channels)(nil)

func (c *Channels) CreateChannel(_ context.Context, channel domain.Channel, audit domain.AuditEntry) error {
	if _, err := c.Channel(context.Background(), channel.Project, channel.Name); err == nil {
		return ports.ErrAlreadyExists
	}
	c.Stored = append(c.Stored, channel)
	c.Audit = append(c.Audit, audit)
	return nil
}

func (c *Channels) Channel(_ context.Context, project, name string) (domain.Channel, error) {
	if i := slices.IndexFunc(c.Stored, func(s domain.Channel) bool { return s.Project == project && s.Name == name }); i >= 0 {
		return c.Stored[i], nil
	}
	return domain.Channel{}, ports.ErrNotFound
}

func (c *Channels) ListChannels(_ context.Context, project, after string, limit int) ([]domain.Channel, error) {
	sorted := slices.SortedFunc(slices.Values(c.Stored), func(a, b domain.Channel) int { return strings.Compare(a.Name, b.Name) })
	var out []domain.Channel
	for _, ch := range sorted {
		if ch.Project == project && ch.Name > after && len(out) < limit {
			out = append(out, ch)
		}
	}
	return out, nil
}

func (c *Channels) ChannelsByName(_ context.Context, project string, names []string) ([]domain.Channel, error) {
	var out []domain.Channel
	for _, ch := range c.Stored {
		if ch.Project == project && slices.Contains(names, ch.Name) {
			out = append(out, ch)
		}
	}
	return out, nil
}
