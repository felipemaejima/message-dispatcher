package application

import (
	"context"
	"errors"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Dispatcher delivers the v1 payload: its channel names both the Notifier and
// the ChannelConfig, and only a channel with both is routable.
type Dispatcher struct {
	notifiers map[string]ports.Notifier
	channels  map[string]domain.ChannelConfig
}

func NewDispatcher(
	notifiers map[string]ports.Notifier,
	channels map[string]domain.ChannelConfig,
) *Dispatcher {

	return &Dispatcher{
		notifiers: notifiers,
		channels:  channels,
	}

}

func (d *Dispatcher) Dispatch(
	ctx context.Context,
	notification domain.Notification,
) error {

	notifier, exists := d.notifiers[notification.Channel]
	channel, configured := d.channels[notification.Channel]

	if !exists || !configured {
		return errors.New(
			"unsupported channel",
		)
	}

	return notifier.Send(ctx, channel, notification.Message)
}
