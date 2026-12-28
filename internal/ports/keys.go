package ports

import (
	"context"
	"errors"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// ErrNotFound: the resource the call names does not exist.
var ErrNotFound = errors.New("not found")

// ErrAlreadyExists: the natural key of what the call creates is taken.
var ErrAlreadyExists = errors.New("already exists")

// Keys stores Instance keys and Project keys by their SHA-256 hash, never the key itself.
type Keys interface {
	CreateInstanceKey(ctx context.Context, prefix string, hash []byte) error
	// ListInstanceKeys returns active and revoked Instance keys, oldest first.
	ListInstanceKeys(ctx context.Context) ([]domain.Key, error)
	// RevokeInstanceKey keeps the revoked_at of a key already revoked, and
	// returns ErrNotFound when id names no Instance key.
	RevokeInstanceKey(ctx context.Context, id string) error
	// KeyByHash returns the Instance or Project key stored under hash, revoked
	// ones included, or ErrNotFound.
	KeyByHash(ctx context.Context, hash []byte) (domain.Key, error)
	// CreateProjectKey stores key, whose Project exists, under hash with its
	// audit entry, together or neither.
	CreateProjectKey(ctx context.Context, key domain.Key, hash []byte, audit domain.AuditEntry) error
	// ListProjectKeys returns up to limit Project keys of project, revoked ones
	// included, after the position (afterCreatedAt, afterID), by created_at then
	// id; afterID "" starts at the first key.
	ListProjectKeys(ctx context.Context, project string, afterCreatedAt time.Time, afterID string, limit int) ([]domain.Key, error)
	// ProjectKey returns the Project key id of project, revoked or not, or
	// ErrNotFound, also for a malformed id.
	ProjectKey(ctx context.Context, project, id string) (domain.Key, error)
	// RevokeProjectKey stores key.RevokedAt with its audit entry, together or
	// neither; on a key already revoked it stores nothing and returns nil.
	RevokeProjectKey(ctx context.Context, key domain.Key, audit domain.AuditEntry) error
}
