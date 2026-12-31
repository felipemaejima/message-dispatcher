package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Templates implements ports.Templates.
type Templates struct{ pool *pgxpool.Pool }

var _ ports.Templates = (*Templates)(nil)

func NewTemplates(pool *pgxpool.Pool) *Templates { return &Templates{pool} }

func (s *Templates) CreateTemplate(ctx context.Context, t domain.Template, audit domain.AuditEntry) (domain.Template, error) {
	err := auditedBy(ctx, s.pool, func(q *db.Queries) (domain.AuditEntry, error) {
		id, err := q.CreateTemplate(ctx, db.CreateTemplateParams{Project: t.Project, Key: t.Key, CreatedAt: timestamptz(t.CreatedAt)})
		if err != nil {
			return audit, err
		}
		next, err := q.NextTemplateVersion(ctx, db.NextTemplateVersionParams{Project: t.Project, Key: t.Key})
		if err != nil {
			return audit, err
		}
		t.Version = int(next)
		audit.After = domain.TemplateRef{Key: t.Key, Version: t.Version}
		if err := createVersion(ctx, q, id, t); err != nil {
			return audit, err
		}
		return audit, q.SetTemplateVersion(ctx, db.SetTemplateVersionParams{ID: id, CurrentVersion: next})
	})
	if err != nil {
		return domain.Template{}, err
	}
	return t, nil
}

// createVersion stores t as a version of the Template id.
func createVersion(ctx context.Context, q *db.Queries, id int64, t domain.Template) error {
	content, err := json.Marshal(t.Content)
	if err != nil {
		return err
	}
	return q.CreateTemplateVersion(ctx, db.CreateTemplateVersionParams{Project: t.Project, Key: t.Key, Version: int32(t.Version),
		TemplateID: id, Required: t.Required, Content: content, CreatedAt: timestamptz(t.CreatedAt)})
}

func (s *Templates) Template(ctx context.Context, project, key string) (domain.Template, error) {
	r, err := db.New(s.pool).Template(ctx, db.TemplateParams{Project: project, Key: key})
	if err != nil {
		return domain.Template{}, notFound(err)
	}
	return templateOf(project, r.Key, r.Version, r.Required, r.Content, r.CreatedAt)
}

func (s *Templates) ListTemplates(ctx context.Context, project, after string, limit int) ([]domain.Template, error) {
	rows, err := db.New(s.pool).ListTemplates(ctx, db.ListTemplatesParams{Project: project, After: after, MaxRows: int32(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]domain.Template, len(rows))
	for i, r := range rows {
		out[i] = domain.Template{Project: project, Key: r.Key, Version: int(r.CurrentVersion), CreatedAt: r.CreatedAt.Time}
	}
	return out, nil
}

func (s *Templates) UpdateTemplate(ctx context.Context, t domain.Template, audit domain.AuditEntry) (domain.Template, error) {
	var current domain.Template
	err := auditedBy(ctx, s.pool, func(q *db.Queries) (domain.AuditEntry, error) {
		live, err := q.TemplateForUpdate(ctx, db.TemplateForUpdateParams{Project: t.Project, Key: t.Key})
		if err != nil {
			return audit, notFound(err)
		}
		r, err := q.TemplateVersion(ctx, db.TemplateVersionParams{Project: t.Project, Key: t.Key, Version: live.CurrentVersion})
		if err != nil {
			return audit, err
		}
		if current, err = templateOf(t.Project, r.Key, r.Version, r.Required, r.Content, r.CreatedAt); err != nil {
			return audit, err
		}
		if current.SameContent(t) {
			return audit, errUnchanged
		}
		t.Version = current.Version + 1
		if err := createVersion(ctx, q, live.ID, t); err != nil {
			return audit, err
		}
		audit.Before, audit.After = domain.TemplateRef{Key: t.Key, Version: current.Version}, domain.TemplateRef{Key: t.Key, Version: t.Version}
		return audit, q.SetTemplateVersion(ctx, db.SetTemplateVersionParams{ID: live.ID, CurrentVersion: int32(t.Version)})
	})
	switch {
	case errors.Is(err, errUnchanged):
		return current, nil
	case err != nil:
		return domain.Template{}, err
	}
	return t, nil
}

func (s *Templates) DeleteTemplate(ctx context.Context, project, key string, audit domain.AuditEntry) error {
	return auditedBy(ctx, s.pool, func(q *db.Queries) (domain.AuditEntry, error) {
		r, err := q.TemplateForUpdate(ctx, db.TemplateForUpdateParams{Project: project, Key: key})
		if err != nil {
			return audit, notFound(err)
		}
		// After the lock, so a Flow that held the key share while it waited is seen.
		flows, err := q.FlowsCitingTemplate(ctx, db.FlowsCitingTemplateParams{Project: project, TemplateID: r.ID})
		if err != nil {
			return audit, err
		}
		if len(flows) > 0 {
			return audit, domain.InUse{Flows: flows}
		}
		audit.Before = domain.TemplateRef{Key: key, Version: int(r.CurrentVersion)}
		return audit, q.DeleteTemplate(ctx, r.ID)
	})
}

func (s *Templates) ListTemplateVersions(ctx context.Context, project, key string, after, limit int) ([]domain.Template, error) {
	q := db.New(s.pool)
	live, err := q.Template(ctx, db.TemplateParams{Project: project, Key: key})
	if err != nil {
		return nil, notFound(err)
	}
	rows, err := q.ListTemplateVersions(ctx, db.ListTemplateVersionsParams{TemplateID: live.ID, After: int32(after), MaxRows: int32(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]domain.Template, len(rows))
	for i, r := range rows {
		out[i] = domain.Template{Project: project, Key: r.Key, Version: int(r.Version), CreatedAt: r.CreatedAt.Time}
	}
	return out, nil
}

func (s *Templates) TemplateVersion(ctx context.Context, project, key string, version int) (_ domain.Template, err error) {
	defer classify(&err)
	r, err := db.New(s.pool).TemplateVersion(ctx, db.TemplateVersionParams{Project: project, Key: key, Version: int32(version)})
	if err != nil {
		return domain.Template{}, notFound(err)
	}
	return templateOf(project, r.Key, r.Version, r.Required, r.Content, r.CreatedAt)
}

func (s *Templates) CurrentVersionsDeclaring(ctx context.Context, project, channel string) ([]domain.Template, error) {
	rows, err := db.New(s.pool).CurrentVersionsDeclaring(ctx, db.CurrentVersionsDeclaringParams{Project: project, Channel: channel})
	if err != nil {
		return nil, err
	}
	out := make([]domain.Template, len(rows))
	for i, r := range rows {
		if out[i], err = templateOf(project, r.Key, r.Version, r.Required, r.Content, r.CreatedAt); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// notFound is ports.ErrNotFound for a read that found no row.
func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ports.ErrNotFound
	}
	return err
}

func templateOf(project, key string, version int32, required []string, content []byte, createdAt pgtype.Timestamptz) (domain.Template, error) {
	t := domain.Template{Project: project, Key: key, Version: int(version), Required: required, CreatedAt: createdAt.Time}
	if t.Required == nil {
		t.Required = []string{}
	}
	return t, json.Unmarshal(content, &t.Content)
}
