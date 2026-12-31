package postgres

import (
	"context"
	"errors"
	"slices"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Groups implements ports.Groups.
type Groups struct{ pool *pgxpool.Pool }

var _ ports.Groups = (*Groups)(nil)

func NewGroups(pool *pgxpool.Pool) *Groups { return &Groups{pool} }

func (g *Groups) CreateGroup(ctx context.Context, group domain.Group, audit domain.AuditEntry) error {
	return audited(ctx, g.pool, audit, func(q *db.Queries) error {
		return q.CreateGroup(ctx, db.CreateGroupParams{Project: group.Project, Key: group.Key, CreatedAt: timestamptz(group.CreatedAt)})
	})
}

func (g *Groups) Group(ctx context.Context, project, key string) (domain.Group, error) {
	row, err := db.New(g.pool).Group(ctx, db.GroupParams{Project: project, Key: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Group{}, ports.ErrNotFound
	}
	return groupOf(row), err
}

func (g *Groups) ListGroups(ctx context.Context, project, after string, limit int) ([]domain.Group, error) {
	rows, err := db.New(g.pool).ListGroups(ctx, db.ListGroupsParams{Project: project, After: after, MaxRows: int32(limit)})
	out := make([]domain.Group, len(rows))
	for i, row := range rows {
		out[i] = groupOf(row)
	}
	return out, err
}

// DeleteGroup takes the members with it, by the cascade, in the same
// statement. It reads the citing Flows first, which spares the cascade, that
// runs before flow_groups' RESTRICT, in the common case. A Flow's write that
// committed in between fails the RESTRICT, and the transaction starts over,
// to see it. The audit's before is the row the DELETE returned, in the same
// transaction: a read before it could be of a Group deleted and recreated since.
// ponytail: retry sem backoff nem teto; só repete se um Flow citou o Group no meio, e a volta seguinte o vê.
func (g *Groups) DeleteGroup(ctx context.Context, project, key string, audit domain.AuditEntry) error {
	for {
		err := auditedBy(ctx, g.pool, func(q *db.Queries) (domain.AuditEntry, error) {
			flows, err := q.FlowsCitingGroup(ctx, db.FlowsCitingGroupParams{Project: project, GroupKey: key})
			if err != nil {
				return audit, err
			}
			if len(flows) > 0 {
				return audit, domain.InUse{Flows: flows}
			}
			row, err := q.DeleteGroup(ctx, db.DeleteGroupParams{Project: project, Key: key})
			if errors.Is(err, pgx.ErrNoRows) {
				return audit, ports.ErrNotFound
			}
			if err != nil {
				return audit, err
			}
			audit.Before = groupOf(row)
			return audit, nil
		})
		if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.ConstraintName != "flow_groups_group" {
			return err
		}
	}
}

func groupOf(row db.Group) domain.Group {
	return domain.Group{Project: row.Project, Key: row.Key, CreatedAt: row.CreatedAt.Time}
}

func (g *Groups) AddMembers(ctx context.Context, project, key string, externalIDs []string, audit domain.AuditEntry) error {
	return g.changeMembers(ctx, project, key, externalIDs, audit, true)
}

func (g *Groups) RemoveMembers(ctx context.Context, project, key string, externalIDs []string, audit domain.AuditEntry) error {
	return g.changeMembers(ctx, project, key, externalIDs, audit, false)
}

// changeMembers is one transaction: the key-share locks of the Group and of
// the Recipients, so neither can be deleted in the middle; then, with none
// missing, the INSERT or the DELETE, and the audit row of the ones that
// changed, only when some did. The external_ids go sorted, so concurrent calls
// lock in the same order, and the missing and the changed come out in byte order.
func (g *Groups) changeMembers(ctx context.Context, project, key string, externalIDs []string, audit domain.AuditEntry, add bool) error {
	ids := slices.Sorted(slices.Values(externalIDs))
	return pgx.BeginFunc(ctx, g.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.LockGroupKey(ctx, db.LockGroupKeyParams{Project: project, Key: key}); errors.Is(err, pgx.ErrNoRows) {
			return ports.ErrNotFound
		} else if err != nil {
			return err
		}
		registered, err := q.LockRecipientKeys(ctx, db.LockRecipientKeysParams{Project: project, ExternalIds: ids})
		if err != nil {
			return err
		}
		if missing := slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
			_, ok := slices.BinarySearch(registered, id) // both in byte order
			return ok
		}); len(missing) > 0 {
			return ports.UnknownRecipients{Missing: missing}
		}
		var changed []string
		if add {
			changed, err = q.AddMembers(ctx, db.AddMembersParams{Project: project, GroupKey: key, ExternalIds: ids})
		} else {
			changed, err = q.RemoveMembers(ctx, db.RemoveMembersParams{Project: project, GroupKey: key, ExternalIds: ids})
		}
		if err != nil || len(changed) == 0 {
			return err
		}
		slices.Sort(changed)
		if add {
			audit.After = domain.Members{ExternalIDs: changed}
		} else {
			audit.Before = domain.Members{ExternalIDs: changed}
		}
		params, err := auditParams(audit)
		if err != nil {
			return err
		}
		return q.CreateAuditEntry(ctx, params)
	})
}

func (g *Groups) ListMembers(ctx context.Context, project, key, after string, limit int) ([]string, error) {
	return db.New(g.pool).ListMembers(ctx, db.ListMembersParams{Project: project, GroupKey: key, After: after, MaxRows: int32(limit)})
}

// Audience reads the pages in a read-only REPEATABLE READ transaction, open
// while page runs: one pooled connection and one snapshot held while the lots
// of a Flow are published, a few seconds for a Group of 1M.
func (g *Groups) Audience(ctx context.Context, project string, groups, exclude []string, size int, page func([]string) error) (err error) {
	defer classify(&err)
	if exclude == nil {
		exclude = []string{} // <> ALL(NULL) holds for no row
	}
	return pgx.BeginTxFunc(ctx, g.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := db.New(tx)
		after := ""
		for {
			ids, err := q.AudiencePage(ctx, db.AudiencePageParams{Project: project, GroupKeys: groups, After: after, Exclude: exclude, MaxRows: int32(size)})
			if err != nil || len(ids) == 0 {
				return err
			}
			if err := page(ids); err != nil {
				return err
			}
			if len(ids) < size {
				return nil
			}
			after = ids[len(ids)-1]
		}
	})
}
