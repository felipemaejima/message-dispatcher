package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// audited runs write and then stores entry, in one transaction: both rows or
// neither. The write goes first, for audit_log.project references the Project.
// A unique violation is ports.ErrAlreadyExists.
func audited(ctx context.Context, pool *pgxpool.Pool, entry domain.AuditEntry, write func(*db.Queries) error) error {
	params := db.CreateAuditEntryParams{Project: entry.Project, ActorType: entry.Actor.Type,
		Action: entry.Action, ResourceType: entry.ResourceType, ResourceID: entry.ResourceID}
	if err := params.ActorID.Scan(entry.Actor.ID); err != nil {
		return fmt.Errorf("audit actor id %q: %w", entry.Actor.ID, err)
	}
	var err error
	if params.Before, err = jsonb(entry.Before); err != nil {
		return err
	}
	if params.After, err = jsonb(entry.After); err != nil {
		return err
	}
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		if err := write(q); err != nil {
			return err
		}
		return q.CreateAuditEntry(ctx, params)
	})
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ports.ErrAlreadyExists
	}
	return err
}

// jsonb is v as JSON, or SQL NULL for nil (never the jsonb null).
func jsonb(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	return json.Marshal(v)
}

// AuditLog implements ports.AuditLog.
type AuditLog struct{ pool *pgxpool.Pool }

var _ ports.AuditLog = (*AuditLog)(nil)

func NewAuditLog(pool *pgxpool.Pool) *AuditLog { return &AuditLog{pool} }

func (a *AuditLog) ListAuditEntries(ctx context.Context, f ports.AuditFilter, limit int) ([]domain.AuditItem, error) {
	params := db.ListAuditEntriesParams{Project: f.Project, ResourceType: f.ResourceType, ResourceID: f.ResourceID,
		OccurredFrom: pgtype.Timestamptz{Time: f.From, Valid: true}, OccurredTo: pgtype.Timestamptz{Time: f.To, Valid: true},
		AfterID: f.After.ID, AfterOccurredAt: pgtype.Timestamptz{Time: f.After.OccurredAt, Valid: true}, MaxRows: int32(limit)}
	if f.ActorID != "" && params.ActorID.Scan(f.ActorID) != nil {
		return nil, nil // no row has an actor_id that is not a UUID
	}
	rows, err := db.New(a.pool).ListAuditEntries(ctx, params)
	if err != nil {
		return nil, err
	}
	items := make([]domain.AuditItem, len(rows))
	for i, r := range rows {
		items[i] = domain.AuditItem{ID: r.ID, OccurredAt: r.OccurredAt.Time, Actor: domain.Actor{Type: r.ActorType, ID: r.ActorID.String()},
			Action: r.Action, ResourceType: r.ResourceType, ResourceID: r.ResourceID, Before: r.Before, After: r.After}
	}
	return items, nil
}
