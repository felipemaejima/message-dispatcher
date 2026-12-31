package domain

import (
	"crypto/sha1"
	"strings"
	"time"
	"uuid"
)

// deliveryNamespace is the UUID v5 namespace of every Delivery id; it never changes.
var deliveryNamespace = uuid.MustParse("5b1f6c2e-8d3a-4f7b-9e0c-2a4d6f8b1c3e")

// DeliveryID is the id of the Delivery of a Publication to a Recipient (its
// Identity) through a Channel, flow empty in a Direct message: the same input
// always gives the same id, so a redelivery finds its Deliveries. None of the
// parts holds a control character, so joining them by NUL is unambiguous.
func DeliveryID(project string, publication uuid.UUID, flow, recipient, channel string) uuid.UUID {
	return uuidV5(deliveryNamespace, strings.Join([]string{project, publication.String(), flow, recipient, channel}, "\x00"))
}

// uuidV5 is the name-based UUID of RFC 9562 over SHA-1, which the stdlib uuid lacks.
func uuidV5(namespace uuid.UUID, name string) uuid.UUID {
	h := sha1.New()
	h.Write(namespace[:])
	h.Write([]byte(name))
	var u uuid.UUID
	copy(u[:], h.Sum(nil))
	u[6] = u[6]&0x0f | 0x50 // version 5
	u[8] = u[8]&0x3f | 0x80 // variant 10
	return u
}

// MaxAttempts is the most Attempts a Delivery gets unless its Provider declares
// fewer; one left in sending by a crash counts. RetryMinDelay and RetryMaxDelay
// bound the wait of a Publication back in the queue for a retry.
const (
	MaxAttempts   = 8
	RetryMinDelay = 2 * time.Minute
	RetryMaxDelay = 30 * time.Minute
)

// DeliveryStatus is where a Delivery stands; sent, failed and skipped are final.
type DeliveryStatus string

const (
	StatusSending  DeliveryStatus = "sending"
	StatusRetrying DeliveryStatus = "retrying"
	StatusSent     DeliveryStatus = "sent"
	StatusFailed   DeliveryStatus = "failed"
	StatusSkipped  DeliveryStatus = "skipped"
)

// Final says whether s never changes again.
func (s DeliveryStatus) Final() bool {
	return s == StatusSent || s == StatusFailed || s == StatusSkipped
}

// DeliveryReason is why a Delivery ended failed or skipped; later specs add theirs.
type DeliveryReason string

const (
	ChannelNotConfigured DeliveryReason = "channel_not_configured"
	InvalidContent       DeliveryReason = "invalid_content"
	RecipientNotFound    DeliveryReason = "recipient_not_found"
	MissingAddress       DeliveryReason = "missing_address"
	AttemptsExhausted    DeliveryReason = "attempts_exhausted"
	ProviderRejected     DeliveryReason = "provider_rejected"
	FlowDeleted          DeliveryReason = "flow_deleted"  // skipped: the lot's Flow was deleted before it went out
	MissingData          DeliveryReason = "missing_data"  // skipped: the template data lacks a recipient.* path required
	RenderFailed         DeliveryReason = "render_failed" // failed: the content does not render on the data
)

// ErrorClass is how a Provider's error is retried: permanent never is.
type ErrorClass string

const (
	ClassPermanent   ErrorClass = "permanent"
	ClassTransient   ErrorClass = "transient"
	ClassRateLimited ErrorClass = "rate_limited"
)

// AttemptResult is where an Attempt stands: sending until its outcome,
// succeeded, or the ErrorClass of the error (AttemptResult(class)).
type AttemptResult string

const (
	ResultSending   AttemptResult = "sending"
	ResultSucceeded AttemptResult = "succeeded"
)

// ProviderError is a Send the Provider refused or could not complete. Message is
// the Provider's, which never reaches a log.
type ProviderError struct {
	Class      ErrorClass
	HTTPStatus int    // 0 without a response
	Code       string // the Provider's own code, "" when it gives none
	Message    string
}

func (e *ProviderError) Error() string { return string(e.Class) + ": " + e.Message }

// OutboundDelivery is what a Provider sends: the Delivery id (its idempotency
// key), its EncodeDeliveryRef, which the Provider echoes in its Delivery
// reports, the Address and the Channel's content, checked against the Provider.
type OutboundDelivery struct {
	ID      uuid.UUID
	Ref     string
	Address string
	Content map[string]string
}

// OutcomeKind is what the broker does with a message once handled.
type OutcomeKind string

const (
	OutcomeAck        OutcomeKind = "ack"
	OutcomeRetry      OutcomeKind = "retry"
	OutcomeRequeue    OutcomeKind = "requeue"
	OutcomeDeadLetter OutcomeKind = "dead_letter"
)

// RetryCause is why a Publication goes back to the queue to be retried.
type RetryCause string

const (
	CauseAttempt   RetryCause = "attempt"    // a Delivery went to retrying
	CauseRateLimit RetryCause = "rate_limit" // a Delivery was deferred by its Channel's bucket
	CausePostgres  RetryCause = "postgres"   // Postgres failed in the handler
)

// Outcome is the handler's verdict on one message: Reason only on a
// dead-letter, Cause only on a retry, and Attempt, the n of retry(attempt, n),
// the greatest Attempt number among the Deliveries that went to retrying.
type Outcome struct {
	Kind    OutcomeKind
	Reason  Reason
	Cause   RetryCause
	Attempt int
}

var (
	Ack            = Outcome{Kind: OutcomeAck}
	Requeue        = Outcome{Kind: OutcomeRequeue} // what SIGTERM left unsent, or an Event whose lot the broker did not take
	RetryRateLimit = Outcome{Kind: OutcomeRetry, Cause: CauseRateLimit}
	RetryPostgres  = Outcome{Kind: OutcomeRetry, Cause: CausePostgres}
)

func RetryAttempt(n int) Outcome { return Outcome{Kind: OutcomeRetry, Cause: CauseAttempt, Attempt: n} }

func DeadLetter(reason Reason) Outcome { return Outcome{Kind: OutcomeDeadLetter, Reason: reason} }

// strength orders the outcomes a round can mix; a dead-letter is decided
// before any Delivery, so it never mixes.
func (o Outcome) strength() int {
	switch {
	case o == RetryPostgres:
		return 4
	case o.Cause == CauseAttempt:
		return 3
	case o == RetryRateLimit:
		return 2
	case o == Requeue:
		return 1
	}
	return 0
}

// Prevail is the outcome of a round that has both a and b: retry(postgres) >
// retry(attempt, n) > retry(rate_limit) > requeue > ack, and between two
// retry(attempt, n), the greater n.
func Prevail(a, b Outcome) Outcome {
	if a.strength() > b.strength() || a.strength() == b.strength() && a.Attempt >= b.Attempt {
		return a
	}
	return b
}

// DeliveryState is a stored Delivery as the worker reads it on a redelivery.
type DeliveryState struct {
	Status       DeliveryStatus
	AttemptCount int
}

// HistoryBatch is one transaction of the history: the Publication (nil when
// already written), and Deliveries, Attempts and Flow runs to insert or move forward.
type HistoryBatch struct {
	Publication *PublicationRecord
	Deliveries  []DeliveryRecord
	Attempts    []AttemptRecord
	FlowRuns    []FlowRun
}

// PublicationRecord is the row of an accepted Publication: no content nor to.
type PublicationRecord struct {
	Project        string
	ID             uuid.UUID
	OccurredAt     time.Time
	Type           string
	Name           string // the Event's; "" in a Direct message
	RecipientCount int
	ReceivedAt     time.Time
}

// DeliveryRecord is a Delivery as written; an empty string is NULL.
type DeliveryRecord struct {
	ID                  uuid.UUID
	OccurredAt          time.Time // the Publication's
	Project             string
	PublicationID       uuid.UUID
	Channel             string
	RecipientExternalID string
	Address             string // the one sent to; "" before the Delivery had one
	Status              DeliveryStatus
	Reason              DeliveryReason
	AttemptCount        int
	Flow                FlowRef     // a flow_batch's; zero in a Direct message
	Template            TemplateRef // the version a flow_batch froze; zero in a Direct message
	At                  time.Time   // created_at on insert, updated_at always
}

// AttemptRecord is an Attempt as written; zero values are NULL.
type AttemptRecord struct {
	DeliveryID        uuid.UUID
	OccurredAt        time.Time // the Publication's
	Number            int
	StartedAt         time.Time
	Duration          time.Duration // with the outcome
	Result            AttemptResult
	Provider          string
	ProviderMessageID string
	HTTPStatus        int
	ProviderCode      string
	Error             string // the Provider's message
}

// RejectedPublication is a Publication the worker dead-lettered, for its
// Project to see: the id when it came, and Errors for ReasonInvalid. Never the
// body. ID is the database's, 0 until stored; GET /v1/rejected-publications
// shows it as is, without the Project.
type RejectedPublication struct {
	ID            int64       `json:"id"`
	Project       string      `json:"-"`
	ReceivedAt    time.Time   `json:"received_at"`
	PublicationID *uuid.UUID  `json:"publication_id"`
	Reason        Reason      `json:"reason"`
	Errors        FieldErrors `json:"errors"`
}
