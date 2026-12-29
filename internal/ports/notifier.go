package ports

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// Notifier is one Provider, one per process. Fields declares what a Channel
// on it configures and what content it carries; ValidateChannel checks the
// semantics after domain.ProviderFields.Check, without the network, and its
// error never echoes a credential; Send delivers one Delivery with the
// Channel's config and returns the Provider's message id. Its error is a
// *domain.ProviderError with the class; any other error counts as transient.
type Notifier interface {
	Fields() domain.ProviderFields
	ValidateChannel(settings, credentials map[string]any) error
	Send(ctx context.Context, channel domain.ChannelConfig, delivery domain.OutboundDelivery) (providerMessageID string, err error)
}
