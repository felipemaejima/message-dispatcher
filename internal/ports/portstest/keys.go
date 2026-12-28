// Package portstest holds the in-memory fakes of the persistence ports for unit tests.
package portstest

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Key is a stored key: what is listed plus the hash.
type Key struct {
	domain.Key
	Hash []byte
}

// Keys is an in-memory ports.Keys; not safe for concurrent use.
type Keys struct{ Stored []Key }

var _ ports.Keys = (*Keys)(nil)

func (k *Keys) CreateInstanceKey(_ context.Context, prefix string, hash []byte) error {
	id := fmt.Sprintf("00000000-0000-0000-0000-%012d", len(k.Stored)+1)
	k.Stored = append(k.Stored, Key{domain.Key{ID: id, Prefix: prefix, CreatedAt: time.Now()}, hash})
	return nil
}

func (k *Keys) ListInstanceKeys(context.Context) ([]domain.Key, error) {
	keys := make([]domain.Key, len(k.Stored))
	for i, s := range k.Stored {
		keys[i] = s.Key
	}
	return keys, nil
}

func (k *Keys) RevokeInstanceKey(_ context.Context, id string) error {
	for i := range k.Stored {
		if k.Stored[i].ID == id {
			if k.Stored[i].RevokedAt == nil {
				now := time.Now()
				k.Stored[i].RevokedAt = &now
			}
			return nil
		}
	}
	return ports.ErrNotFound
}

func (k *Keys) KeyByHash(_ context.Context, hash []byte) (domain.Key, error) {
	for _, s := range k.Stored {
		if bytes.Equal(s.Hash, hash) {
			return s.Key, nil
		}
	}
	return domain.Key{}, ports.ErrNotFound
}
