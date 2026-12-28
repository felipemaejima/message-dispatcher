// Package portstest holds the in-memory fakes of the persistence ports for unit tests.
package portstest

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Key is a stored key: what is listed plus the hash.
type Key struct {
	domain.Key
	Hash []byte
}

// Keys is an in-memory ports.Keys; not safe for concurrent use. Audit holds the
// entries the Project key writes stored.
type Keys struct {
	Stored []Key
	Audit  []domain.AuditEntry
}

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

func (k *Keys) CreateProjectKey(_ context.Context, key domain.Key, hash []byte, audit domain.AuditEntry) error {
	k.Stored = append(k.Stored, Key{key, hash})
	k.Audit = append(k.Audit, audit)
	return nil
}

func (k *Keys) ProjectKey(_ context.Context, project, id string) (domain.Key, error) {
	for _, s := range k.Stored {
		if s.ID == id && s.Project == project && !s.IsInstanceKey() {
			return s.Key, nil
		}
	}
	return domain.Key{}, ports.ErrNotFound
}

func (k *Keys) RevokeProjectKey(_ context.Context, key domain.Key, audit domain.AuditEntry) error {
	for i := range k.Stored {
		if k.Stored[i].ID == key.ID && k.Stored[i].RevokedAt == nil {
			k.Stored[i].RevokedAt = key.RevokedAt
			k.Audit = append(k.Audit, audit)
		}
	}
	return nil
}

func (k *Keys) ListProjectKeys(_ context.Context, project string, afterCreatedAt time.Time, afterID string, limit int) ([]domain.Key, error) {
	var keys []domain.Key
	for _, s := range k.Stored {
		if s.Project == project && !s.IsInstanceKey() {
			keys = append(keys, s.Key)
		}
	}
	slices.SortFunc(keys, func(a, b domain.Key) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	var out []domain.Key
	for _, key := range keys {
		if c := key.CreatedAt.Compare(afterCreatedAt); (c > 0 || c == 0 && key.ID > afterID) && len(out) < limit {
			out = append(out, key)
		}
	}
	return out, nil
}
