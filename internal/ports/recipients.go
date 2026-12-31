package ports

import (
	"context"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// Recipients stores the Recipients of each Project's registry.
type Recipients interface {
	// CreateRecipient stores recipient and its audit entry together or neither,
	// and returns it as stored, ErrAlreadyExists when its Project already has
	// the external_id, or domain.FieldErrors when the store cannot hold its
	// attributes.
	CreateRecipient(ctx context.Context, recipient domain.RegisteredRecipient, audit domain.AuditEntry) (domain.RegisteredRecipient, error)
	// Recipient returns the Recipient externalID of project, or ErrNotFound.
	Recipient(ctx context.Context, project, externalID string) (domain.RegisteredRecipient, error)
	// ListRecipients returns up to limit Recipients of project whose external_id
	// sorts after after, by external_id in byte order.
	ListRecipients(ctx context.Context, project, after string, limit int) ([]domain.RegisteredRecipient, error)
	// PatchRecipient merges patch into the Recipient externalID of project under
	// its row lock, by domain.RegisteredRecipient.Patched at audit.OccurredAt, and
	// stores the result with audit, whose Before and After it fills with the
	// locked Recipient and the result, together or neither. A result equal to the
	// current, as the store compares it, writes nothing. It returns the
	// Recipient as stored, ErrNotFound, or domain.FieldErrors when the result
	// breaks domain.CheckItemLimit (Patched refuses it) or the store cannot
	// hold the resulting attributes.
	PatchRecipient(ctx context.Context, project, externalID string, patch domain.RecipientPatch, audit domain.AuditEntry) (domain.RegisteredRecipient, error)
	// DeleteRecipient removes the Recipient externalID of project, with audit,
	// whose Before it fills with the Recipient deleted, together or neither, and
	// returns ErrNotFound when there is none.
	DeleteRecipient(ctx context.Context, project, externalID string, audit domain.AuditEntry) error
	// SaveRecipients is the save of a Publication, in one transaction without
	// audit: it creates empty the Recipients of project, by external_id, that are
	// missing, and merges each patch into its Recipient under the rows' locks, by
	// domain.RegisteredRecipient.Patched at at. A result equal to the current, as
	// the store compares it, writes nothing. It returns
	// domain.RecipientRefused for the first Recipient, by external_id, whose
	// result Patched refuses, domain.FieldErrors when the store cannot hold an
	// attributes, and another error, to be retried, when a Recipient is deleted
	// in the middle; any way it writes nothing.
	SaveRecipients(ctx context.Context, project string, patches map[string]domain.RecipientPatch, at time.Time) error
	// RegisteredRecipients returns the Addresses and attributes of each
	// Recipient of project among externalIDs, by external_id, in one query: one
	// not registered has no key. The attributes' numbers stay json.Number.
	RegisteredRecipients(ctx context.Context, project string, externalIDs []string) (map[string]domain.RegisteredRecipient, error)
}
