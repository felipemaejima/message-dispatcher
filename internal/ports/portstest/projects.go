package portstest

import (
	"context"
	"slices"
	"strings"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Projects is an in-memory ports.Projects; not safe for concurrent use.
type Projects struct{ Stored []domain.Project }

var _ ports.Projects = (*Projects)(nil)

func (p *Projects) ListProjects(_ context.Context, after string, limit int) ([]domain.Project, error) {
	sorted := slices.SortedFunc(slices.Values(p.Stored), func(a, b domain.Project) int { return strings.Compare(a.Slug, b.Slug) })
	var out []domain.Project
	for _, pr := range sorted {
		if pr.Slug > after && len(out) < limit {
			out = append(out, pr)
		}
	}
	return out, nil
}
