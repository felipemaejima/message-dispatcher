package application

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Projects lists the Projects for the operator's Instance key.
type Projects struct{ projects ports.Projects }

func NewProjects(projects ports.Projects) *Projects { return &Projects{projects} }

// List returns up to limit Projects after the slug after, by slug.
func (s *Projects) List(ctx context.Context, after string, limit int) ([]domain.Project, error) {
	return s.projects.ListProjects(ctx, after, limit)
}
