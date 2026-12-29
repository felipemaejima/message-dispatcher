package postgres

import (
	"testing"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

func TestOperatorSeesNoLatencyForADeliverySentBeforeItsOccurredAt(t *testing.T) {
	project := metricProject()
	id := uuid.New()
	occurredAt := time.Now().Add(time.Hour) // ahead of the worker's clock, within domain.DaysAhead
	batch := domain.HistoryBatch{Deliveries: []domain.DeliveryRecord{{ID: id, Project: project, Channel: "email"}}}

	observe(batch,
		[]changedDelivery{{id: id, occurredAt: occurredAt, status: domain.StatusSent}},
		[]doneAttempt{{deliveryID: id, startedAt: time.Now(), duration: 120 * time.Millisecond, result: domain.ResultSucceeded, provider: "fake"}})

	if h := histogram(t, deliveryLatency.WithLabelValues(project, "email")); h.GetSampleCount() != 0 {
		t.Errorf("delivery_latency com %d amostras somando %v, quer nenhuma: o envio caiu antes do occurred_at", h.GetSampleCount(), h.GetSampleSum())
	}
	if n := deliveriesCount(project, domain.StatusSent, ""); n != 1 {
		t.Errorf("deliveries sent %v, quer 1: o sent conta mesmo sem latência", n)
	}
}
