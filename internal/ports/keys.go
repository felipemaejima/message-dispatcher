package ports

import (
	"context"
	"errors"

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
}
