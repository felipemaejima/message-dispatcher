package portstest

import (
	"context"
	"slices"
	"strings"
	"time"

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
	if i := c.index(project, name); i >= 0 {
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

func (c *Channels) UpdateChannel(_ context.Context, channel domain.Channel, readUpdatedAt time.Time, newCredentials bool, audit domain.AuditEntry) error {
	i := c.index(channel.Project, channel.Name)
	if i < 0 || !c.Stored[i].UpdatedAt.Equal(readUpdatedAt) {
		return ports.ErrChanged
	}
	if !newCredentials {
		channel.Credentials, channel.Unreadable = c.Stored[i].Credentials, c.Stored[i].Unreadable
	}
	c.Stored[i] = channel
	c.Audit = append(c.Audit, audit)
	return nil
}

func (c *Channels) DeleteChannel(_ context.Context, project, name string, audit domain.AuditEntry) error {
	i := c.index(project, name)
	if i < 0 {
		return ports.ErrNotFound
	}
	audit.Before = c.Stored[i]
	c.Stored = slices.Delete(c.Stored, i, i+1)
	c.Audit = append(c.Audit, audit)
	return nil
}

func (c *Channels) index(project, name string) int {
	return slices.IndexFunc(c.Stored, func(s domain.Channel) bool { return s.Project == project && s.Name == name })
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
