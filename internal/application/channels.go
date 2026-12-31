package application

import (
	"context"
	"errors"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Channels creates, reads, updates and deletes the Channels of a Project for its
// manage or admin key.
type Channels struct {
	channels  ports.Channels
	templates ports.Templates
	notifiers map[string]ports.Notifier // the Provider registry, by Provider name
}

func NewChannels(channels ports.Channels, templates ports.Templates, notifiers map[string]ports.Notifier) *Channels {
	return &Channels{channels, templates, notifiers}
}

// Get returns the Channel name of project, or ports.ErrNotFound, without asking
// the database about a name out of the rule, which it may not even store (a NUL).
func (s *Channels) Get(ctx context.Context, project, name string) (domain.Channel, error) {
	if !domain.ValidSlug(name) {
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
	if !domain.ValidSlug(channel.Name) {
		broken = append(broken, domain.FieldError{Field: "name", Rule: "pattern"})
	}
	if broken = append(broken, outOfRule(&channel.AddressLabel, channel.RateLimit)...); broken != nil {
		return domain.Channel{}, broken
	}
	channel.Settings, channel.Credentials = orEmpty(channel.Settings), orEmpty(channel.Credentials)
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
// registry, whether the credentials are readable, its declaration, then its own
// validation.
func (s *Channels) validate(channel domain.Channel) error {
	notifier, ok := s.notifiers[channel.Provider]
	if !ok {
		return domain.InvalidConfiguration{Errors: domain.FieldErrors{{Field: "provider", Rule: "unknown"}}}
	}
	if channel.Unreadable {
		return domain.InvalidConfiguration{Errors: domain.FieldErrors{{Field: "credentials", Rule: "unreadable"}}}
	}
	if errs := notifier.Fields().Check(channel.Settings, channel.Credentials); errs != nil {
		return domain.InvalidConfiguration{Errors: errs}
	}
	if err := notifier.ValidateChannel(channel.Settings, channel.Credentials); err != nil {
		return domain.InvalidConfiguration{Detail: err.Error()}
	}
	return nil
}

// outOfRule lists address_label, unless label is nil, and rate_limit out of the
// rule, in that order.
func outOfRule(label *string, rateLimit *float64) (broken domain.FieldErrors) {
	if label != nil && !domain.ValidAddressLabel(*label) {
		broken = append(broken, domain.FieldError{Field: "address_label", Rule: "pattern"})
	}
	if rateLimit != nil && !(*rateLimit > 0) {
		broken = append(broken, domain.FieldError{Field: "rate_limit", Rule: "gt"})
	}
	return broken
}

// ChannelPatch is a PATCH of a Channel: a nil field keeps the current value. A
// field sent as null points to the zero value: Settings or Credentials to a nil
// map, which is {}. RateLimit counts only with RateLimitSent, and nil is
// unlimited, null included.
type ChannelPatch struct {
	Provider, AddressLabel *string
	Settings, Credentials  *map[string]any
	RateLimit              *float64
	RateLimitSent          bool
}

// Update applies patch to the Channel name of project, with its audit entry,
// made by actor, and returns the result. A patch without fields writes nothing.
// A provider equal to the stored one is no swap, so a form resent whole needs no
// credentials. It returns ports.ErrNotFound, domain.FieldErrors for
// address_label or rate_limit out of the rule or, after the read, a provider
// swap without settings and credentials, and domain.InvalidConfiguration when
// patch swaps provider or touches settings or credentials and the Provider
// refuses the result or the current credentials, needed and not sent, are
// unreadable. Last, a provider swap returns domain.InUse with the Templates
// whose current version does not compile against the new Provider. When
// another write lands between its read and its write, it starts over from the
// fresh Channel, until it writes or ctx ends.
func (s *Channels) Update(ctx context.Context, actor domain.Key, project, name string, patch ChannelPatch) (domain.Channel, error) {
	if !domain.ValidSlug(name) {
		return domain.Channel{}, ports.ErrNotFound
	}
	if broken := outOfRule(patch.AddressLabel, patch.RateLimit); broken != nil {
		return domain.Channel{}, broken
	}
	// ponytail: retry sem backoff nem teto além do ctx, O(N²) sob N PATCHes no mesmo
	// Channel, e apagar e recriar no mesmo µs passa pela guarda; backoff se houver contenção.
	for {
		channel, err := s.updateOnce(ctx, actor, project, name, patch)
		if !errors.Is(err, ports.ErrChanged) {
			return channel, err
		}
		if err := ctx.Err(); err != nil {
			return domain.Channel{}, err
		}
	}
}

// updateOnce is one read, merge, validation and write of Update; ports.ErrChanged
// means another write won in between.
func (s *Channels) updateOnce(ctx context.Context, actor domain.Key, project, name string, patch ChannelPatch) (domain.Channel, error) {
	current, err := s.channels.Channel(ctx, project, name)
	if err != nil || patch == (ChannelPatch{}) {
		return current, err
	}
	swap := patch.Provider != nil && *patch.Provider != current.Provider
	var broken domain.FieldErrors
	if swap && patch.Settings == nil {
		broken = append(broken, domain.FieldError{Field: "settings", Rule: "required"})
	}
	if swap && patch.Credentials == nil {
		broken = append(broken, domain.FieldError{Field: "credentials", Rule: "required"})
	}
	if broken != nil {
		return domain.Channel{}, broken
	}
	// Past the one read even on a clock behind it, so no write repeats the
	// updated_at another write is conditioned on.
	at := now()
	if !at.After(current.UpdatedAt) {
		at = current.UpdatedAt.Add(time.Microsecond)
	}
	channel := current
	if swap {
		channel.Provider = *patch.Provider
	}
	if patch.AddressLabel != nil {
		channel.AddressLabel = *patch.AddressLabel
	}
	if patch.RateLimitSent {
		channel.RateLimit = patch.RateLimit
	}
	if patch.Settings != nil {
		channel.Settings = orEmpty(*patch.Settings)
	}
	if patch.Credentials != nil {
		channel.Credentials, channel.Unreadable, channel.CredentialsUpdatedAt = orEmpty(*patch.Credentials), false, at
	}
	if swap || patch.Settings != nil || patch.Credentials != nil {
		if err := s.validate(channel); err != nil {
			return domain.Channel{}, err
		}
	}
	if swap {
		if err := s.inUse(ctx, project, name, func(t domain.Template) bool {
			_, errs := compile(s.notifiers, channel.Provider, t.Content[name])
			return errs != nil
		}); err != nil {
			return domain.Channel{}, err
		}
	}
	channel.UpdatedAt = at
	audit := domain.AuditEntry{Project: project, Actor: domain.ActorOf(actor), Action: domain.ActionUpdate,
		ResourceType: domain.ResourceChannel, ResourceID: name, Before: current, After: channel, OccurredAt: at}
	if err := s.channels.UpdateChannel(ctx, channel, current.UpdatedAt, patch.Credentials != nil, audit); err != nil {
		return domain.Channel{}, err
	}
	return channel, nil
}

// Delete removes the Channel name of project, with its audit entry, made by
// actor. It returns ports.ErrNotFound, or domain.InUse with the Templates whose
// current version declares it. The store fills the entry's before with the
// row it deleted, which a read before it could leave stale.
func (s *Channels) Delete(ctx context.Context, actor domain.Key, project, name string) error {
	if _, err := s.Get(ctx, project, name); err != nil { // the 404 before the 409
		return err
	}
	if err := s.inUse(ctx, project, name, func(domain.Template) bool { return true }); err != nil {
		return err
	}
	return s.channels.DeleteChannel(ctx, project, name, domain.AuditEntry{Project: project, Actor: domain.ActorOf(actor),
		Action: domain.ActionDelete, ResourceType: domain.ResourceChannel, ResourceID: name, OccurredAt: now()})
}

// inUse is domain.InUse with the keys of the live Templates of project whose
// current version declares the Channel name and refuses, or nil if none does.
// ponytail: sem trava entre Template e Channel; FOR UPDATE no Channel e FOR KEY SHARE na escrita do Template se a corrida aparecer.
func (s *Channels) inUse(ctx context.Context, project, name string, refuses func(domain.Template) bool) error {
	declaring, err := s.templates.CurrentVersionsDeclaring(ctx, project, name)
	if err != nil {
		return err
	}
	var keys []string
	for _, t := range declaring {
		if refuses(t) {
			keys = append(keys, t.Key)
		}
	}
	if keys != nil {
		return domain.InUse{Templates: keys}
	}
	return nil
}

// orEmpty is m, or {} for nil: an omitted or null object is empty.
func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}
