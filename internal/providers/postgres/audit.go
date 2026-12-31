package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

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
// A unique violation of a natural key is ports.ErrAlreadyExists; any other (an
// id or hash collision) stays an internal error.
func audited(ctx context.Context, pool *pgxpool.Pool, entry domain.AuditEntry, write func(*db.Queries) error) error {
	return auditedBy(ctx, pool, func(q *db.Queries) (domain.AuditEntry, error) { return entry, write(q) })
}

// auditedBy is audited for a write that only knows its entry once done, as a
// Template version numbered in the transaction.
func auditedBy(ctx context.Context, pool *pgxpool.Pool, write func(*db.Queries) (domain.AuditEntry, error)) error {
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		entry, err := write(q)
		if err != nil {
			return err
		}
		params, err := auditParams(entry)
		if err != nil {
			return err
		}
		return q.CreateAuditEntry(ctx, params)
	})
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23505" && naturalKeys[pgErr.ConstraintName] {
		return ports.ErrAlreadyExists
	}
	return err
}

// auditParams is entry as its audit_log row.
func auditParams(entry domain.AuditEntry) (db.CreateAuditEntryParams, error) {
	params := db.CreateAuditEntryParams{Project: entry.Project, OccurredAt: pgtype.Timestamptz{Time: entry.OccurredAt, Valid: true}, ActorType: entry.Actor.Type,
		Action: entry.Action, ResourceType: entry.ResourceType, ResourceID: entry.ResourceID}
	if err := params.ActorID.Scan(entry.Actor.ID); err != nil {
		return params, fmt.Errorf("audit actor id %q: %w", entry.Actor.ID, err)
	}
	var err error
	if params.Before, err = jsonb(entry.Before); err != nil {
		return params, err
	}
	params.After, err = jsonb(entry.After)
	return params, err
}

// naturalKeys are the unique constraints a client picks the value of; later
// specs add theirs.
var naturalKeys = map[string]bool{"projects_pkey": true, "channels_pkey": true, "templates_project_key": true, "recipients_pkey": true, "groups_pkey": true, "flows_project_key": true}

// jsonb is v as JSON, or SQL NULL for nil (never the jsonb null).
func jsonb(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	return json.Marshal(v)
}

// storable says whether a text column can hold s: UTF-8 without NUL.
func storable(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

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
	if !storable(f.ResourceType) || !storable(f.ResourceID) {
		return nil, nil // nor a text Postgres cannot store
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
