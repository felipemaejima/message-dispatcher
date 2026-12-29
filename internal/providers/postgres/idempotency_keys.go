package postgres

import (
	"bytes"
	"context"
	"errors"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// IdempotencyKeys implements ports.IdempotencyKeys.
type IdempotencyKeys struct{ pool *pgxpool.Pool }

var _ ports.IdempotencyKeys = (*IdempotencyKeys)(nil)

func NewIdempotencyKeys(pool *pgxpool.Pool) *IdempotencyKeys { return &IdempotencyKeys{pool} }

const (
	// idempotencyKeyTTL is how long a key lives from its first request.
	idempotencyKeyTTL = 24 * time.Hour
	// idempotencyLock outlasts the 5 s publish confirm, and a crashed serve holds a key only that long.
	idempotencyLock = 30 * time.Second
)

// Take runs the spec's three steps, each its own statement: insert a new key,
// lock a live one, or tell the reused from the in flight. A row gone before
// the read (the job deleted it at 24 h) has no one publishing it: Take starts
// over, once in practice, since the row that replaces it is new and the job
// deletes only those over 24 h.
func (s *IdempotencyKeys) Take(ctx context.Context, k ports.IdempotencyKey, now time.Time) (uuid.UUID, time.Time, bool, error) {
	q := db.New(s.pool)
	staleBefore, lockedUntil := timestamptz(now.Add(-idempotencyKeyTTL)), timestamptz(now.Add(idempotencyLock))
	inserted, err := q.InsertIdempotencyKey(ctx, db.InsertIdempotencyKeyParams{Project: k.Project, Key: k.Key, Fingerprint: k.Fingerprint,
		PublicationID: pgUUID(k.ID), OccurredAt: timestamptz(k.OccurredAt), LockedUntil: lockedUntil, CreatedAt: timestamptz(now),
		StaleBefore: staleBefore})
	if err != nil || inserted == 1 {
		return k.ID, k.OccurredAt, false, err
	}
	row, err := q.LockIdempotencyKey(ctx, db.LockIdempotencyKeyParams{LockedUntil: lockedUntil, Project: k.Project, Key: k.Key,
		Fingerprint: k.Fingerprint, StaleBefore: staleBefore, Now: timestamptz(now)})
	if err == nil {
		return uuid.UUID(row.PublicationID.Bytes), row.OccurredAt.Time.UTC(), true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.UUID{}, time.Time{}, false, err
	}
	fingerprint, err := q.IdempotencyKeyFingerprint(ctx, db.IdempotencyKeyFingerprintParams{Project: k.Project, Key: k.Key})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return s.Take(ctx, k, now)
	case err != nil:
		return uuid.UUID{}, time.Time{}, false, err
	case !bytes.Equal(fingerprint, k.Fingerprint):
		return uuid.UUID{}, time.Time{}, false, domain.ErrIdempotencyKeyReused
	}
	return uuid.UUID{}, time.Time{}, false, domain.ErrIdempotencyKeyInFlight
}

// Release frees the lock only if locked_until is still the one Take wrote at takenAt.
func (s *IdempotencyKeys) Release(ctx context.Context, project, key string, takenAt time.Time) error {
	return db.New(s.pool).ReleaseIdempotencyKey(ctx, db.ReleaseIdempotencyKeyParams{Project: project, Key: key,
		LockedUntil: timestamptz(takenAt.Add(idempotencyLock))})
}
