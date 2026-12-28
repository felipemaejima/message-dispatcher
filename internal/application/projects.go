package application

import (
	"context"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// now is the API clock as the database stores it (timestamptz keeps
// microseconds). Writes stamp their times here, not in the database, because
// the audit entry's After carries them before the write.
func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

// Projects creates and lists the Projects for the operator's Instance key.
type Projects struct{ projects ports.Projects }

func NewProjects(projects ports.Projects) *Projects { return &Projects{projects} }

// List returns up to limit Projects after the slug after, by slug.
func (s *Projects) List(ctx context.Context, after string, limit int) ([]domain.Project, error) {
	return s.projects.ListProjects(ctx, after, limit)
}

// Create stores the Project slug with its audit entry, made by actor. It returns
// domain.FieldErrors for a slug out of the rule and ports.ErrAlreadyExists for a
// slug taken.
func (s *Projects) Create(ctx context.Context, actor domain.Key, slug string) (domain.Project, error) {
	if !domain.ValidProjectSlug(slug) {
		return domain.Project{}, domain.FieldErrors{{Field: "slug", Rule: "pattern"}}
	}
	project := domain.Project{Slug: slug, CreatedAt: now()}
	audit := domain.AuditEntry{Project: slug, Actor: domain.ActorOf(actor), Action: domain.ActionCreate,
		ResourceType: domain.ResourceProject, ResourceID: slug, After: project, OccurredAt: project.CreatedAt}
	if err := s.projects.CreateProject(ctx, project, audit); err != nil {
		return domain.Project{}, err
	}
	return project, nil
}
