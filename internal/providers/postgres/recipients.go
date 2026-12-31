package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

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

func (r *Recipients) CreateRecipient(ctx context.Context, recipient domain.RegisteredRecipient, audit domain.AuditEntry) (domain.RegisteredRecipient, error) {
	addresses, attributes, err := recipientColumns(recipient)
	if err != nil {
		return domain.RegisteredRecipient{}, err
	}
	params := db.CreateRecipientParams{Project: recipient.Project, ExternalID: recipient.ExternalID, Addresses: addresses,
		Attributes: attributes, CreatedAt: timestamptz(recipient.CreatedAt), UpdatedAt: timestamptz(recipient.UpdatedAt)}
	var stored domain.RegisteredRecipient
	err = audited(ctx, r.pool, audit, func(q *db.Queries) (err error) {
		stored, err = recipientOf(q.CreateRecipient(ctx, params))
		return err
	})
	if err != nil {
		return domain.RegisteredRecipient{}, unstorable(err)
	}
	return stored, nil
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
		merged, changed, broken := current.Patched(patch, audit.OccurredAt)
		if broken != nil {
			return broken
		}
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
// cannot hold, by its exponent or its digits (22003): the backstop of
// domain.AttributesRule, which refuses both first.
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

// DeleteRecipient is one transaction: the DELETE, whose returned row is the
// audit's before, and the audit row.
func (r *Recipients) DeleteRecipient(ctx context.Context, project, externalID string, audit domain.AuditEntry) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		deleted, err := recipientOf(q.DeleteRecipient(ctx, db.DeleteRecipientParams{Project: project, ExternalID: externalID}))
		if err != nil {
			return err
		}
		audit.Before = deleted
		params, err := auditParams(audit)
		if err != nil {
			return err
		}
		return q.CreateAuditEntry(ctx, params)
	})
}

// SaveRecipients is one transaction: the missing rows created empty, the
// locks of all in byte order, the merges and one UPDATE of those that changed.
// One deleted between the insert and the locks fails the save, to be retried:
// redone, it is created again, instead of dropped without a word.
func (r *Recipients) SaveRecipients(ctx context.Context, project string, patches map[string]domain.RecipientPatch, at time.Time) (err error) {
	defer classify(&err)
	ids := slices.Sorted(maps.Keys(patches)) // byte order, as external_id's COLLATE "C"
	err = pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		if err := q.CreateMissingRecipients(ctx, db.CreateMissingRecipientsParams{Project: project, At: timestamptz(at), ExternalIds: ids}); err != nil {
			return err
		}
		rows, err := q.LockRecipients(ctx, db.LockRecipientsParams{Project: project, ExternalIds: ids})
		if err != nil {
			return err
		}
		if len(rows) < len(ids) { // a redo here, holding locks, could deadlock with another save
			return errDeletedDuringSave
		}
		update := db.UpdateRecipientsParams{Project: project, UpdatedAt: timestamptz(at)}
		for _, row := range rows {
			current, err := recipientOf(row, nil)
			if err != nil {
				return err
			}
			merged, changed, broken := current.Patched(patches[row.ExternalID], at)
			if broken != nil { // the rows are by external_id: the first refused
				return domain.RecipientRefused{ExternalID: row.ExternalID, Errors: broken}
			}
			if !changed {
				continue
			}
			addresses, attributes, err := recipientColumns(merged)
			if err != nil {
				return err
			}
			update.ExternalIds = append(update.ExternalIds, row.ExternalID)
			update.Addresses = append(update.Addresses, string(addresses))
			update.Attributes = append(update.Attributes, string(attributes))
		}
		if len(update.ExternalIds) == 0 {
			return nil
		}
		return q.UpdateRecipients(ctx, update)
	})
	return unstorable(err)
}

var errDeletedDuringSave = errors.New("a recipient was deleted during the save")

func (r *Recipients) RegisteredRecipients(ctx context.Context, project string, externalIDs []string) (_ map[string]domain.RegisteredRecipient, err error) {
	defer classify(&err)
	rows, err := db.New(r.pool).RegisteredRecipients(ctx, db.RegisteredRecipientsParams{Project: project, ExternalIds: externalIDs})
	if err != nil {
		return nil, err
	}
	out := make(map[string]domain.RegisteredRecipient, len(rows))
	for _, row := range rows {
		if out[row.ExternalID], err = recipientOf(db.Recipient{Project: project, ExternalID: row.ExternalID,
			Addresses: row.Addresses, Attributes: row.Attributes}, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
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
