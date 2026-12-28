package application

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// InstanceKeys creates, lists and revokes Instance keys; the CLI is its only caller.
type InstanceKeys struct{ keys ports.Keys }

func NewInstanceKeys(keys ports.Keys) *InstanceKeys { return &InstanceKeys{keys} }

// Create stores a new Instance key by its hash and returns the key, the only time it exists in clear.
func (s *InstanceKeys) Create(ctx context.Context) (string, error) {
	key := domain.NewInstanceKey()
	if err := s.keys.CreateInstanceKey(ctx, domain.KeyPrefix(key), domain.HashKey(key)); err != nil {
		return "", err
	}
	return key, nil
}

func (s *InstanceKeys) List(ctx context.Context) ([]domain.Key, error) {
	return s.keys.ListInstanceKeys(ctx)
}

// Revoke returns ports.ErrNotFound when id names no Instance key.
func (s *InstanceKeys) Revoke(ctx context.Context, id string) error {
	return s.keys.RevokeInstanceKey(ctx, id)
}
