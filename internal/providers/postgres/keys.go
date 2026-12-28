package postgres

import (
	"context"
	"errors"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Open opens the process's one pool on databaseURL; connections are made on first use.
func Open(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	return pgxpool.New(ctx, databaseURL)
}

// Keys implements ports.Keys.
type Keys struct{ q *db.Queries }

var _ ports.Keys = (*Keys)(nil)

func NewKeys(pool *pgxpool.Pool) *Keys { return &Keys{db.New(pool)} }

func (k *Keys) CreateInstanceKey(ctx context.Context, prefix string, hash []byte) error {
	return k.q.CreateInstanceKey(ctx, db.CreateInstanceKeyParams{Prefix: prefix, Hash: hash})
}

func (k *Keys) ListInstanceKeys(ctx context.Context) ([]domain.Key, error) {
	rows, err := k.q.ListInstanceKeys(ctx)
	if err != nil {
		return nil, err
	}
	keys := make([]domain.Key, len(rows))
	for i, r := range rows {
		keys[i] = domain.Key{ID: r.ID.String(), Prefix: r.Prefix, CreatedAt: r.CreatedAt.Time}
		if r.RevokedAt.Valid {
			keys[i].RevokedAt = &r.RevokedAt.Time
		}
	}
	return keys, nil
}

func (k *Keys) RevokeInstanceKey(ctx context.Context, id string) error {
	var uuid pgtype.UUID
	if uuid.Scan(id) != nil {
		return ports.ErrNotFound // a malformed id names no key
	}
	n, err := k.q.RevokeInstanceKey(ctx, uuid)
	if err == nil && n == 0 {
		err = ports.ErrNotFound
	}
	return err
}

func (k *Keys) KeyByHash(ctx context.Context, hash []byte) (domain.Key, error) {
	r, err := k.q.KeyByHash(ctx, hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Key{}, ports.ErrNotFound
	}
	if err != nil {
		return domain.Key{}, err
	}
	key := domain.Key{ID: r.ID.String(), Project: r.Project.String, Scope: domain.Scope(r.Scope.String), Prefix: r.Prefix, CreatedAt: r.CreatedAt.Time}
	if r.RevokedAt.Valid {
		key.RevokedAt = &r.RevokedAt.Time
	}
	return key, nil
}
