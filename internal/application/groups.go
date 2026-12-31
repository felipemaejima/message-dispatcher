package application

import (
	"context"
	"fmt"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Groups creates, reads and deletes the Groups of a Project and their members
// for its manage or admin key.
type Groups struct{ groups ports.Groups }

func NewGroups(groups ports.Groups) *Groups { return &Groups{groups} }

// Create stores the Group key in actor's Project, with its audit entry. It
// returns domain.FieldErrors for a key out of the rule and
// ports.ErrAlreadyExists for a key taken in the Project.
func (s *Groups) Create(ctx context.Context, actor domain.Key, key string) (domain.Group, error) {
	if !domain.ValidSlug(key) {
		return domain.Group{}, domain.FieldErrors{{Field: "key", Rule: "pattern"}}
	}
	g := domain.Group{Project: actor.Project, Key: key, CreatedAt: now()}
	audit := domain.AuditEntry{Project: g.Project, Actor: domain.ActorOf(actor), Action: domain.ActionCreate,
		ResourceType: domain.ResourceGroup, ResourceID: key, After: g, OccurredAt: g.CreatedAt}
	if err := s.groups.CreateGroup(ctx, g, audit); err != nil {
		return domain.Group{}, err
	}
	return g, nil
}

// Get returns the Group key of project, or ports.ErrNotFound, without asking
// the store about a key out of the rule, which cannot exist.
func (s *Groups) Get(ctx context.Context, project, key string) (domain.Group, error) {
	if !domain.ValidSlug(key) {
		return domain.Group{}, ports.ErrNotFound
	}
	return s.groups.Group(ctx, project, key)
}

// List returns up to limit Groups of project after the key after, by key.
func (s *Groups) List(ctx context.Context, project, after string, limit int) ([]domain.Group, error) {
	return s.groups.ListGroups(ctx, project, after, limit)
}

// Delete removes the Group key of project and its members, with its audit
// entry, made by actor. It returns ports.ErrNotFound, or domain.InUse with
// the Flows that cite it. The store fills the entry's before with the row it
// deleted, which a read before it could leave stale.
// ponytail: cascata síncrona no DELETE; apagar os membros em lotes se um Group de 1M segurar o request.
func (s *Groups) Delete(ctx context.Context, actor domain.Key, project, key string) error {
	if !domain.ValidSlug(key) {
		return ports.ErrNotFound
	}
	return s.groups.DeleteGroup(ctx, project, key, domain.AuditEntry{Project: project, Actor: domain.ActorOf(actor),
		Action: domain.ActionDelete, ResourceType: domain.ResourceGroup, ResourceID: key, OccurredAt: now()})
}

// AddMembers makes the Recipients externalIDs members of the Group key of
// project, all or none, with one audit entry, made by actor, for those that
// joined. RemoveMembers takes them out, likewise. Both return ports.ErrNotFound
// without the Group, checked before the list, then domain.FieldErrors for a
// list out of the rule, and ports.UnknownRecipients when some external_id has
// no Recipient.
func (s *Groups) AddMembers(ctx context.Context, actor domain.Key, project, key string, externalIDs []string) error {
	return s.changeMembers(ctx, actor, project, key, externalIDs, domain.ActionAddMembers, s.groups.AddMembers)
}

func (s *Groups) RemoveMembers(ctx context.Context, actor domain.Key, project, key string, externalIDs []string) error {
	return s.changeMembers(ctx, actor, project, key, externalIDs, domain.ActionRemoveMembers, s.groups.RemoveMembers)
}

func (s *Groups) changeMembers(ctx context.Context, actor domain.Key, project, key string, externalIDs []string, action string,
	write func(context.Context, string, string, []string, domain.AuditEntry) error) error {
	if _, err := s.Get(ctx, project, key); err != nil {
		return err
	}
	if broken := memberListOutOfRule(externalIDs); broken != nil {
		return broken
	}
	return write(ctx, project, key, externalIDs, domain.AuditEntry{Project: project, Actor: domain.ActorOf(actor),
		Action: action, ResourceType: domain.ResourceGroup, ResourceID: key, OccurredAt: now()})
}

// memberListOutOfRule lists what breaks the rule of a members list: 1 to
// domain.MaxMembersPerCall external_ids, each by the rule of an external_id,
// none repeated.
func memberListOutOfRule(externalIDs []string) (broken domain.FieldErrors) {
	switch {
	case len(externalIDs) == 0:
		return domain.FieldErrors{{Field: "external_ids", Rule: "min"}}
	case len(externalIDs) > domain.MaxMembersPerCall:
		return domain.FieldErrors{{Field: "external_ids", Rule: "max"}}
	}
	seen := map[string]bool{}
	for i, id := range externalIDs {
		if rule := domain.ExternalIDInListRule(id, seen); rule != "" {
			broken = append(broken, domain.FieldError{Field: fmt.Sprintf("external_ids[%d]", i), Rule: rule})
		}
	}
	return broken
}

// Members returns up to limit external_ids of the members of the Group key of
// project after after, by external_id, or ports.ErrNotFound without the Group.
func (s *Groups) Members(ctx context.Context, project, key, after string, limit int) ([]string, error) {
	if _, err := s.Get(ctx, project, key); err != nil {
		return nil, err
	}
	return s.groups.ListMembers(ctx, project, key, after, limit)
}
