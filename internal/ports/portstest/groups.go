package portstest

import (
	"context"
	"slices"
	"strings"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Groups is an in-memory ports.Groups; not safe for concurrent use. Audit
// holds the entries the writes stored. A member is registered when Recipients
// has it; deleting a Recipient there leaves its memberships here.
type Groups struct {
	Stored     []domain.Group
	Members    []Member
	Recipients *Recipients
	Flows      *Flows // the Flows that may cite a Group; nil for none
	Audit      []domain.AuditEntry
}

// Member is the Recipient ExternalID as a member of the Group of Project.
type Member struct{ Project, Group, ExternalID string }

var _ ports.Groups = (*Groups)(nil)

func (g *Groups) CreateGroup(_ context.Context, group domain.Group, audit domain.AuditEntry) error {
	if g.index(group.Project, group.Key) >= 0 {
		return ports.ErrAlreadyExists
	}
	g.Stored = append(g.Stored, group)
	g.Audit = append(g.Audit, audit)
	return nil
}

func (g *Groups) Group(_ context.Context, project, key string) (domain.Group, error) {
	if i := g.index(project, key); i >= 0 {
		return g.Stored[i], nil
	}
	return domain.Group{}, ports.ErrNotFound
}

func (g *Groups) ListGroups(_ context.Context, project, after string, limit int) ([]domain.Group, error) {
	sorted := slices.SortedFunc(slices.Values(g.Stored), func(a, b domain.Group) int { return strings.Compare(a.Key, b.Key) })
	var out []domain.Group
	for _, s := range sorted {
		if s.Project == project && s.Key > after && len(out) < limit {
			out = append(out, s)
		}
	}
	return out, nil
}

func (g *Groups) DeleteGroup(_ context.Context, project, key string, audit domain.AuditEntry) error {
	i := g.index(project, key)
	if i < 0 {
		return ports.ErrNotFound
	}
	if flows := g.Flows.citing(project, func(f domain.Flow) bool { return slices.Contains(f.Groups, key) }); flows != nil {
		return domain.InUse{Flows: flows}
	}
	audit.Before = g.Stored[i]
	g.Stored = slices.Delete(g.Stored, i, i+1)
	g.Members = slices.DeleteFunc(g.Members, func(m Member) bool { return m.Project == project && m.Group == key })
	g.Audit = append(g.Audit, audit)
	return nil
}

func (g *Groups) AddMembers(ctx context.Context, project, key string, externalIDs []string, audit domain.AuditEntry) error {
	if err := g.checked(ctx, project, key, externalIDs); err != nil {
		return err
	}
	var joined []string
	for _, id := range externalIDs {
		if m := (Member{project, key, id}); !slices.Contains(g.Members, m) {
			g.Members = append(g.Members, m)
			joined = append(joined, id)
		}
	}
	if joined != nil {
		slices.Sort(joined)
		audit.After = domain.Members{ExternalIDs: joined}
		g.Audit = append(g.Audit, audit)
	}
	return nil
}

func (g *Groups) RemoveMembers(ctx context.Context, project, key string, externalIDs []string, audit domain.AuditEntry) error {
	if err := g.checked(ctx, project, key, externalIDs); err != nil {
		return err
	}
	var left []string
	g.Members = slices.DeleteFunc(g.Members, func(m Member) bool {
		out := m.Project == project && m.Group == key && slices.Contains(externalIDs, m.ExternalID)
		if out {
			left = append(left, m.ExternalID)
		}
		return out
	})
	if left != nil {
		slices.Sort(left)
		audit.Before = domain.Members{ExternalIDs: left}
		g.Audit = append(g.Audit, audit)
	}
	return nil
}

// checked is ErrNotFound without the Group, else UnknownRecipients for the
// externalIDs Recipients does not have, or nil.
func (g *Groups) checked(ctx context.Context, project, key string, externalIDs []string) error {
	if g.index(project, key) < 0 {
		return ports.ErrNotFound
	}
	var missing []string
	for _, id := range externalIDs {
		if g.Recipients == nil {
			missing = append(missing, id)
		} else if _, err := g.Recipients.Recipient(ctx, project, id); err != nil {
			missing = append(missing, id)
		}
	}
	if missing != nil {
		slices.Sort(missing)
		return ports.UnknownRecipients{Missing: missing}
	}
	return nil
}

func (g *Groups) ListMembers(_ context.Context, project, key, after string, limit int) ([]string, error) {
	var ids []string
	for _, m := range g.Members {
		if m.Project == project && m.Group == key && m.ExternalID > after {
			ids = append(ids, m.ExternalID)
		}
	}
	slices.Sort(ids)
	return ids[:min(limit, len(ids))], nil
}

func (g *Groups) Audience(_ context.Context, project string, groups, exclude []string, size int, page func([]string) error) error {
	var ids []string // the snapshot: read whole before the first page
	for _, m := range g.Members {
		if m.Project == project && slices.Contains(groups, m.Group) && !slices.Contains(exclude, m.ExternalID) && !slices.Contains(ids, m.ExternalID) {
			ids = append(ids, m.ExternalID)
		}
	}
	slices.Sort(ids)
	for chunk := range slices.Chunk(ids, size) {
		if err := page(chunk); err != nil {
			return err
		}
	}
	return nil
}

func (g *Groups) index(project, key string) int {
	return slices.IndexFunc(g.Stored, func(s domain.Group) bool { return s.Project == project && s.Key == key })
}
