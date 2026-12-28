package postgres

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres/db"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Projects implements ports.Projects.
type Projects struct{ q *db.Queries }

var _ ports.Projects = (*Projects)(nil)

func NewProjects(pool *pgxpool.Pool) *Projects { return &Projects{db.New(pool)} }

func (p *Projects) ListProjects(ctx context.Context, after string, limit int) ([]domain.Project, error) {
	rows, err := p.q.ListProjects(ctx, db.ListProjectsParams{After: after, MaxRows: int32(limit)})
	if err != nil {
		return nil, err
	}
	projects := make([]domain.Project, len(rows))
	for i, r := range rows {
		projects[i] = domain.Project{Slug: r.Slug, CreatedAt: r.CreatedAt.Time}
	}
	return projects, nil
}
