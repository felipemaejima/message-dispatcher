package application

import (
	"context"
	"fmt"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Flows creates, reads, updates and deletes the Flows of a Project for its
// manage or admin key.
type Flows struct{ flows ports.Flows }

func NewFlows(flows ports.Flows) *Flows { return &Flows{flows} }

// Create stores f, in f.Project, with its audit entry, made by actor, and
// returns it as stored. It returns domain.FieldErrors for what is out of the
// rule, domain.InvalidConfiguration for a Template or Group that is not there,
// and ports.ErrAlreadyExists for a key taken in the Project.
func (s *Flows) Create(ctx context.Context, actor domain.Key, f domain.Flow) (domain.Flow, error) {
	var broken domain.FieldErrors
	if !domain.ValidSlug(f.Key) {
		broken = append(broken, domain.FieldError{Field: "key", Rule: "pattern"})
	}
	if !domain.ValidEventName(f.Event) {
		broken = append(broken, domain.FieldError{Field: "event", Rule: "pattern"})
	}
	if f.Template == "" {
		broken = append(broken, domain.FieldError{Field: "template", Rule: "required"})
	}
	if broken = append(broken, groupsOutOfRule(f.Groups)...); broken != nil {
		return domain.Flow{}, broken
	}
	f.CreatedAt = now()
	f.UpdatedAt = f.CreatedAt
	return s.flows.CreateFlow(ctx, f, domain.AuditEntry{Project: f.Project, Actor: domain.ActorOf(actor), Action: domain.ActionCreate,
		ResourceType: domain.ResourceFlow, ResourceID: f.Key, OccurredAt: f.CreatedAt})
}

// Get returns the Flow key of project, or ports.ErrNotFound, without asking
// the store about a key out of the rule, which cannot exist.
func (s *Flows) Get(ctx context.Context, project, key string) (domain.Flow, error) {
	if !domain.ValidSlug(key) {
		return domain.Flow{}, ports.ErrNotFound
	}
	return s.flows.Flow(ctx, project, key)
}

// groupsOutOfRule lists the keys of groups out of the slug rule or repeated.
func groupsOutOfRule(groups []string) (broken domain.FieldErrors) {
	seen := map[string]bool{}
	for i, g := range groups {
		switch {
		case !domain.ValidSlug(g):
			broken = append(broken, domain.FieldError{Field: fmt.Sprintf("groups[%d]", i), Rule: "pattern"})
		case seen[g]:
			broken = append(broken, domain.FieldError{Field: fmt.Sprintf("groups[%d]", i), Rule: "unique"})
		}
		seen[g] = true
	}
	return broken
}
