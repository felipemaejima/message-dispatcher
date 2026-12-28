package application

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Channels creates and reads the Channels of a Project for its manage or admin key.
type Channels struct {
	channels  ports.Channels
	notifiers map[string]ports.Notifier // the Provider registry, by Provider name
}

func NewChannels(channels ports.Channels, notifiers map[string]ports.Notifier) *Channels {
	return &Channels{channels, notifiers}
}

// Get returns the Channel name of project, or ports.ErrNotFound, without asking
// the database about a name out of the rule, which it may not even store (a NUL).
func (s *Channels) Get(ctx context.Context, project, name string) (domain.Channel, error) {
	if !domain.ValidChannelName(name) {
		return domain.Channel{}, ports.ErrNotFound
	}
	return s.channels.Channel(ctx, project, name)
}

// List returns up to limit Channels of project after the name after, by name.
func (s *Channels) List(ctx context.Context, project, after string, limit int) ([]domain.Channel, error) {
	return s.channels.ListChannels(ctx, project, after, limit)
}

// Create stores channel, in channel.Project, with its audit entry, made by actor.
// It returns domain.FieldErrors for name, address_label or rate_limit out of the
// rule, domain.InvalidConfiguration for what its Provider refuses, and
// ports.ErrAlreadyExists for a name taken in the Project.
func (s *Channels) Create(ctx context.Context, actor domain.Key, channel domain.Channel) (domain.Channel, error) {
	var broken domain.FieldErrors
	if !domain.ValidChannelName(channel.Name) {
		broken = append(broken, domain.FieldError{Field: "name", Rule: "pattern"})
	}
	if !domain.ValidAddressLabel(channel.AddressLabel) {
		broken = append(broken, domain.FieldError{Field: "address_label", Rule: "pattern"})
	}
	if channel.RateLimit != nil && !(*channel.RateLimit > 0) {
		broken = append(broken, domain.FieldError{Field: "rate_limit", Rule: "gt"})
	}
	if broken != nil {
		return domain.Channel{}, broken
	}
	if channel.Settings == nil { // omitted is {}
		channel.Settings = map[string]any{}
	}
	if channel.Credentials == nil {
		channel.Credentials = map[string]any{}
	}
	if err := s.validate(channel); err != nil {
		return domain.Channel{}, err
	}
	at := now()
	channel.CredentialsUpdatedAt, channel.CreatedAt, channel.UpdatedAt = at, at, at
	audit := domain.AuditEntry{Project: channel.Project, Actor: domain.ActorOf(actor), Action: domain.ActionCreate,
		ResourceType: domain.ResourceChannel, ResourceID: channel.Name, After: channel, OccurredAt: at}
	if err := s.channels.CreateChannel(ctx, channel, audit); err != nil {
		return domain.Channel{}, err
	}
	return channel, nil
}

// validate holds the settings and credentials against the Provider: its
// registry, its declaration, then its own validation.
func (s *Channels) validate(channel domain.Channel) error {
	notifier, ok := s.notifiers[channel.Provider]
	if !ok {
		return domain.InvalidConfiguration{Errors: domain.FieldErrors{{Field: "provider", Rule: "unknown"}}}
	}
	if errs := notifier.Fields().Check(channel.Settings, channel.Credentials); errs != nil {
		return domain.InvalidConfiguration{Errors: errs}
	}
	if err := notifier.ValidateChannel(channel.Settings, channel.Credentials); err != nil {
		return domain.InvalidConfiguration{Detail: err.Error()}
	}
	return nil
}
