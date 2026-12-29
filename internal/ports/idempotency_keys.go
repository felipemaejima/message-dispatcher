package ports

import (
	"context"
	"time"
	"uuid"
)

// IdempotencyKey is a request's Idempotency-Key in its Project, the fingerprint
// of the request and the stamp it publishes.
type IdempotencyKey struct {
	Project     string
	Key         string
	Fingerprint []byte
	ID          uuid.UUID
	OccurredAt  time.Time
}

// IdempotencyKeys holds, for 24 h, the stamp each Idempotency-Key published,
// under a lock of 30 s while a request publishes it.
type IdempotencyKeys interface {
	// Take locks k.Key in k.Project at now. A key absent or older than 24 h is
	// stored with k's stamp, returned with replayed false. A live key with the
	// same fingerprint and the lock free or expired returns its stored stamp
	// and replayed true. Otherwise domain.ErrIdempotencyKeyReused for another
	// fingerprint, domain.ErrIdempotencyKeyInFlight for a lock held.
	Take(ctx context.Context, k IdempotencyKey, now time.Time) (id uuid.UUID, occurredAt time.Time, replayed bool, err error)
	// Release frees the lock of key in project that Take took at takenAt, the
	// now given to Take: a lock another request took since stays.
	Release(ctx context.Context, project, key string, takenAt time.Time) error
}
