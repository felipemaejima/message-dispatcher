package application

import (
	"context"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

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
	// stamped here, not by the database, because After carries it; timestamptz keeps microseconds
	project := domain.Project{Slug: slug, CreatedAt: time.Now().UTC().Truncate(time.Microsecond)}
	audit := domain.AuditEntry{Project: slug, Actor: domain.ActorOf(actor), Action: "create",
		ResourceType: "project", ResourceID: slug, After: project}
	if err := s.projects.CreateProject(ctx, project, audit); err != nil {
		return domain.Project{}, err
	}
	return project, nil
}
