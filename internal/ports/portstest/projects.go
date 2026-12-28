package portstest

import (
	"context"
	"slices"
	"strings"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Projects is an in-memory ports.Projects; not safe for concurrent use. Audit
// holds the entries the creations stored.
type Projects struct {
	Stored []domain.Project
	Audit  []domain.AuditEntry
}

var _ ports.Projects = (*Projects)(nil)

func (p *Projects) CreateProject(_ context.Context, project domain.Project, audit domain.AuditEntry) error {
	if slices.ContainsFunc(p.Stored, func(s domain.Project) bool { return s.Slug == project.Slug }) {
		return ports.ErrAlreadyExists
	}
	p.Stored = append(p.Stored, project)
	p.Audit = append(p.Audit, audit)
	return nil
}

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

func (p *Projects) Project(_ context.Context, slug string) (domain.Project, error) {
	if i := slices.IndexFunc(p.Stored, func(s domain.Project) bool { return s.Slug == slug }); i >= 0 {
		return p.Stored[i], nil
	}
	return domain.Project{}, ports.ErrNotFound
}
