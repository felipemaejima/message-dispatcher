package domain

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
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

// ReportType is what a Provider reports about a Delivery it accepted.
type ReportType string

const (
	ReportDelivered  ReportType = "delivered"
	ReportBounced    ReportType = "bounced"
	ReportComplained ReportType = "complained"
	ReportRejected   ReportType = "rejected"
)

// ReportResult is what recording a report did: recorded when it filled its
// column, ignored when it touched no row.
type ReportResult string

const (
	ReportRecorded ReportResult = "recorded"
	ReportIgnored  ReportResult = "ignored"
)

// ReportRecord is a Delivery report as the worker records it: the Project and
// Channel of the webhook's URL, the Channel's Provider, the Delivery id and
// occurred_at its reference carried, and the Provider's Type and time.
type ReportRecord struct {
	Project    string
	Channel    string
	Provider   string
	DeliveryID uuid.UUID
	OccurredAt time.Time
	Type       ReportType
	ReportedAt time.Time
}

// readReport is the delivery_report of raw, validated, or, refused, the
// project and channel it could read
// (docs/specs/delivery-reports.md#delivery_report-na-fila).
func readReport(raw map[string]any) (ReportRecord, error) {
	var r ReportRecord
	var errs FieldErrors
	str := func(field string, valid func(string) bool) string { // valid nil: any string

		s, ok := raw[field].(string)
		switch {
		case raw[field] == nil:
			errs = append(errs, FieldError{Field: field, Rule: "required"})
		case !ok:
			errs = append(errs, FieldError{Field: field, Rule: "type"})
		case valid != nil && !valid(s):
			errs = append(errs, FieldError{Field: field, Rule: "pattern"})
		default:
			return s
		}
		return ""
	}
	r.Project, r.Channel = str("project", ValidSlug), str("channel", ValidSlug)
	if v, _ := raw["version"].(json.Number); !isTwo(v) {
		return r, &Rejection{Reason: ReasonUnsupportedVersion}
	}
	r.Provider = str("provider", func(s string) bool { return s != "" })
	if ref := str("ref", nil); ref != "" {
		var err error
		if r.DeliveryID, r.OccurredAt, err = DecodeDeliveryRef(ref); err != nil {
			errs = append(errs, FieldError{Field: "ref", Rule: "pattern"})
		}
	}
	switch t := ReportType(str("report_type", nil)); t {
	case ReportDelivered, ReportBounced, ReportComplained, ReportRejected:
		r.Type = t
	case "":
	default:
		errs = append(errs, FieldError{Field: "report_type", Rule: "oneof"})
	}
	if at := str("reported_at", nil); at != "" {
		t, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			errs = append(errs, FieldError{Field: "reported_at", Rule: "rfc3339"})
		}
		r.ReportedAt = t.UTC().Truncate(time.Microsecond)
	}
	if errs != nil {
		return r, &Rejection{Reason: ReasonInvalid, Errors: errs}
	}
	return r, nil
}
