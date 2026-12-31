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

// List returns up to limit Flows of project after the key after, by key.
func (s *Flows) List(ctx context.Context, project, after string, limit int) ([]domain.Flow, error) {
	return s.flows.ListFlows(ctx, project, after, limit)
}

// Update applies patch to the Flow key of project, with its audit entry, made
// by actor, and returns the result; a patch that changes nothing writes
// nothing. Its errors are Create's, ports.ErrNotFound in place of
// ports.ErrAlreadyExists.
func (s *Flows) Update(ctx context.Context, actor domain.Key, project, key string, patch domain.FlowPatch) (domain.Flow, error) {
	if !domain.ValidSlug(key) {
		return domain.Flow{}, ports.ErrNotFound
	}
	var broken domain.FieldErrors
	if patch.Event != nil && !domain.ValidEventName(*patch.Event) {
		broken = append(broken, domain.FieldError{Field: "event", Rule: "pattern"})
	}
	if patch.Groups != nil {
		broken = append(broken, groupsOutOfRule(*patch.Groups)...)
	}
	if broken != nil {
		return domain.Flow{}, broken
	}
	return s.flows.UpdateFlow(ctx, project, key, patch, domain.AuditEntry{Project: project, Actor: domain.ActorOf(actor),
		Action: domain.ActionUpdate, ResourceType: domain.ResourceFlow, ResourceID: key, OccurredAt: now()})
}

// Delete removes the Flow key of project, with its audit entry, made by
// actor, or returns ports.ErrNotFound.
func (s *Flows) Delete(ctx context.Context, actor domain.Key, project, key string) error {
	if !domain.ValidSlug(key) {
		return ports.ErrNotFound
	}
	return s.flows.DeleteFlow(ctx, project, key, domain.AuditEntry{Project: project, Actor: domain.ActorOf(actor),
		Action: domain.ActionDelete, ResourceType: domain.ResourceFlow, ResourceID: key, OccurredAt: now()})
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
