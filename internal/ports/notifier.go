package ports

import (
	"context"
	"net/http"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// Notifier is one Provider, one per process. Fields declares what a Channel
// on it configures and what content it carries; ValidateChannel checks the
// semantics after domain.ProviderFields.Check, without the network, and its
// error never echoes a credential; Send delivers one Delivery with the
// Channel's config and returns the Provider's message id. Its error is a
// *domain.ProviderError with the class; any other error counts as transient.
// ParseReports checks the signature of a webhook request with the Channel's
// secret and translates its body, without I/O: domain.ErrNoReports when the
// Channel takes no reports, domain.ErrInvalidSignature, another error for a
// signed body it does not understand, else the reports it understands, the
// events out of domain.ReportType left out
// (docs/specs/delivery-reports.md#o-port-notifier-parsereports).
type Notifier interface {
	Fields() domain.ProviderFields
	ValidateChannel(settings, credentials map[string]any) error
	Send(ctx context.Context, channel domain.ChannelConfig, delivery domain.OutboundDelivery) (providerMessageID string, err error)
	ParseReports(channel domain.ChannelConfig, header http.Header, body []byte) ([]domain.DeliveryReport, error)
}
