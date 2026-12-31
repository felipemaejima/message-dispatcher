package application

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Templates creates, versions, reads and deletes the Templates of a Project for
// its manage or admin key, compiling each content against the Provider of its
// Channel.
type Templates struct {
	templates ports.Templates
	channels  ports.Channels
	notifiers map[string]ports.Notifier // the Provider registry, by Provider name
}

func NewTemplates(templates ports.Templates, channels ports.Channels, notifiers map[string]ports.Notifier) *Templates {
	return &Templates{templates, channels, notifiers}
}

// Create stores t as a new Template of t.Project, made by actor, and returns
// its version. It returns domain.FieldErrors for what is out of shape,
// domain.InvalidConfiguration for content the configuration refuses, and
// ports.ErrAlreadyExists for a key a live Template has.
func (s *Templates) Create(ctx context.Context, actor domain.Key, t domain.Template) (domain.Template, error) {
	var broken domain.FieldErrors
	if !domain.ValidSlug(t.Key) {
		broken = append(broken, domain.FieldError{Field: "key", Rule: "pattern"})
	}
	if err := s.prepare(ctx, &t, broken); err != nil {
		return domain.Template{}, err
	}
	return s.templates.CreateTemplate(ctx, t, s.audit(actor, t, domain.ActionCreate, t.CreatedAt))
}

// Update stores t as the next version of the live Template t.Key, made by
// actor, and returns it, or the current version when t changes nothing. Its
// errors are Create's, ports.ErrNotFound in place of ports.ErrAlreadyExists.
func (s *Templates) Update(ctx context.Context, actor domain.Key, t domain.Template) (domain.Template, error) {
	if !domain.ValidSlug(t.Key) {
		return domain.Template{}, ports.ErrNotFound
	}
	if err := s.prepare(ctx, &t, nil); err != nil {
		return domain.Template{}, err
	}
	return s.templates.UpdateTemplate(ctx, t, s.audit(actor, t, domain.ActionUpdate, t.CreatedAt))
}

// Delete soft deletes the live Template key of project, made by actor. It
// returns ports.ErrNotFound, or domain.InUse with the Flows that cite it.
func (s *Templates) Delete(ctx context.Context, actor domain.Key, project, key string) error {
	if !domain.ValidSlug(key) {
		return ports.ErrNotFound
	}
	return s.templates.DeleteTemplate(ctx, project, key, s.audit(actor, domain.Template{Project: project, Key: key}, domain.ActionDelete, now()))
}

// Get returns the current version of the live Template key of project, or
// ports.ErrNotFound, without asking the database about a key out of the rule.
func (s *Templates) Get(ctx context.Context, project, key string) (domain.Template, error) {
	if !domain.ValidSlug(key) {
		return domain.Template{}, ports.ErrNotFound
	}
	return s.templates.Template(ctx, project, key)
}

// List returns up to limit live Templates of project after the key after, by key.
func (s *Templates) List(ctx context.Context, project, after string, limit int) ([]domain.Template, error) {
	return s.templates.ListTemplates(ctx, project, after, limit)
}

// Versions returns up to limit versions of the live Template key of project
// after the version after, or ports.ErrNotFound.
func (s *Templates) Versions(ctx context.Context, project, key string, after, limit int) ([]domain.Template, error) {
	if !domain.ValidSlug(key) {
		return nil, ports.ErrNotFound
	}
	return s.templates.ListTemplateVersions(ctx, project, key, after, limit)
}

// Version returns the version of key in project, live or deleted, or ports.ErrNotFound.
func (s *Templates) Version(ctx context.Context, project, key string, version int) (domain.Template, error) {
	if !domain.ValidSlug(key) {
		return domain.Template{}, ports.ErrNotFound
	}
	return s.templates.TemplateVersion(ctx, project, key, version)
}

// prepare readies t for the store: it holds t against the shape, after the
// broken fields already found, compiles each content against the current
// Provider of its Channel, and leaves t's Required a list and its CreatedAt now.
func (s *Templates) prepare(ctx context.Context, t *domain.Template, broken domain.FieldErrors) error {
	if len(t.Content) == 0 {
		broken = append(broken, domain.FieldError{Field: "content", Rule: "min"})
	}
	names := slices.Sorted(maps.Keys(t.Content))
	for _, name := range names {
		if !domain.ValidSlug(name) {
			broken = append(broken, domain.FieldError{Field: "content." + name, Rule: "pattern"})
		}
		for _, field := range slices.Sorted(maps.Keys(t.Content[name])) {
			if strings.ContainsRune(t.Content[name][field], 0) { // jsonb does not even store it
				broken = append(broken, domain.FieldError{Field: "content." + name + "." + field, Rule: "control"})
			}
		}
	}
	if broken = append(broken, domain.CheckRequired(t.Required)...); broken != nil {
		return broken
	}
	if t.Required == nil {
		t.Required = []string{}
	}
	t.CreatedAt = now()
	channels, err := s.channels.ChannelsByName(ctx, t.Project, names)
	if err != nil {
		return err
	}
	var refused domain.InvalidConfiguration
	var detail []string
	for _, name := range names {
		provider := "" // no Channel: no Provider
		if i := slices.IndexFunc(channels, func(c domain.Channel) bool { return c.Name == name }); i >= 0 {
			provider = channels[i].Provider
		}
		if s.notifiers[provider] == nil {
			refused.Errors = append(refused.Errors, domain.FieldError{Field: "content." + name, Rule: "unknown"})
			continue
		}
		_, errs := compile(s.notifiers, provider, t.Content[name])
		for _, e := range errs {
			e.Field = "content." + name + "." + e.Field
			refused.Errors = append(refused.Errors, e)
			if e.Message != "" {
				detail = append(detail, e.Field+": "+e.Message)
			}
		}
	}
	if refused.Errors != nil {
		refused.Detail = strings.Join(detail, "\n")
		return refused
	}
	return nil
}

// audit is the entry of a write of t by actor at at; the store sets Before and After.
func (s *Templates) audit(actor domain.Key, t domain.Template, action string, at time.Time) domain.AuditEntry {
	return domain.AuditEntry{Project: t.Project, Actor: domain.ActorOf(actor), Action: action,
		ResourceType: domain.ResourceTemplate, ResourceID: t.Key, OccurredAt: at}
}
