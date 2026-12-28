package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Channels implements ports.Channels: it encrypts the credentials on write and
// decrypts them on read, so the core only sees them in clear.
type Channels struct {
	pool   *pgxpool.Pool
	cipher *credentialsCipher
}

var _ ports.Channels = (*Channels)(nil)

// NewChannels takes the decoded CREDENTIALS_KEY and CREDENTIALS_KEY_PREVIOUS,
// 32 bytes each; previous is nil when absent.
func NewChannels(pool *pgxpool.Pool, current, previous []byte) (*Channels, error) {
	c, err := newCredentialsCipher(current, previous)
	if err != nil {
		return nil, err
	}
	return &Channels{pool, c}, nil
}

func (c *Channels) CreateChannel(ctx context.Context, channel domain.Channel, audit domain.AuditEntry) error {
	settings, err := json.Marshal(channel.Settings)
	if err != nil {
		return err
	}
	blob, err := c.cipher.seal(channel.Project, channel.Name, channel.Credentials)
	if err != nil {
		return err
	}
	params := db.CreateChannelParams{Project: channel.Project, Name: channel.Name, Provider: channel.Provider, AddressLabel: channel.AddressLabel,
		Settings: settings, Credentials: blob, CredentialsUpdatedAt: timestamptz(channel.CredentialsUpdatedAt),
		CreatedAt: timestamptz(channel.CreatedAt), UpdatedAt: timestamptz(channel.UpdatedAt)}
	if channel.RateLimit != nil {
		params.RateLimit = pgtype.Float8{Float64: *channel.RateLimit, Valid: true}
	}
	return audited(ctx, c.pool, audit, func(q *db.Queries) error { return q.CreateChannel(ctx, params) })
}

func (c *Channels) Channel(ctx context.Context, project, name string) (domain.Channel, error) {
	r, err := db.New(c.pool).Channel(ctx, db.ChannelParams{Project: project, Name: name})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Channel{}, ports.ErrNotFound
	}
	if err != nil {
		return domain.Channel{}, err
	}
	return c.channelOf(r)
}

func (c *Channels) ListChannels(ctx context.Context, project, after string, limit int) ([]domain.Channel, error) {
	return c.channelsOf(db.New(c.pool).ListChannels(ctx, db.ListChannelsParams{Project: project, After: after, MaxRows: int32(limit)}))
}

func (c *Channels) ChannelsByName(ctx context.Context, project string, names []string) ([]domain.Channel, error) {
	return c.channelsOf(db.New(c.pool).ChannelsByName(ctx, db.ChannelsByNameParams{Project: project, Names: names}))
}

// channelsOf maps the rows of a query that returned err.
func (c *Channels) channelsOf(rows []db.Channel, err error) ([]domain.Channel, error) {
	if err != nil {
		return nil, err
	}
	channels := make([]domain.Channel, len(rows))
	for i, r := range rows {
		if channels[i], err = c.channelOf(r); err != nil {
			return nil, err
		}
	}
	return channels, nil
}

// channelOf maps a channels row, decrypting its credentials: one no key opens
// comes Unreadable, without credentials, and is no error.
func (c *Channels) channelOf(r db.Channel) (domain.Channel, error) {
	ch := domain.Channel{Project: r.Project, Name: r.Name, Provider: r.Provider, AddressLabel: r.AddressLabel,
		CredentialsUpdatedAt: r.CredentialsUpdatedAt.Time, CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time}
	if err := json.Unmarshal(r.Settings, &ch.Settings); err != nil {
		return domain.Channel{}, err
	}
	if r.RateLimit.Valid {
		ch.RateLimit = &r.RateLimit.Float64
	}
	var ok bool
	ch.Credentials, ok = c.cipher.open(r.Project, r.Name, r.Credentials)
	ch.Unreadable = !ok
	return ch, nil
}

func timestamptz(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
