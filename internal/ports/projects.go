package ports

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// Projects stores the Projects, which are never renamed nor deleted.
type Projects interface {
	// ListProjects returns up to limit Projects whose slug sorts after after,
	// by slug in byte order.
	ListProjects(ctx context.Context, after string, limit int) ([]domain.Project, error)
}
