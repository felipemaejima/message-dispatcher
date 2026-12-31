package application

import (
	"context"
	"maps"
	"slices"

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
// an external_id, Address label, Address value or attributes out of the rule,
// domain.CheckItemLimit's included, and ports.ErrAlreadyExists for an
// external_id taken in the Project. The Recipient returned is the one stored,
// in the store's form of its numbers.
// ponytail: attributes sem teto de tamanho próprio; merges sucessivos podem crescer a linha, teto por Recipient se pesar.
func (s *Recipients) Create(ctx context.Context, actor domain.Key, externalID string, addresses, attributes map[string]any) (domain.RegisteredRecipient, error) {
	var broken domain.FieldErrors
	if rule := domain.ExternalIDRule(externalID); rule != "" {
		broken = append(broken, domain.FieldError{Field: "external_id", Rule: rule})
	}
	broken = append(broken, addressesOutOfRule(addresses, false)...)
	if out := attributesOutOfRule(attributes); out != nil {
		broken = append(broken, out...)
	} else {
		for _, e := range domain.CheckItemLimit(attributes) {
			broken = append(broken, domain.FieldError{Field: "attributes" + e.Field, Rule: e.Rule})
		}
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
	return s.recipients.CreateRecipient(ctx, r, audit)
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

// attributesOutOfRule is the error of attributes out of domain.AttributesRule, or nil.
func attributesOutOfRule(attributes map[string]any) domain.FieldErrors {
	if rule := domain.AttributesRule(attributes); rule != "" {
		return domain.FieldErrors{{Field: "attributes", Rule: rule}}
	}
	return nil
}

// Patch merges patch into the Recipient externalID of project, with its audit
// entry, made by actor, and returns the result; a result equal to the current
// writes nothing. It returns ports.ErrNotFound, and domain.FieldErrors for an
// Address label or Address value, other than null, or attributes out of the
// rule; the current attributes kept it already, so the patch's is what is
// checked, but for domain.CheckItemLimit, which the store's merge checks on the
// result, after the ErrNotFound. The merge runs in the store, under the row's
// lock, so a concurrent write is not lost: the store fills the entry's before
// and after.
func (s *Recipients) Patch(ctx context.Context, actor domain.Key, project, externalID string, patch domain.RecipientPatch) (domain.RegisteredRecipient, error) {
	if domain.ExternalIDRule(externalID) != "" {
		return domain.RegisteredRecipient{}, ports.ErrNotFound
	}
	var broken domain.FieldErrors
	if patch.Addresses != nil {
		broken = addressesOutOfRule(*patch.Addresses, true)
	}
	if patch.Attributes != nil {
		broken = append(broken, attributesOutOfRule(*patch.Attributes)...)
	}
	if broken != nil {
		return domain.RegisteredRecipient{}, broken
	}
	return s.recipients.PatchRecipient(ctx, project, externalID, patch, domain.AuditEntry{Project: project, Actor: domain.ActorOf(actor),
		Action: domain.ActionUpdate, ResourceType: domain.ResourceRecipient, ResourceID: externalID, OccurredAt: now()})
}

// Delete removes the Recipient externalID of project, with its audit entry,
// made by actor, or returns ports.ErrNotFound. The store fills the entry's
// before with the row it deleted, which a read before it could leave stale.
func (s *Recipients) Delete(ctx context.Context, actor domain.Key, project, externalID string) error {
	if domain.ExternalIDRule(externalID) != "" {
		return ports.ErrNotFound
	}
	return s.recipients.DeleteRecipient(ctx, project, externalID, domain.AuditEntry{Project: project, Actor: domain.ActorOf(actor),
		Action: domain.ActionDelete, ResourceType: domain.ResourceRecipient, ResourceID: externalID, OccurredAt: now()})
}
