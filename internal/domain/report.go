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

// refBytes is the length of a decoded reference: occurred_at's 8 bytes then the id's 16.
const refBytes = 24

// refLen is the length of a reference: refBytes in base64url without padding.
const refLen = 32

// ErrInvalidRef is a reference DecodeDeliveryRef refuses.
var ErrInvalidRef = errors.New("invalid delivery reference")

// EncodeDeliveryRef is the opaque reference of the Delivery id of a
// Publication that occurred at occurredAt, which the Provider echoes in its
// Delivery reports: occurred_at in Unix microseconds (int64 big-endian) then
// the 16 bytes of id, in base64url without padding, always 32 characters
// (docs/specs/delivery-reports.md#referência-opaca-da-delivery).
func EncodeDeliveryRef(id uuid.UUID, occurredAt time.Time) string {
	b := binary.BigEndian.AppendUint64(make([]byte, 0, refBytes), uint64(occurredAt.UnixMicro()))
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
	if err != nil || len(b) != refBytes { // the decoder skips \r and \n: 32 characters with one decode to fewer bytes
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

// Valid is whether t is in the enum.
func (t ReportType) Valid() bool {
	return t == ReportDelivered || t == ReportBounced || t == ReportComplained || t == ReportRejected
}

// DeliveryReport is one report a Provider's webhook carried: the reference
// it echoed, raw, the Type and when the Provider says it happened.
type DeliveryReport struct {
	Ref        string
	Type       ReportType
	ReportedAt time.Time
}

var (
	// ErrNoReports is a Channel that takes no reports: its Provider emits none,
	// or the Channel lacks the webhook secret.
	ErrNoReports = errors.New("the channel takes no delivery reports")
	// ErrInvalidSignature is a webhook request whose signature is missing,
	// wrong or out of the time window.
	ErrInvalidSignature = errors.New("invalid webhook signature")
)

// ReportResult is what recording a report did: recorded when it filled its
// column, ignored when it touched no row.
type ReportResult string

const (
	ReportRecorded ReportResult = "recorded"
	ReportIgnored  ReportResult = "ignored"
)

// ReportResultOf is the result of a recording that filled its column, or not.
func ReportResultOf(recorded bool) ReportResult {
	if recorded {
		return ReportRecorded
	}
	return ReportIgnored
}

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

// Encode is r on the queue as a delivery_report, its Delivery id and
// occurred_at back in the reference
// (docs/specs/delivery-reports.md#delivery_report-na-fila).
func (r ReportRecord) Encode() []byte {
	// Plain fields always encode.
	b, _ := json.Marshal(struct {
		Version    int        `json:"version"`
		Type       string     `json:"type"`
		Project    string     `json:"project"`
		Channel    string     `json:"channel"`
		Provider   string     `json:"provider"`
		Ref        string     `json:"ref"`
		ReportType ReportType `json:"report_type"`
		ReportedAt time.Time  `json:"reported_at"`
	}{2, TypeDeliveryReport, r.Project, r.Channel, r.Provider, EncodeDeliveryRef(r.DeliveryID, r.OccurredAt), r.Type, r.ReportedAt})
	return b
}

// readReport is the delivery_report of raw, validated, or, refused, the
// project and channel it could read
// (docs/specs/delivery-reports.md#delivery_report-na-fila).
func readReport(raw map[string]any) (ReportRecord, error) {
	var r ReportRecord
	var errs FieldErrors
	// str is the string at field, which valid, reading it into r, accepts; else "" and the broken rule.
	str := func(field, rule string, valid func(string) bool) string {
		s, ok := raw[field].(string)
		switch {
		case raw[field] == nil:
			errs = append(errs, FieldError{Field: field, Rule: "required"})
		case !ok:
			errs = append(errs, FieldError{Field: field, Rule: "type"})
		case !valid(s):
			errs = append(errs, FieldError{Field: field, Rule: rule})
		default:
			return s
		}
		return ""
	}
	r.Project, r.Channel = str("project", "pattern", ValidSlug), str("channel", "pattern", ValidSlug)
	if v, _ := raw["version"].(json.Number); !isTwo(v) {
		return r, &Rejection{Reason: ReasonUnsupportedVersion}
	}
	r.Provider = str("provider", "pattern", func(s string) bool { return s != "" })
	str("ref", "pattern", func(s string) bool {
		var err error
		r.DeliveryID, r.OccurredAt, err = DecodeDeliveryRef(s)
		return err == nil
	})
	str("report_type", "oneof", func(s string) bool {
		r.Type = ReportType(s)
		return r.Type.Valid()
	})
	str("reported_at", "rfc3339", func(s string) bool {
		t, err := time.Parse(time.RFC3339Nano, s)
		r.ReportedAt = t.UTC().Truncate(time.Microsecond)
		return err == nil
	})
	if errs != nil {
		return r, &Rejection{Reason: ReasonInvalid, Errors: errs}
	}
	return r, nil
}
