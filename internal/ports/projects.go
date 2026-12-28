package ports

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// Projects stores the Projects, which are never renamed nor deleted.
type Projects interface {
	// CreateProject stores project and its audit entry together or neither, and
	// returns ErrAlreadyExists when the slug is taken.
	CreateProject(ctx context.Context, project domain.Project, audit domain.AuditEntry) error
	// ListProjects returns up to limit Projects whose slug sorts after after,
	// by slug in byte order.
	ListProjects(ctx context.Context, after string, limit int) ([]domain.Project, error)
	// Project returns the Project slug, or ErrNotFound.
	Project(ctx context.Context, slug string) (domain.Project, error)
}
