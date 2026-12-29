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

// IdempotencyKey is a stored key, whether its lock is held and when it was taken.
type IdempotencyKey struct {
	ports.IdempotencyKey
	Locked  bool
	takenAt time.Time
}

var _ ports.IdempotencyKeys = (*IdempotencyKeys)(nil)

func (s *IdempotencyKeys) Take(_ context.Context, k ports.IdempotencyKey, now time.Time) (uuid.UUID, time.Time, bool, error) {
	if s.Stored == nil {
		s.Stored = map[[2]string]*IdempotencyKey{}
	}
	stored, ok := s.Stored[[2]string{k.Project, k.Key}]
	switch {
	case !ok:
		s.Stored[[2]string{k.Project, k.Key}] = &IdempotencyKey{k, true, now}
		return k.ID, k.OccurredAt, false, nil
	case !bytes.Equal(stored.Fingerprint, k.Fingerprint):
		return uuid.UUID{}, time.Time{}, false, domain.ErrIdempotencyKeyReused
	case stored.Locked:
		return uuid.UUID{}, time.Time{}, false, domain.ErrIdempotencyKeyInFlight
	}
	stored.Locked, stored.takenAt = true, now
	return stored.ID, stored.OccurredAt, true, nil
}

// Release frees the lock only if Take took it at takenAt.
func (s *IdempotencyKeys) Release(_ context.Context, project, key string, takenAt time.Time) error {
	if stored, ok := s.Stored[[2]string{project, key}]; ok && stored.takenAt.Equal(takenAt) {
		stored.Locked = false
	}
	return nil
}
