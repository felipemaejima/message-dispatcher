package domain

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"time"
	"uuid"
)

// maxRefMicros is the latest occurred_at a reference may carry, in Unix
// microseconds: from 0 to it is the range of timestamptz from 1970 on, so an
// UPDATE by it never fails in Postgres.
var maxRefMicros = time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC).UnixMicro()

// refLen is the length of a reference: 24 bytes in base64url without padding.
const refLen = 32

// ErrInvalidRef is a reference DecodeDeliveryRef refuses.
var ErrInvalidRef = errors.New("invalid delivery reference")

// EncodeDeliveryRef is the opaque reference of the Delivery id of a
// Publication that occurred at occurredAt, which the Provider echoes in its
// Delivery reports: occurred_at in Unix microseconds (int64 big-endian) then
// the 16 bytes of id, in base64url without padding, always 32 characters
// (docs/specs/delivery-reports.md#referência-opaca-da-delivery).
func EncodeDeliveryRef(id uuid.UUID, occurredAt time.Time) string {
	b := binary.BigEndian.AppendUint64(make([]byte, 0, 24), uint64(occurredAt.UnixMicro()))
	return base64.RawURLEncoding.EncodeToString(append(b, id[:]...))
}

// DecodeDeliveryRef is the Delivery id and occurred_at, in UTC, of ref; it
// refuses another length, a character out of the alphabet and an occurred_at
// out of [1970-01-01T00:00:00Z, 9999-12-31T23:59:59.999999Z].
func DecodeDeliveryRef(ref string) (uuid.UUID, time.Time, error) {
	if len(ref) != refLen {
		return uuid.UUID{}, time.Time{}, ErrInvalidRef
	}
	b, err := base64.RawURLEncoding.DecodeString(ref)
	if err != nil || len(b) != 24 { // the decoder skips \r and \n: 32 characters with one decode to fewer bytes
		return uuid.UUID{}, time.Time{}, ErrInvalidRef
	}
	micros := int64(binary.BigEndian.Uint64(b))
	if micros < 0 || micros > maxRefMicros {
		return uuid.UUID{}, time.Time{}, ErrInvalidRef
	}
	return uuid.UUID(b[8:]), time.UnixMicro(micros).UTC(), nil
}
