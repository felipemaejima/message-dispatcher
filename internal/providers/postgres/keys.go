package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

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
type Keys struct {
	pool *pgxpool.Pool // for the audited writes
	q    *db.Queries
}

var _ ports.Keys = (*Keys)(nil)

func NewKeys(pool *pgxpool.Pool) *Keys { return &Keys{pool, db.New(pool)} }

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
	return keyOf(r), nil
}

// keyOf maps a keys row; the other queries' rows, with the same columns, convert to db.KeyByHashRow.
func keyOf(r db.KeyByHashRow) domain.Key {
	key := domain.Key{ID: r.ID.String(), Project: r.Project.String, Scope: domain.Scope(r.Scope.String), Prefix: r.Prefix, CreatedAt: r.CreatedAt.Time}
	if r.RevokedAt.Valid {
		key.RevokedAt = &r.RevokedAt.Time
	}
	return key
}

func (k *Keys) CreateProjectKey(ctx context.Context, key domain.Key, hash []byte, audit domain.AuditEntry) error {
	params := db.CreateProjectKeyParams{Project: pgtype.Text{String: key.Project, Valid: true},
		Scope: pgtype.Text{String: string(key.Scope), Valid: true}, Prefix: key.Prefix, Hash: hash,
		CreatedAt: pgtype.Timestamptz{Time: key.CreatedAt, Valid: true}}
	if err := params.ID.Scan(key.ID); err != nil {
		return fmt.Errorf("project key id %q: %w", key.ID, err)
	}
	return audited(ctx, k.pool, audit, func(q *db.Queries) error { return q.CreateProjectKey(ctx, params) })
}

func (k *Keys) ListProjectKeys(ctx context.Context, project string, afterCreatedAt time.Time, afterID string, limit int) ([]domain.Key, error) {
	params := db.ListProjectKeysParams{Project: pgtype.Text{String: project, Valid: true},
		AfterCreatedAt: pgtype.Timestamptz{Time: afterCreatedAt, Valid: true}, AfterID: pgtype.UUID{Valid: true}, MaxRows: int32(limit)}
	if afterID != "" { // else the nil UUID, below every id
		if err := params.AfterID.Scan(afterID); err != nil {
			return nil, fmt.Errorf("after id %q: %w", afterID, err)
		}
	}
	rows, err := k.q.ListProjectKeys(ctx, params)
	if err != nil {
		return nil, err
	}
	keys := make([]domain.Key, len(rows))
	for i, r := range rows {
		keys[i] = keyOf(db.KeyByHashRow(r))
	}
	return keys, nil
}

func (k *Keys) ProjectKey(ctx context.Context, project, id string) (domain.Key, error) {
	var uuid pgtype.UUID
	if uuid.Scan(id) != nil {
		return domain.Key{}, ports.ErrNotFound // a malformed id names no key
	}
	r, err := k.q.ProjectKey(ctx, db.ProjectKeyParams{ID: uuid, Project: pgtype.Text{String: project, Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Key{}, ports.ErrNotFound
	}
	if err != nil {
		return domain.Key{}, err
	}
	return keyOf(db.KeyByHashRow(r)), nil
}

// errUnchanged rolls back the audit row of a write that found nothing to change:
// a key already revoked, a PUT of the current Template version.
var errUnchanged = errors.New("nothing to change")

func (k *Keys) RevokeProjectKey(ctx context.Context, key domain.Key, audit domain.AuditEntry) error {
	params := db.RevokeProjectKeyParams{Project: pgtype.Text{String: key.Project, Valid: true},
		RevokedAt: pgtype.Timestamptz{Time: *key.RevokedAt, Valid: true}}
	if err := params.ID.Scan(key.ID); err != nil {
		return fmt.Errorf("project key id %q: %w", key.ID, err)
	}
	err := audited(ctx, k.pool, audit, func(q *db.Queries) error {
		n, err := q.RevokeProjectKey(ctx, params)
		if err == nil && n == 0 {
			err = errUnchanged
		}
		return err
	})
	if errors.Is(err, errUnchanged) {
		return nil
	}
	return err
}
