package portstest

import (
	"context"
	"slices"
	"strings"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Templates is an in-memory ports.Templates; not safe for concurrent use.
// Versions holds every version stored, of live and deleted Templates; Audit the
// entries the writes stored.
type Templates struct {
	Versions []domain.Template
	Audit    []domain.AuditEntry
	Flows    *Flows // the Flows that may cite a Template; nil for none
	live     []liveTemplate
	ids      []int // the Template id of each of Versions
	lastID   int
}

// liveTemplate is a Template not deleted; its id tells its versions from those
// of an earlier Template with the same key.
type liveTemplate struct {
	id           int
	project, key string
	current      int
}

var _ ports.Templates = (*Templates)(nil)

func (s *Templates) CreateTemplate(_ context.Context, t domain.Template, audit domain.AuditEntry) (domain.Template, error) {
	if s.index(t.Project, t.Key) >= 0 {
		return domain.Template{}, ports.ErrAlreadyExists
	}
	t.Version = 1
	for _, v := range s.Versions {
		if v.Project == t.Project && v.Key == t.Key && v.Version >= t.Version {
			t.Version = v.Version + 1
		}
	}
	s.lastID++
	s.live = append(s.live, liveTemplate{s.lastID, t.Project, t.Key, t.Version})
	s.store(s.lastID, t)
	audit.After = domain.TemplateRef{Key: t.Key, Version: t.Version}
	s.Audit = append(s.Audit, audit)
	return t, nil
}

func (s *Templates) Template(ctx context.Context, project, key string) (domain.Template, error) {
	i := s.index(project, key)
	if i < 0 {
		return domain.Template{}, ports.ErrNotFound
	}
	return s.TemplateVersion(ctx, project, key, s.live[i].current)
}

func (s *Templates) ListTemplates(_ context.Context, project, after string, limit int) ([]domain.Template, error) {
	sorted := slices.SortedFunc(slices.Values(s.live), func(a, b liveTemplate) int { return strings.Compare(a.key, b.key) })
	var out []domain.Template
	for _, l := range sorted {
		if l.project == project && l.key > after && len(out) < limit {
			v, _ := s.TemplateVersion(context.Background(), project, l.key, l.current)
			out = append(out, summary(v))
		}
	}
	return out, nil
}

func (s *Templates) UpdateTemplate(ctx context.Context, t domain.Template, audit domain.AuditEntry) (domain.Template, error) {
	current, err := s.Template(ctx, t.Project, t.Key)
	if err != nil || current.SameContent(t) {
		return current, err
	}
	l := &s.live[s.index(t.Project, t.Key)]
	l.current++
	t.Version = l.current
	s.store(l.id, t)
	audit.Before, audit.After = domain.TemplateRef{Key: t.Key, Version: current.Version}, domain.TemplateRef{Key: t.Key, Version: t.Version}
	s.Audit = append(s.Audit, audit)
	return t, nil
}

func (s *Templates) DeleteTemplate(_ context.Context, project, key string, audit domain.AuditEntry) error {
	i := s.index(project, key)
	if i < 0 {
		return ports.ErrNotFound
	}
	if flows := s.Flows.citing(project, func(f domain.Flow) bool { return f.Template == key }); flows != nil {
		return domain.InUse{Flows: flows}
	}
	audit.Before = domain.TemplateRef{Key: key, Version: s.live[i].current}
	s.live = slices.Delete(s.live, i, i+1)
	s.Audit = append(s.Audit, audit)
	return nil
}

func (s *Templates) ListTemplateVersions(_ context.Context, project, key string, after, limit int) ([]domain.Template, error) {
	i := s.index(project, key)
	if i < 0 {
		return nil, ports.ErrNotFound
	}
	var out []domain.Template
	for j, v := range s.Versions {
		if s.ids[j] == s.live[i].id && v.Version > after && len(out) < limit {
			out = append(out, summary(v))
		}
	}
	return out, nil
}

func (s *Templates) TemplateVersion(_ context.Context, project, key string, version int) (domain.Template, error) {
	for _, v := range s.Versions {
		if v.Project == project && v.Key == key && v.Version == version {
			return v, nil
		}
	}
	return domain.Template{}, ports.ErrNotFound
}

func (s *Templates) CurrentVersionsDeclaring(ctx context.Context, project, channel string) ([]domain.Template, error) {
	sorted := slices.SortedFunc(slices.Values(s.live), func(a, b liveTemplate) int { return strings.Compare(a.key, b.key) })
	var out []domain.Template
	for _, l := range sorted {
		if l.project != project {
			continue
		}
		v, _ := s.TemplateVersion(ctx, project, l.key, l.current)
		if _, ok := v.Content[channel]; ok {
			out = append(out, v)
		}
	}
	return out, nil
}

func (s *Templates) store(id int, t domain.Template) {
	s.Versions = append(s.Versions, t)
	s.ids = append(s.ids, id)
}

func (s *Templates) index(project, key string) int {
	return slices.IndexFunc(s.live, func(l liveTemplate) bool { return l.project == project && l.key == key })
}

// summary is v as a listing shows it: no content nor required.
func summary(v domain.Template) domain.Template {
	return domain.Template{Project: v.Project, Key: v.Key, Version: v.Version, CreatedAt: v.CreatedAt}
}
