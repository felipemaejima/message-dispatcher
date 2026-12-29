package domain

import "errors"

// The Idempotency-Key the request names is not one it may take.
var (
	// ErrIdempotencyKeyReused: the key was taken in the last 24 h by a request with another body.
	ErrIdempotencyKeyReused = errors.New("idempotency key reused with another body")
	// ErrIdempotencyKeyInFlight: another request with the key is still publishing.
	ErrIdempotencyKeyInFlight = errors.New("idempotency key in flight")
)
