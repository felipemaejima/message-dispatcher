package postgres

import (
	"testing"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/prometheus/client_golang/prometheus/testutil"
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

// reportsCount is dispatcher_delivery_reports_total of project's email on resend.
func reportsCount(project string, typ domain.ReportType, result domain.ReportResult) float64 {
	return testutil.ToFloat64(deliveryReportsTotal.WithLabelValues(project, "email", "resend", string(typ), string(result)))
}

func TestOperatorSeesEachDeliveryReportCountedByTypeAndWhetherItWasRecorded(t *testing.T) {
	project := metricProject()
	r := domain.ReportRecord{Project: project, Channel: "email", Provider: "resend", Type: domain.ReportBounced}

	countReport(r, true)
	countReport(r, false)
	countReport(r, false)

	if rec, ign := reportsCount(project, domain.ReportBounced, domain.ReportRecorded), reportsCount(project, domain.ReportBounced, domain.ReportIgnored); rec != 1 || ign != 2 {
		t.Errorf("recorded %v, ignored %v, want 1 and 2", rec, ign)
	}
}
