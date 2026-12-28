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
