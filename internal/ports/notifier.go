package ports

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// Notifier is one Provider, one per process. Fields declares what a Channel
// on it configures and what content it carries; ValidateChannel checks the
// semantics after domain.ProviderFields.Check, without the network, and its
// error never echoes a credential; Send delivers with the Channel's config.
type Notifier interface {
	Fields() domain.ProviderFields
	ValidateChannel(settings, credentials map[string]any) error
	Send(ctx context.Context, channel domain.ChannelConfig, message domain.Message) error
}
