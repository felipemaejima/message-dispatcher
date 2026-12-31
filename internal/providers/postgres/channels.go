package postgres

import (
	"cmp"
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
		CreatedAt: timestamptz(channel.CreatedAt), UpdatedAt: timestamptz(channel.UpdatedAt), RateLimit: float8(channel.RateLimit)}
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

func (c *Channels) ChannelsByName(ctx context.Context, project string, names []string) (_ []domain.Channel, err error) {
	defer classify(&err)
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

func (c *Channels) UpdateChannel(ctx context.Context, channel domain.Channel, readUpdatedAt time.Time, newCredentials bool, audit domain.AuditEntry) error {
	settings, err := json.Marshal(channel.Settings)
	if err != nil {
		return err
	}
	params := db.UpdateChannelParams{Project: channel.Project, Name: channel.Name, Provider: channel.Provider, AddressLabel: channel.AddressLabel,
		Settings: settings, RateLimit: float8(channel.RateLimit), CredentialsUpdatedAt: timestamptz(channel.CredentialsUpdatedAt),
		UpdatedAt: timestamptz(channel.UpdatedAt), ReadUpdatedAt: timestamptz(readUpdatedAt)}
	if newCredentials { // else the nil blob is NULL, which keeps the stored one
		if params.Credentials, err = c.cipher.seal(channel.Project, channel.Name, channel.Credentials); err != nil {
			return err
		}
	}
	return audited(ctx, c.pool, audit, func(q *db.Queries) error {
		if n, err := q.UpdateChannel(ctx, params); err != nil || n == 0 {
			return cmp.Or(err, ports.ErrChanged)
		}
		return nil
	})
}

// DeleteChannel fills the audit's before with the row its DELETE returned, in
// the audit's transaction: a read before it could be stale. The credentials
// stay out of it, as in any audit of a Channel.
func (c *Channels) DeleteChannel(ctx context.Context, project, name string, audit domain.AuditEntry) error {
	return auditedBy(ctx, c.pool, func(q *db.Queries) (domain.AuditEntry, error) {
		r, err := q.DeleteChannel(ctx, db.DeleteChannelParams{Project: project, Name: name})
		if errors.Is(err, pgx.ErrNoRows) {
			return audit, ports.ErrNotFound
		}
		if err != nil {
			return audit, err
		}
		audit.Before, err = c.channelOf(r)
		return audit, err
	})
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

func float8(f *float64) pgtype.Float8 {
	if f == nil {
		return pgtype.Float8{}
	}
	return pgtype.Float8{Float64: *f, Valid: true}
}

func timestamptz(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

// ChannelRef names a Channel across Projects.
type ChannelRef struct{ Project, Name string }

// RotateCredentials, for rotate-credentials and outside ports.Channels,
// re-encrypts with the current key every blob the current or previous key
// opens, each in its own UPDATE that only writes while the blob is still the
// one read: a row a PATCH changed in between is skipped and in neither count.
// It touches no timestamp and writes no audit_log row. A blob no key opens
// stays as it is and comes back in unreadable.
// ponytail: reads every blob at once; page by (project, name) if channels outgrows memory.
func (c *Channels) RotateCredentials(ctx context.Context) (rotated int, unreadable []ChannelRef, err error) {
	q := db.New(c.pool)
	rows, err := q.AllChannelCredentials(ctx)
	if err != nil {
		return 0, nil, err
	}
	for _, r := range rows {
		credentials, ok := c.cipher.open(r.Project, r.Name, r.Credentials)
		if !ok {
			unreadable = append(unreadable, ChannelRef{r.Project, r.Name})
			continue
		}
		blob, err := c.cipher.seal(r.Project, r.Name, credentials)
		if err != nil {
			return rotated, unreadable, err
		}
		n, err := q.RotateChannelCredentials(ctx, db.RotateChannelCredentialsParams{Rotated: blob, Project: r.Project, Name: r.Name, Read: r.Credentials})
		if err != nil {
			return rotated, unreadable, err
		}
		rotated += int(n)
	}
	return rotated, unreadable, nil
}
