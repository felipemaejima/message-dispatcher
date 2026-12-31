package portstest

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Flows is an in-memory ports.Flows; not safe for concurrent use. A Flow's
// Template is live when Templates has it, its Groups exist when Groups has
// them; without either, none is. Audit holds the entries the writes stored.
type Flows struct {
	Stored    []domain.Flow
	Templates *Templates
	Groups    *Groups
	Audit     []domain.AuditEntry
	ids       []int64 // the internal id of each of Stored: a Flow created again gets a new one
	lastID    int64
}

var _ ports.Flows = (*Flows)(nil)

func (s *Flows) CreateFlow(ctx context.Context, f domain.Flow, audit domain.AuditEntry) (domain.Flow, error) {
	if err := s.refused(ctx, f.Project, f.Template, f.Groups); err != nil {
		return domain.Flow{}, err
	}
	if s.index(f.Project, f.Key) >= 0 {
		return domain.Flow{}, ports.ErrAlreadyExists
	}
	f.Groups = slices.Sorted(slices.Values(f.Groups))
	if f.Groups == nil {
		f.Groups = []string{}
	}
	s.Stored = append(s.Stored, f)
	s.lastID++
	s.ids = append(s.ids, s.lastID)
	audit.After = f
	s.Audit = append(s.Audit, audit)
	return f, nil
}

func (s *Flows) Flow(_ context.Context, project, key string) (domain.Flow, error) {
	if i := s.index(project, key); i >= 0 {
		return s.Stored[i], nil
	}
	return domain.Flow{}, ports.ErrNotFound
}

func (s *Flows) ListFlows(_ context.Context, project, after string, limit int) ([]domain.Flow, error) {
	sorted := slices.SortedFunc(slices.Values(s.Stored), func(a, b domain.Flow) int { return strings.Compare(a.Key, b.Key) })
	var out []domain.Flow
	for _, f := range sorted {
		if f.Project == project && f.Key > after && len(out) < limit {
			out = append(out, f)
		}
	}
	return out, nil
}

func (s *Flows) UpdateFlow(ctx context.Context, project, key string, patch domain.FlowPatch, audit domain.AuditEntry) (domain.Flow, error) {
	i := s.index(project, key)
	if i < 0 {
		return domain.Flow{}, ports.ErrNotFound
	}
	current := s.Stored[i]
	next, changed := current.Patched(patch, audit.OccurredAt)
	if !changed {
		return current, nil
	}
	groups := next.Groups
	if patch.Groups != nil {
		groups = *patch.Groups
	}
	if err := s.refused(ctx, project, next.Template, groups); err != nil {
		return domain.Flow{}, err
	}
	s.Stored[i] = next
	audit.Before, audit.After = current, next
	s.Audit = append(s.Audit, audit)
	return next, nil
}

func (s *Flows) DeleteFlow(_ context.Context, project, key string, audit domain.AuditEntry) error {
	i := s.index(project, key)
	if i < 0 {
		return ports.ErrNotFound
	}
	audit.Before = s.Stored[i]
	s.Stored = slices.Delete(s.Stored, i, i+1)
	s.ids = slices.Delete(s.ids, i, i+1)
	s.Audit = append(s.Audit, audit)
	return nil
}

func (s *Flows) EventFlows(ctx context.Context, project, name string) ([]domain.TriggeredFlow, error) {
	var out []domain.TriggeredFlow
	for i, f := range s.Stored {
		if f.Project != project || f.Event != name {
			continue
		}
		t, err := s.Templates.Template(ctx, project, f.Template)
		if err != nil {
			return nil, err
		}
		out = append(out, domain.TriggeredFlow{FlowRef: domain.FlowRef{ID: s.ids[i], Key: f.Key},
			Template: domain.TemplateRef{Key: t.Key, Version: t.Version}, Required: t.Required, Groups: f.Groups})
	}
	slices.SortFunc(out, func(a, b domain.TriggeredFlow) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

func (s *Flows) FlowExists(_ context.Context, project string, id int64) (bool, error) {
	i := slices.Index(s.ids, id)
	return i >= 0 && s.Stored[i].Project == project, nil
}

// citing returns the keys of the Flows of project that cites says cite the
// resource, in byte order, or nil.
func (s *Flows) citing(project string, cites func(domain.Flow) bool) []string {
	if s == nil {
		return nil
	}
	var keys []string
	for _, f := range s.Stored {
		if f.Project == project && cites(f) {
			keys = append(keys, f.Key)
		}
	}
	slices.Sort(keys)
	return keys
}

// refused is domain.InvalidConfiguration when template is no live Template of
// project or some of groups is no Group of it, else nil.
func (s *Flows) refused(ctx context.Context, project, template string, groups []string) error {
	var broken domain.FieldErrors
	if s.Templates == nil {
		broken = append(broken, domain.FieldError{Field: "template", Rule: "unknown"})
	} else if _, err := s.Templates.Template(ctx, project, template); err != nil {
		broken = append(broken, domain.FieldError{Field: "template", Rule: "unknown"})
	}
	for i, g := range groups {
		if s.Groups == nil || s.Groups.index(project, g) < 0 {
			broken = append(broken, domain.FieldError{Field: fmt.Sprintf("groups[%d]", i), Rule: "unknown"})
		}
	}
	if broken != nil {
		return domain.InvalidConfiguration{Errors: broken}
	}
	return nil
}

func (s *Flows) index(project, key string) int {
	return slices.IndexFunc(s.Stored, func(f domain.Flow) bool { return f.Project == project && f.Key == key })
}
