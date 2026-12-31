package ports

import (
	"context"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// Channels stores the Channels of each Project, credentials encrypted at rest;
// the core only sees them in clear.
type Channels interface {
	// CreateChannel stores channel and its audit entry together or neither, and
	// returns ErrAlreadyExists when its Project already has the name.
	CreateChannel(ctx context.Context, channel domain.Channel, audit domain.AuditEntry) error
	// Channel returns the Channel name of project, or ErrNotFound; one whose
	// credentials no key decrypts comes Unreadable.
	Channel(ctx context.Context, project, name string) (domain.Channel, error)
	// ListChannels returns up to limit Channels of project whose name sorts
	// after after, by name in byte order.
	ListChannels(ctx context.Context, project, after string, limit int) ([]domain.Channel, error)
	// UpdateChannel stores channel over the one of its Project and name, with its
	// audit entry, together or neither, only while the stored UpdatedAt is readUpdatedAt:
	// else, changed or deleted since, it writes nothing and returns ErrChanged.
	// It writes the credentials only when newCredentials: else it keeps the
	// stored ones as they are, also unreadable ones.
	UpdateChannel(ctx context.Context, channel domain.Channel, readUpdatedAt time.Time, newCredentials bool, audit domain.AuditEntry) error
	// DeleteChannel removes the Channel name of project, with audit, whose
	// Before it fills with the Channel deleted, together or neither, and
	// returns ErrNotFound when there is none.
	DeleteChannel(ctx context.Context, project, name string, audit domain.AuditEntry) error
	// ChannelsByName returns, in one query, the Channels of project among names;
	// a name it does not have is just absent, and unreadable ones come Unreadable.
	ChannelsByName(ctx context.Context, project string, names []string) ([]domain.Channel, error)
}
