package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Recipients implements ports.Recipients.
type Recipients struct{ pool *pgxpool.Pool }

var _ ports.Recipients = (*Recipients)(nil)

func NewRecipients(pool *pgxpool.Pool) *Recipients { return &Recipients{pool} }

func (r *Recipients) CreateRecipient(ctx context.Context, recipient domain.RegisteredRecipient, audit domain.AuditEntry) error {
	addresses, attributes, err := recipientColumns(recipient)
	if err != nil {
		return err
	}
	params := db.CreateRecipientParams{Project: recipient.Project, ExternalID: recipient.ExternalID, Addresses: addresses,
		Attributes: attributes, CreatedAt: timestamptz(recipient.CreatedAt), UpdatedAt: timestamptz(recipient.UpdatedAt)}
	return unstorable(audited(ctx, r.pool, audit, func(q *db.Queries) error { return q.CreateRecipient(ctx, params) }))
}

func (r *Recipients) Recipient(ctx context.Context, project, externalID string) (domain.RegisteredRecipient, error) {
	return recipientOf(db.New(r.pool).Recipient(ctx, db.RecipientParams{Project: project, ExternalID: externalID}))
}

func (r *Recipients) ListRecipients(ctx context.Context, project, after string, limit int) ([]domain.RegisteredRecipient, error) {
	rows, err := db.New(r.pool).ListRecipients(ctx, db.ListRecipientsParams{Project: project, After: after, MaxRows: int32(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]domain.RegisteredRecipient, len(rows))
	for i, row := range rows {
		if out[i], err = recipientOf(row, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// PatchRecipient is one transaction: the row's lock, the merge, the UPDATE and
// the audit row, the last two only when the merge changed something, by Go and
// then by jsonb. It returns the Recipient as stored.
func (r *Recipients) PatchRecipient(ctx context.Context, project, externalID string, patch domain.RecipientPatch, audit domain.AuditEntry) (domain.RegisteredRecipient, error) {
	var patched domain.RegisteredRecipient
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		current, err := recipientOf(q.LockRecipient(ctx, db.LockRecipientParams{Project: project, ExternalID: externalID}))
		if err != nil {
			return err
		}
		merged, changed := current.Patched(patch, audit.OccurredAt)
		if patched = current; !changed {
			return nil
		}
		addresses, attributes, err := recipientColumns(merged)
		if err != nil {
			return err
		}
		patched, err = recipientOf(q.UpdateRecipient(ctx, db.UpdateRecipientParams{Project: project, ExternalID: externalID,
			Addresses: addresses, Attributes: attributes, UpdatedAt: timestamptz(merged.UpdatedAt)}))
		if errors.Is(err, ports.ErrNotFound) { // jsonb sees no change
			patched = current
			return nil
		}
		if err != nil {
			return err
		}
		audit.Before, audit.After = current, patched
		params, err := auditParams(audit)
		if err != nil {
			return err
		}
		return q.CreateAuditEntry(ctx, params)
	})
	if err != nil {
		return domain.RegisteredRecipient{}, unstorable(err)
	}
	return patched, nil
}

// unstorable is err, or the 400 of attributes, the only free-form input, when
// jsonb refuses them: a NUL in a key or string (22P05), or a number numeric
// cannot hold, by its exponent or its digits (22003).
func unstorable(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "22P05":
			return domain.FieldErrors{{Field: "attributes", Rule: "nul"}}
		case "22003":
			return domain.FieldErrors{{Field: "attributes", Rule: "range"}}
		}
	}
	return err
}

func (r *Recipients) DeleteRecipient(ctx context.Context, project, externalID string, audit domain.AuditEntry) error {
	return audited(ctx, r.pool, audit, func(q *db.Queries) error {
		return found(q.DeleteRecipient(ctx, db.DeleteRecipientParams{Project: project, ExternalID: externalID}))
	})
}

// recipientColumns are the addresses and attributes of recipient as jsonb.
func recipientColumns(recipient domain.RegisteredRecipient) (addresses, attributes []byte, err error) {
	if addresses, err = json.Marshal(recipient.Addresses); err != nil {
		return nil, nil, err
	}
	attributes, err = json.Marshal(recipient.Attributes)
	return addresses, attributes, err
}

// recipientOf maps the recipients row of a query that returned err, or
// ports.ErrNotFound when it found none. The attributes' numbers stay
// json.Number, so a merge writes back every digit jsonb keeps.
func recipientOf(row db.Recipient, err error) (domain.RegisteredRecipient, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.RegisteredRecipient{}, ports.ErrNotFound
	}
	if err != nil {
		return domain.RegisteredRecipient{}, err
	}
	out := domain.RegisteredRecipient{Project: row.Project, ExternalID: row.ExternalID, CreatedAt: row.CreatedAt.Time, UpdatedAt: row.UpdatedAt.Time}
	if err := json.Unmarshal(row.Addresses, &out.Addresses); err != nil {
		return domain.RegisteredRecipient{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(row.Attributes))
	dec.UseNumber()
	return out, dec.Decode(&out.Attributes)
}
