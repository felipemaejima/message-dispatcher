package portstest

import (
	"bytes"
	"context"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// IdempotencyKeys is an in-memory ports.IdempotencyKeys; not safe for
// concurrent use. It keeps keys forever and a lock until Release: the 24 h and
// the 30 s are the Postgres adapter's, proved in its integration test.
type IdempotencyKeys struct {
	Stored map[[2]string]*IdempotencyKey // by project and key
}

// IdempotencyKey is a stored key and whether its lock is held.
type IdempotencyKey struct {
	ports.IdempotencyKey
	Locked bool
}

var _ ports.IdempotencyKeys = (*IdempotencyKeys)(nil)

func (s *IdempotencyKeys) Take(_ context.Context, k ports.IdempotencyKey, _ time.Time) (uuid.UUID, time.Time, bool, error) {
	if s.Stored == nil {
		s.Stored = map[[2]string]*IdempotencyKey{}
	}
	stored, ok := s.Stored[[2]string{k.Project, k.Key}]
	switch {
	case !ok:
		s.Stored[[2]string{k.Project, k.Key}] = &IdempotencyKey{k, true}
		return k.ID, k.OccurredAt, false, nil
	case !bytes.Equal(stored.Fingerprint, k.Fingerprint):
		return uuid.UUID{}, time.Time{}, false, domain.ErrIdempotencyKeyReused
	case stored.Locked:
		return uuid.UUID{}, time.Time{}, false, domain.ErrIdempotencyKeyInFlight
	}
	stored.Locked = true
	return stored.ID, stored.OccurredAt, true, nil
}

// Release frees the lock whatever takenAt: without the 30 s, no other request
// retakes a held lock.
func (s *IdempotencyKeys) Release(_ context.Context, project, key string, _ time.Time) error {
	if stored, ok := s.Stored[[2]string{project, key}]; ok {
		stored.Locked = false
	}
	return nil
}
