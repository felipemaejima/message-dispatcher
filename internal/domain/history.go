package domain

import (
	"time"
	"uuid"
)

// PublicationSummary is a stored Publication as the API shows it, with its
// Deliveries counted by status and reason and its Flow runs, by Flow key then id.
type PublicationSummary struct {
	PublicationRecord
	DeliveryCounts []DeliveryCount
	FlowRuns       []FlowRun
}

// DeliveryCount is how many Deliveries of a Publication stand at Status and Reason.
type DeliveryCount struct {
	Status DeliveryStatus
	Reason DeliveryReason // "" when none
	Count  int
}

// Delivery is a stored Delivery as the API reads it; an empty string is NULL.
type Delivery struct {
	ID                  uuid.UUID
	PublicationID       uuid.UUID
	OccurredAt          time.Time // the Publication's
	Channel             string
	RecipientExternalID string
	Address             string
	Status              DeliveryStatus
	Reason              DeliveryReason
	Flow                string      // the key of a flow_batch's Flow; "" in a Direct message
	Template            TemplateRef // the version a flow_batch froze; zero in a Direct message
	CreatedAt           time.Time
	UpdatedAt           time.Time
	Reports             Reports
	Attempts            []AttemptRecord // by number; read only with the Delivery by id
}

// Reports is when the Provider first reported each type about a Delivery; a
// zero time is NULL, none reported (docs/specs/delivery-reports.md#consulta).
type Reports struct {
	DeliveredAt, BouncedAt, ComplainedAt, RejectedAt time.Time
}
