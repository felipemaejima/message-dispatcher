package application

import (
	"context"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// ProjectKeys issues, lists and revokes the Project keys for the operator's Instance key.
type ProjectKeys struct {
	keys     ports.Keys
	projects ports.Projects
}

func NewProjectKeys(keys ports.Keys, projects ports.Projects) *ProjectKeys {
	return &ProjectKeys{keys, projects}
}

// Create issues a Project key of scope in project, with its audit entry, made by
// actor, and returns it with the key, the only time it exists in clear. It
// returns domain.FieldErrors for an unknown scope and ports.ErrNotFound for an
// unknown Project.
func (s *ProjectKeys) Create(ctx context.Context, actor domain.Key, project string, scope domain.Scope) (domain.Key, string, error) {
	if !domain.ValidScope(scope) {
		return domain.Key{}, "", domain.FieldErrors{{Field: "scope", Rule: "oneof"}}
	}
	if err := s.exists(ctx, project); err != nil {
		return domain.Key{}, "", err
	}
	secret := domain.NewProjectKey()
	// id and created_at stamped here, not by the database, because After carries them
	key := domain.Key{ID: domain.NewUUID(), Project: project, Scope: scope, Prefix: domain.KeyPrefix(secret),
		CreatedAt: time.Now().UTC().Truncate(time.Microsecond)}
	audit := domain.AuditEntry{Project: project, Actor: domain.ActorOf(actor), Action: "create",
		ResourceType: "project_key", ResourceID: key.ID, After: key}
	if err := s.keys.CreateProjectKey(ctx, key, domain.HashKey(secret), audit); err != nil {
		return domain.Key{}, "", err
	}
	return key, secret, nil
}

// List returns up to limit keys of project after the position (afterCreatedAt,
// afterID), by created_at then id, or ports.ErrNotFound for an unknown Project.
func (s *ProjectKeys) List(ctx context.Context, project string, afterCreatedAt time.Time, afterID string, limit int) ([]domain.Key, error) {
	if err := s.exists(ctx, project); err != nil {
		return nil, err
	}
	return s.keys.ListProjectKeys(ctx, project, afterCreatedAt, afterID, limit)
}

// Revoke revokes the Project key id of project, with its audit entry, made by
// actor. A key already revoked keeps its revoked_at and gets no second entry. It
// returns ports.ErrNotFound when id names no key of project.
func (s *ProjectKeys) Revoke(ctx context.Context, actor domain.Key, project, id string) error {
	if !domain.ValidProjectSlug(project) {
		return ports.ErrNotFound
	}
	key, err := s.keys.ProjectKey(ctx, project, id)
	if err != nil || key.RevokedAt != nil {
		return err
	}
	revoked := key
	at := time.Now().UTC().Truncate(time.Microsecond) // stamped here because After carries it
	revoked.RevokedAt = &at
	return s.keys.RevokeProjectKey(ctx, revoked, domain.AuditEntry{Project: project, Actor: domain.ActorOf(actor),
		Action: "revoke", ResourceType: "project_key", ResourceID: key.ID, Before: key, After: revoked})
}

// exists returns ports.ErrNotFound for an unknown Project, without asking the
// database about a slug out of the rule, which it may not even store (a NUL).
func (s *ProjectKeys) exists(ctx context.Context, project string) error {
	if !domain.ValidProjectSlug(project) {
		return ports.ErrNotFound
	}
	_, err := s.projects.Project(ctx, project)
	return err
}
