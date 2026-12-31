package application

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"testing"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// reporting is the worker's Handler over newWorker's fakes, with alice's
// Delivery of email stored sent: what a delivery_report finds.
type reporting struct {
	*worker
	handler  func(context.Context, []byte) domain.Outcome
	delivery domain.DeliveryRecord
}

func newReporting(t *testing.T) *reporting {
	t.Helper()
	w := newWorker()
	w.handle(t, publish(t, func(m map[string]any) {
		m["to"] = []any{map[string]any{"external_id": "u-alice", "addresses": map[string]any{"email": "alice@example.com"}}}
	}))
	d := w.history.Stored[domain.DeliveryID("acme", uuid.MustParse(publicationUUID), "", "e:u-alice", "email")]
	w.logs.Reset()
	return &reporting{worker: w, delivery: d, handler: Handler(w.DirectMessages, nil, nil, NewDeliveryReports(w.history, w.DirectMessages.logger))}
}

// report is a delivery_report of the stored Delivery, delivered, as the API
// publishes it, with change applied.
func (r *reporting) report(t *testing.T, change func(m map[string]any)) []byte {
	t.Helper()
	m := map[string]any{"version": 2, "type": "delivery_report", "project": "acme", "channel": "email", "provider": "resend",
		"ref": domain.EncodeDeliveryRef(r.delivery.ID, r.delivery.OccurredAt), "report_type": "delivered", "reported_at": "2026-12-27T14:03:05.123Z"}
	if change != nil {
		change(m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestProviderReportingADeliveryHasItRecordedOnceAndTheRepeatIgnored(t *testing.T) {
	r := newReporting(t)
	body := r.report(t, nil)

	first, second := r.handler(context.Background(), body), r.handler(context.Background(), body)

	if first != domain.Ack || second != domain.Ack {
		t.Errorf("outcomes %+v and %+v, want ack both", first, second)
	}
	want := domain.ReportRecord{Project: "acme", Channel: "email", Provider: "resend", DeliveryID: r.delivery.ID, OccurredAt: r.delivery.OccurredAt,
		Type: domain.ReportDelivered, ReportedAt: time.Date(2026, 12, 27, 14, 3, 5, 123000000, time.UTC)}
	if got := r.history.Reports; len(got) != 1 || got[0] != want {
		t.Errorf("reports %+v, want only %+v", got, want)
	}
	attrs := map[string]any{"level": "DEBUG", "project": "acme", "channel": "email", "delivery_id": r.delivery.ID.String(), "type": "delivered"}
	if lines := r.lines(t, "delivery report recorded"); len(lines) != 1 || !has(lines[0], attrs) {
		t.Errorf("recorded lines %v, want one debug with %v", lines, attrs)
	}
	if lines := r.lines(t, "delivery report ignored"); len(lines) != 1 || !has(lines[0], attrs) {
		t.Errorf("ignored lines %v, want one debug with %v", lines, attrs)
	}
}

func TestProviderReportingADeliveryOfAnotherChannelHasItIgnored(t *testing.T) {
	r := newReporting(t)

	out := r.handler(context.Background(), r.report(t, func(m map[string]any) { m["channel"] = "text" }))

	if out != domain.Ack || len(r.history.Reports) != 0 || len(r.lines(t, "delivery report ignored")) != 1 {
		t.Errorf("outcome %+v, reports %+v, log %s, want ack, nothing recorded and the ignored line", out, r.history.Reports, r.logs)
	}
}

// refAt is a reference to id whose occurred_at is micros, built by hand.
func refAt(micros int64, id [16]byte) string {
	return base64.RawURLEncoding.EncodeToString(append(binary.BigEndian.AppendUint64(nil, uint64(micros)), id[:]...))
}

func TestSomeonePublishingAnInvalidDeliveryReportStraightToTheQueueHasItDeadLetteredWithoutARejection(t *testing.T) {
	r := newReporting(t)
	for name, tc := range map[string]struct {
		change func(m map[string]any)
		want   domain.Reason
	}{
		"report_type out of the enum": {func(m map[string]any) { m["report_type"] = "opened" }, domain.ReasonInvalid},
		"unreadable ref":              {func(m map[string]any) { m["ref"] = "not-a-reference" }, domain.ReasonInvalid},
		"ref past 9999":               {func(m map[string]any) { m["ref"] = refAt(1<<63-1, r.delivery.ID) }, domain.ReasonInvalid},
		"ref before 1970":             {func(m map[string]any) { m["ref"] = refAt(-1, r.delivery.ID) }, domain.ReasonInvalid},
		"no provider":                 {func(m map[string]any) { delete(m, "provider") }, domain.ReasonInvalid},
		"reported_at not RFC 3339":    {func(m map[string]any) { m["reported_at"] = "yesterday" }, domain.ReasonInvalid},
		"channel out of the rule":     {func(m map[string]any) { m["channel"] = "E-Mail" }, domain.ReasonInvalid},
		"version 1":                   {func(m map[string]any) { m["version"] = 1 }, domain.ReasonUnsupportedVersion},
		"empty ref":                   {func(m map[string]any) { m["ref"] = "" }, domain.ReasonInvalid},
		"empty report_type":           {func(m map[string]any) { m["report_type"] = "" }, domain.ReasonInvalid},
		"empty reported_at":           {func(m map[string]any) { m["reported_at"] = "" }, domain.ReasonInvalid},
	} {
		r.logs.Reset()
		out := r.handler(context.Background(), r.report(t, tc.change))

		if out != domain.DeadLetter(tc.want) || len(r.history.Reports) != 0 || len(r.history.Rejected) != 0 {
			t.Errorf("%s: outcome %+v, reports %+v, rejections %+v, want dead_letter(%s) with nothing recorded nor rejected",
				name, out, r.history.Reports, r.history.Rejected, tc.want)
		}
		attrs := map[string]any{"level": "WARN", "project": "acme", "reason": string(tc.want)}
		if lines := r.lines(t, "delivery report dead-lettered"); len(lines) != 1 || !has(lines[0], attrs) || len(r.lines(t, "publication dead-lettered")) != 0 {
			t.Errorf("%s: log %s, want one delivery report dead-lettered line with %v and no publication's", name, r.logs, attrs)
		}
	}
}

func TestDeliveryReportWhilePostgresFailsIsRetriedForPostgresOrDeadLetteredWhenTheDataIsRefused(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want domain.Outcome
	}{
		{outage, domain.RetryPostgres},
		{dataError, domain.DeadLetter(domain.ReasonPostgresError)},
	} {
		r := newReporting(t)
		r.history.Err = tc.err

		if out := r.handler(context.Background(), r.report(t, nil)); out != tc.want {
			t.Errorf("%v: outcome %+v, want %+v", tc.err, out, tc.want)
		}
		if lines := r.lines(t, "postgres failed"); len(lines) != 1 || !has(lines[0], map[string]any{"level": "ERROR", "error": tc.err.Error()}) {
			t.Errorf("%v: log %s, want one postgres failed error carrying the error", tc.err, r.logs)
		}
	}
}
