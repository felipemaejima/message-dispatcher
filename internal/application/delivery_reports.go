package application

import (
	"context"
	"errors"
	"log/slog"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// DeliveryReports is the worker's handler of a delivery_report: it records the
// report on its Delivery, the first of each type winning
// (docs/specs/delivery-reports.md#worker-o-delivery_report). No Publication:
// no Admission, and nothing in rejected_publications. Safe for concurrent use.
type DeliveryReports struct {
	history ports.History
	logger  *slog.Logger
}

func NewDeliveryReports(history ports.History, logger *slog.Logger) *DeliveryReports {
	return &DeliveryReports{history: history, logger: logger}
}

// handle records r, which ParsePublication read with err: an invalid one is
// dead-lettered, a Postgres failure retried.
func (h *DeliveryReports) handle(ctx context.Context, r domain.ReportRecord, err error) domain.Outcome {
	var attrs []any
	if r.Project != "" {
		attrs = append(attrs, "project", r.Project)
	}
	if r.Channel != "" {
		attrs = append(attrs, "channel", r.Channel)
	}
	log := h.logger.With(attrs...)
	if rejection := (*domain.Rejection)(nil); errors.As(err, &rejection) {
		log.Warn("delivery report dead-lettered", "reason", rejection.Reason) // not a Publication: not deadLetter's line
		return domain.DeadLetter(rejection.Reason)
	}
	recorded, err := h.history.RecordReport(context.WithoutCancel(ctx), r)
	if err != nil {
		return failed(log, err)
	}
	result := domain.ReportIgnored
	if recorded {
		result = domain.ReportRecorded
	}
	log.Debug("delivery report "+string(result), "delivery_id", r.DeliveryID.String(), "type", r.Type)
	return domain.Ack
}
