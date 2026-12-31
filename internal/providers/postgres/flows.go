package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Flows implements ports.Flows.
type Flows struct{ pool *pgxpool.Pool }

var _ ports.Flows = (*Flows)(nil)

func NewFlows(pool *pgxpool.Pool) *Flows { return &Flows{pool} }

func (s *Flows) CreateFlow(ctx context.Context, f domain.Flow, audit domain.AuditEntry) (domain.Flow, error) {
	err := auditedBy(ctx, s.pool, func(q *db.Queries) (domain.AuditEntry, error) {
		templateID, err := lockReferences(ctx, q, f.Project, f.Template, f.Groups)
		if err != nil {
			return audit, err
		}
		id, err := q.CreateFlow(ctx, db.CreateFlowParams{Project: f.Project, Key: f.Key, Event: f.Event, TemplateID: templateID,
			CreatedAt: timestamptz(f.CreatedAt)})
		if err != nil {
			return audit, err
		}
		f.Groups = sortedGroups(f.Groups)
		audit.After = f
		return audit, q.AddFlowGroups(ctx, db.AddFlowGroupsParams{FlowID: id, Project: f.Project, GroupKeys: f.Groups})
	})
	if err != nil {
		return domain.Flow{}, err
	}
	return f, nil
}

func (s *Flows) Flow(ctx context.Context, project, key string) (domain.Flow, error) {
	return flowRead(ctx, db.New(s.pool), project, key)
}

func (s *Flows) ListFlows(ctx context.Context, project, after string, limit int) ([]domain.Flow, error) {
	rows, err := db.New(s.pool).ListFlows(ctx, db.ListFlowsParams{Project: project, After: after, MaxRows: int32(limit)})
	out := make([]domain.Flow, len(rows))
	for i, r := range rows {
		out[i] = flowOf(project, db.FlowRow(r))
	}
	return out, err
}

func (s *Flows) UpdateFlow(ctx context.Context, project, key string, patch domain.FlowPatch, audit domain.AuditEntry) (domain.Flow, error) {
	var result domain.Flow
	err := auditedBy(ctx, s.pool, func(q *db.Queries) (domain.AuditEntry, error) {
		id, err := q.LockFlow(ctx, db.LockFlowParams{Project: project, Key: key})
		if err != nil {
			return audit, notFound(err)
		}
		current, err := flowRead(ctx, q, project, key)
		if err != nil {
			return audit, err
		}
		next, changed := current.Patched(patch, audit.OccurredAt)
		if result = current; !changed {
			return audit, errUnchanged
		}
		groups := next.Groups
		if patch.Groups != nil {
			groups = *patch.Groups // the caller's order, for the index of a refusal
		}
		templateID, err := lockReferences(ctx, q, project, next.Template, groups)
		if err != nil {
			return audit, err
		}
		if err := q.UpdateFlow(ctx, db.UpdateFlowParams{ID: id, Event: next.Event, TemplateID: templateID, UpdatedAt: timestamptz(next.UpdatedAt)}); err != nil {
			return audit, err
		}
		if patch.Groups != nil {
			if err := q.DeleteFlowGroups(ctx, id); err != nil {
				return audit, err
			}
			if err := q.AddFlowGroups(ctx, db.AddFlowGroupsParams{FlowID: id, Project: project, GroupKeys: next.Groups}); err != nil {
				return audit, err
			}
		}
		result, audit.Before, audit.After = next, current, next
		return audit, nil
	})
	switch {
	case errors.Is(err, errUnchanged):
		return result, nil
	case err != nil:
		return domain.Flow{}, err
	}
	return result, nil
}

func (s *Flows) DeleteFlow(ctx context.Context, project, key string, audit domain.AuditEntry) error {
	return auditedBy(ctx, s.pool, func(q *db.Queries) (domain.AuditEntry, error) {
		id, err := q.LockFlow(ctx, db.LockFlowParams{Project: project, Key: key})
		if err != nil {
			return audit, notFound(err)
		}
		if audit.Before, err = flowRead(ctx, q, project, key); err != nil {
			return audit, err
		}
		return audit, q.DeleteFlow(ctx, id)
	})
}

// lockReferences takes the key share of the live Template template and of the
// Groups of project, so neither can be deleted before the transaction ends,
// and returns the Template's id, or domain.InvalidConfiguration for the
// Template and each of groups, by its place, that is not there.
func lockReferences(ctx context.Context, q *db.Queries, project, template string, groups []string) (int64, error) {
	var broken domain.FieldErrors
	var templateID int64
	if domain.ValidSlug(template) { // else none has it, and a NUL would not even reach Postgres
		id, err := q.LockLiveTemplate(ctx, db.LockLiveTemplateParams{Project: project, Key: template})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
		templateID = id // identity starts at 1: 0 is none
	}
	if templateID == 0 {
		broken = append(broken, domain.FieldError{Field: "template", Rule: "unknown"})
	}
	found, err := q.LockGroupKeys(ctx, db.LockGroupKeysParams{Project: project, Keys: sortedGroups(groups)})
	if err != nil {
		return 0, err
	}
	for i, g := range groups {
		if _, ok := slices.BinarySearch(found, g); !ok { // found is in byte order
			broken = append(broken, domain.FieldError{Field: fmt.Sprintf("groups[%d]", i), Rule: "unknown"})
		}
	}
	if broken != nil {
		return 0, domain.InvalidConfiguration{Errors: broken}
	}
	return templateID, nil
}

// flowRead is the Flow key of project as q reads it, or ports.ErrNotFound.
func flowRead(ctx context.Context, q *db.Queries, project, key string) (domain.Flow, error) {
	r, err := q.Flow(ctx, db.FlowParams{Project: project, Key: key})
	if err != nil {
		return domain.Flow{}, notFound(err)
	}
	return flowOf(project, r), nil
}

func flowOf(project string, r db.FlowRow) domain.Flow {
	return domain.Flow{Project: project, Key: r.Key, Event: r.Event, Template: r.Template, Groups: sortedGroups(r.Groups),
		CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time}
}

// sortedGroups is groups in byte order, [] for none.
func sortedGroups(groups []string) []string {
	if out := slices.Sorted(slices.Values(groups)); out != nil {
		return out
	}
	return []string{}
}

func (s *Flows) EventFlows(ctx context.Context, project, name string) (_ []domain.TriggeredFlow, err error) {
	defer classify(&err)
	rows, err := db.New(s.pool).EventFlows(ctx, db.EventFlowsParams{Project: project, Event: name})
	out := make([]domain.TriggeredFlow, len(rows))
	for i, r := range rows {
		out[i] = domain.TriggeredFlow{FlowRef: domain.FlowRef{ID: r.ID, Key: r.Key},
			Template: domain.TemplateRef{Key: r.TemplateKey, Version: int(r.TemplateVersion)}, Required: r.Required, Groups: r.Groups}
	}
	return out, err
}

func (s *Flows) FlowExists(ctx context.Context, project string, id int64) (_ bool, err error) {
	defer classify(&err)
	return db.New(s.pool).FlowExists(ctx, db.FlowExistsParams{Project: project, ID: id})
}
