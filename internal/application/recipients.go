package application

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Recipients creates, reads, patches and deletes the Recipients of a Project's
// registry for its manage or admin key.
type Recipients struct{ recipients ports.Recipients }

func NewRecipients(recipients ports.Recipients) *Recipients { return &Recipients{recipients} }

// Get returns the Recipient externalID of project, or ports.ErrNotFound,
// without asking the database about an external_id out of the rule, which it
// may not even store (a NUL, invalid UTF-8).
func (s *Recipients) Get(ctx context.Context, project, externalID string) (domain.RegisteredRecipient, error) {
	if domain.ExternalIDRule(externalID) != "" {
		return domain.RegisteredRecipient{}, ports.ErrNotFound
	}
	return s.recipients.Recipient(ctx, project, externalID)
}

// List returns up to limit Recipients of project after the external_id after,
// by external_id.
func (s *Recipients) List(ctx context.Context, project, after string, limit int) ([]domain.RegisteredRecipient, error) {
	return s.recipients.ListRecipients(ctx, project, after, limit)
}

// Create stores the Recipient externalID in actor's Project, with addresses and
// attributes (nil is {}) and its audit entry. It returns domain.FieldErrors for
// an external_id, Address label or Address value out of the rule, and
// ports.ErrAlreadyExists for an external_id taken in the Project.
// ponytail: attributes sem teto próprio; merges sucessivos podem crescer a linha, teto por Recipient se pesar.
func (s *Recipients) Create(ctx context.Context, actor domain.Key, externalID string, addresses, attributes map[string]any) (domain.RegisteredRecipient, error) {
	var broken domain.FieldErrors
	if rule := domain.ExternalIDRule(externalID); rule != "" {
		broken = append(broken, domain.FieldError{Field: "external_id", Rule: rule})
	}
	broken = append(broken, addressesOutOfRule(addresses, false)...)
	if holdsNUL(attributes) {
		broken = append(broken, domain.FieldError{Field: "attributes", Rule: "nul"})
	}
	if broken != nil {
		return domain.RegisteredRecipient{}, broken
	}
	at := now()
	r := domain.RegisteredRecipient{Project: actor.Project, ExternalID: externalID, Addresses: map[string]string{},
		Attributes: orEmpty(attributes), CreatedAt: at, UpdatedAt: at}
	for label, a := range addresses {
		r.Addresses[label] = a.(string)
	}
	audit := domain.AuditEntry{Project: r.Project, Actor: domain.ActorOf(actor), Action: domain.ActionCreate,
		ResourceType: domain.ResourceRecipient, ResourceID: externalID, After: r, OccurredAt: at}
	if err := s.recipients.CreateRecipient(ctx, r, audit); err != nil {
		return domain.RegisteredRecipient{}, err
	}
	return r, nil
}

// addressesOutOfRule lists, by label, the Address labels and values out of the
// rule; a null value is in it only when nullable, the removal of a PATCH.
func addressesOutOfRule(addresses map[string]any, nullable bool) (broken domain.FieldErrors) {
	for _, label := range slices.Sorted(maps.Keys(addresses)) {
		if !domain.ValidAddressLabel(label) {
			broken = append(broken, domain.FieldError{Field: "addresses." + label, Rule: "pattern"})
		}
		if v := addresses[label]; v != nil || !nullable {
			if rule := domain.AddressRule(v); rule != "" {
				broken = append(broken, domain.FieldError{Field: "addresses." + label, Rule: rule})
			}
		}
	}
	return broken
}

// Patch merges patch into the Recipient externalID of project, with its audit
// entry, made by actor, and returns the result; a result equal to the current
// writes nothing. It returns ports.ErrNotFound, and domain.FieldErrors for an
// Address label or Address value, other than null, out of the rule. The merge
// runs in the store, under the row's lock, so a concurrent write is not lost:
// the store fills the entry's before and after.
func (s *Recipients) Patch(ctx context.Context, actor domain.Key, project, externalID string, patch domain.RecipientPatch) (domain.RegisteredRecipient, error) {
	if domain.ExternalIDRule(externalID) != "" {
		return domain.RegisteredRecipient{}, ports.ErrNotFound
	}
	var broken domain.FieldErrors
	if patch.Addresses != nil {
		broken = addressesOutOfRule(*patch.Addresses, true)
	}
	if patch.Attributes != nil && holdsNUL(*patch.Attributes) {
		broken = append(broken, domain.FieldError{Field: "attributes", Rule: "nul"})
	}
	if broken != nil {
		return domain.RegisteredRecipient{}, broken
	}
	return s.recipients.PatchRecipient(ctx, project, externalID, patch, domain.AuditEntry{Project: project, Actor: domain.ActorOf(actor),
		Action: domain.ActionUpdate, ResourceType: domain.ResourceRecipient, ResourceID: externalID, OccurredAt: now()})
}

// holdsNUL says whether a NUL is in a key or string anywhere in v, decoded
// JSON: jsonb refuses it.
func holdsNUL(v any) bool {
	switch v := v.(type) {
	case string:
		return strings.ContainsRune(v, 0)
	case map[string]any:
		for k, item := range v {
			if strings.ContainsRune(k, 0) || holdsNUL(item) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, holdsNUL)
	}
	return false
}

// Delete removes the Recipient externalID of project, with its audit entry,
// made by actor, or returns ports.ErrNotFound.
func (s *Recipients) Delete(ctx context.Context, actor domain.Key, project, externalID string) error {
	current, err := s.Get(ctx, project, externalID)
	if err != nil {
		return err
	}
	return s.recipients.DeleteRecipient(ctx, project, externalID, domain.AuditEntry{Project: project, Actor: domain.ActorOf(actor),
		Action: domain.ActionDelete, ResourceType: domain.ResourceRecipient, ResourceID: externalID, Before: current, OccurredAt: now()})
}
