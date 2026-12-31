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

// Projects implements ports.Projects.
type Projects struct{ pool *pgxpool.Pool }

var _ ports.Projects = (*Projects)(nil)

func NewProjects(pool *pgxpool.Pool) *Projects { return &Projects{pool} }

func (p *Projects) CreateProject(ctx context.Context, project domain.Project, audit domain.AuditEntry) error {
	return audited(ctx, p.pool, audit, func(q *db.Queries) error {
		return q.CreateProject(ctx, db.CreateProjectParams{Slug: project.Slug, CreatedAt: pgtype.Timestamptz{Time: project.CreatedAt, Valid: true}})
	})
}

func (p *Projects) ListProjects(ctx context.Context, after string, limit int) ([]domain.Project, error) {
	rows, err := db.New(p.pool).ListProjects(ctx, db.ListProjectsParams{After: after, MaxRows: int32(limit)})
	if err != nil {
		return nil, err
	}
	projects := make([]domain.Project, len(rows))
	for i, r := range rows {
		projects[i] = domain.Project{Slug: r.Slug, CreatedAt: r.CreatedAt.Time}
	}
	return projects, nil
}

func (p *Projects) Project(ctx context.Context, slug string) (_ domain.Project, err error) {
	defer classify(&err)
	r, err := db.New(p.pool).ProjectBySlug(ctx, slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Project{}, ports.ErrNotFound
	}
	if err != nil {
		return domain.Project{}, err
	}
	return domain.Project{Slug: r.Slug, CreatedAt: r.CreatedAt.Time}, nil
}
