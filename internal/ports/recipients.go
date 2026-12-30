package ports

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// Recipients stores the Recipients of each Project's registry.
type Recipients interface {
	// CreateRecipient stores recipient and its audit entry together or neither,
	// and returns ErrAlreadyExists when its Project already has the external_id,
	// and domain.FieldErrors when the store cannot hold its attributes.
	CreateRecipient(ctx context.Context, recipient domain.RegisteredRecipient, audit domain.AuditEntry) error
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
	// Recipient as stored, ErrNotFound, or domain.FieldErrors when the store
	// cannot hold the resulting attributes.
	PatchRecipient(ctx context.Context, project, externalID string, patch domain.RecipientPatch, audit domain.AuditEntry) (domain.RegisteredRecipient, error)
	// DeleteRecipient removes the Recipient externalID of project, with its
	// audit entry, together or neither, and returns ErrNotFound when there is none.
	DeleteRecipient(ctx context.Context, project, externalID string, audit domain.AuditEntry) error
}
