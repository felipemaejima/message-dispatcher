package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// History implements ports.History in pgx by hand: sqlc does not express the
// INSERT … SELECT FROM unnest(…) of a batch. RecordReport, one plain UPDATE
// per report type, goes through sqlc.
type History struct{ pool *pgxpool.Pool }

var (
	_ ports.History       = (*History)(nil)
	_ ports.HistoryReader = (*History)(nil)
)

func NewHistory(pool *pgxpool.Pool) *History { return &History{pool} }

// maxError is the most of a Provider's message an Attempt keeps.
const maxError = 1024

func (h *History) Deliveries(ctx context.Context, project string, occurredAt time.Time, ids []uuid.UUID) (_ map[uuid.UUID]domain.DeliveryState, err error) {
	defer classify(&err)
	rows, err := h.pool.Query(ctx, `SELECT id, status, attempt_count FROM deliveries
		WHERE id = ANY($1) AND occurred_at = $2 AND project = $3`, pgUUIDs(ids), occurredAt, project)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]domain.DeliveryState{}
	var id pgtype.UUID
	var state domain.DeliveryState
	_, err = pgx.ForEachRow(rows, []any{&id, &state.Status, &state.AttemptCount}, func() error {
		out[uuid.UUID(id.Bytes)] = state
		return nil
	})
	return out, err
}

func (h *History) Record(ctx context.Context, batch domain.HistoryBatch) (err error) {
	defer classify(&err)
	start := time.Now()
	var changed []changedDelivery
	var done []doneAttempt
	var runs []changedFlowRun
	err = pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) (err error) {
		if p := batch.Publication; p != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO publications (project, id, occurred_at, type, name, recipient_count, received_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT DO NOTHING`,
				p.Project, pgUUID(p.ID), p.OccurredAt, p.Type, text(p.Name), p.RecipientCount, p.ReceivedAt); err != nil {
				return err
			}
		}
		if changed, err = recordDeliveries(ctx, tx, batch.Deliveries); err != nil {
			return err
		}
		if done, err = recordAttempts(ctx, tx, batch.Attempts); err != nil {
			return err
		}
		runs, err = recordFlowRuns(ctx, tx, batch.FlowRuns)
		return err
	})
	if err != nil {
		return err
	}
	historyWrite.Observe(time.Since(start).Seconds())
	historyBatchSize.Observe(float64(len(batch.Deliveries)))
	observe(batch, changed, done)
	for _, r := range runs {
		flowRunsTotal.WithLabelValues(r.project, r.status).Inc()
	}
	return nil
}

// changedFlowRun is a Flow run a Record created or moved from blocked to expanded.
type changedFlowRun struct{ project, status string }

// recordFlowRuns inserts the Flow runs or moves a blocked one to expanded,
// with the version and count of the new; an expanded one never changes. It
// returns the ones it created or moved.
func recordFlowRuns(ctx context.Context, tx pgx.Tx, rs []domain.FlowRun) ([]changedFlowRun, error) {
	if len(rs) == 0 {
		return nil, nil
	}
	n := len(rs)
	ids, publications := make([]pgtype.UUID, n), make([]pgtype.UUID, n)
	occurred, at := make([]time.Time, n), make([]time.Time, n)
	projects, flowKeys, templateKeys, statuses := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	flowIDs := make([]int64, n)
	versions := make([]int32, n)
	reasons, joined, counts := make([]pgtype.Text, n), make([]pgtype.Text, n), make([]pgtype.Int4, n)
	for i, r := range rs {
		ids[i], occurred[i], projects[i], publications[i] = pgUUID(r.ID), r.OccurredAt, r.Project, pgUUID(r.PublicationID)
		flowIDs[i], flowKeys[i], templateKeys[i], versions[i] = r.Flow.ID, r.Flow.Key, r.Template.Key, int32(r.Template.Version)
		statuses[i], reasons[i], at[i] = string(r.Status), text(r.Reason), r.At
		if r.Status == domain.FlowRunExpanded {
			counts[i] = pgtype.Int4{Int32: int32(r.RecipientCount), Valid: true}
		}
		// The paths go as a JSON array each: unnest of a text[][] would flatten them.
		if r.Missing != nil {
			b, err := json.Marshal(r.Missing)
			if err != nil {
				return nil, err
			}
			joined[i] = pgtype.Text{String: string(b), Valid: true}
		}
	}
	// pgx surfaces the query's error through ForEachRow.
	rows, _ := tx.Query(ctx, `INSERT INTO flow_runs (id, occurred_at, project, publication_id, flow_id, flow_key, template_key,
			template_version, status, reason, missing, recipient_count, created_at, updated_at)
		SELECT id, occurred_at, project, publication_id, flow_id, flow_key, template_key, template_version, status, reason,
			CASE WHEN missing IS NOT NULL THEN
				array(SELECT p FROM jsonb_array_elements_text(missing::jsonb) WITH ORDINALITY AS m (p, i) ORDER BY i) END, recipient_count, at, at
		FROM unnest($1::uuid[], $2::timestamptz[], $3::text[], $4::uuid[], $5::bigint[], $6::text[], $7::text[], $8::int[],
			$9::text[], $10::text[], $11::text[], $12::int[], $13::timestamptz[])
			AS r (id, occurred_at, project, publication_id, flow_id, flow_key, template_key, template_version, status, reason,
				missing, recipient_count, at)
		ON CONFLICT (id, occurred_at) DO UPDATE SET template_key = excluded.template_key, template_version = excluded.template_version,
			status = excluded.status, reason = excluded.reason, missing = excluded.missing, recipient_count = excluded.recipient_count,
			updated_at = excluded.updated_at
		WHERE flow_runs.status = 'blocked' AND excluded.status = 'expanded'
		RETURNING project, status`,
		ids, occurred, projects, publications, flowIDs, flowKeys, templateKeys, versions, statuses, reasons, joined, counts, at)
	var out []changedFlowRun
	var c changedFlowRun
	_, err := pgx.ForEachRow(rows, []any{&c.project, &c.status}, func() error {
		out = append(out, c)
		return nil
	})
	return out, err
}

// The history's metrics (docs/specs/telemetry.md#histórico), counted after the
// commit of a Record and only for what it changed, and the reports after
// their RecordReport.
var (
	deliveriesTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dispatcher_deliveries_total",
		Help: "Deliveries that entered each status.",
	}, []string{"project", "channel", "status", "reason"})
	attemptsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dispatcher_attempts_total",
		Help: "Attempts that left sending, by result.",
	}, []string{"project", "channel", "provider", "result"})
	attemptDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "dispatcher_attempt_duration_seconds",
		Help:    "Duration of the Attempts that left sending.",
		Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 15, 30},
	}, []string{"project", "channel", "provider"})
	deliveryLatency = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "dispatcher_delivery_latency_seconds",
		Help:    "From the Publication's occurred_at to the end of the Attempt that sent the Delivery.",
		Buckets: []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 300, 900, 1800, 3600, 7200},
	}, []string{"project", "channel"})
	historyBatchSize = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "dispatcher_history_batch_size",
		Help:    "Deliveries in each Record of the history.",
		Buckets: []float64{1, 5, 10, 50, 100, 500, 1000, 5000, 10000},
	})
	historyWrite = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "dispatcher_history_write_seconds",
		Help: "Duration of the transaction of each Record of the history.",
	})
	flowRunsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dispatcher_flow_runs_total",
		Help: "Flow runs that were created or moved from blocked to expanded, by status.",
	}, []string{"project", "status"})
	deliveryReportsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dispatcher_delivery_reports_total",
		Help: "Delivery reports the worker recorded or ignored, by type.",
	}, []string{"project", "channel", "provider", "type", "result"})
)

// changedDelivery is a Delivery a Record created or moved to another status.
type changedDelivery struct {
	id         uuid.UUID
	occurredAt time.Time
	status     domain.DeliveryStatus
	reason     domain.DeliveryReason
}

// doneAttempt is an Attempt a Record moved out of sending.
type doneAttempt struct {
	deliveryID uuid.UUID
	startedAt  time.Time
	duration   time.Duration
	result     domain.AttemptResult
	provider   string
}

// observe counts what a committed Record changed; the Project and Channel of
// an Attempt are its Delivery's, which comes in the same batch.
// ponytail: a Delivery da Attempt vem no mesmo lote (o handler grava as duas juntas), senão project e channel saem vazios; se um dia não vier, o RETURNING das Attempts junta deliveries por delivery_id.
func observe(batch domain.HistoryBatch, changed []changedDelivery, done []doneAttempt) {
	deliveries := make(map[uuid.UUID]domain.DeliveryRecord, len(batch.Deliveries))
	for _, d := range batch.Deliveries {
		deliveries[d.ID] = d
	}
	sentAt := map[uuid.UUID]time.Time{} // the end of each Attempt that succeeded
	for _, a := range done {
		d := deliveries[a.deliveryID]
		attemptsTotal.WithLabelValues(d.Project, d.Channel, a.provider, string(a.result)).Inc()
		attemptDuration.WithLabelValues(d.Project, d.Channel, a.provider).Observe(a.duration.Seconds())
		if a.result == domain.ResultSucceeded {
			sentAt[a.deliveryID] = a.startedAt.Add(a.duration)
		}
	}
	for _, c := range changed {
		d := deliveries[c.id]
		deliveriesTotal.WithLabelValues(d.Project, d.Channel, string(c.status), string(c.reason)).Inc()
		// An occurred_at ahead of the worker's clock (up to domain.DaysAhead, or skew) is no latency.
		if at, ok := sentAt[c.id]; ok && c.status == domain.StatusSent && !at.Before(c.occurredAt) {
			deliveryLatency.WithLabelValues(d.Project, d.Channel).Observe(at.Sub(c.occurredAt).Seconds())
		}
	}
}

// recordDeliveries inserts the Deliveries or moves forward the ones not yet
// final; the Address of one that had it stays. It returns the ones it created
// or whose status it changed.
func recordDeliveries(ctx context.Context, tx pgx.Tx, ds []domain.DeliveryRecord) ([]changedDelivery, error) {
	if len(ds) == 0 {
		return nil, nil
	}
	n := len(ds)
	ids, publications := make([]pgtype.UUID, n), make([]pgtype.UUID, n)
	occurred, at := make([]time.Time, n), make([]time.Time, n)
	projects, channels, statuses := make([]string, n), make([]string, n), make([]string, n)
	externalIDs, addresses, reasons := make([]pgtype.Text, n), make([]pgtype.Text, n), make([]pgtype.Text, n)
	counts := make([]int32, n)
	flowIDs, flowKeys, templateKeys, versions := make([]pgtype.Int8, n), make([]pgtype.Text, n), make([]pgtype.Text, n), make([]pgtype.Int4, n)
	for i, d := range ds {
		ids[i], occurred[i], projects[i], publications[i], channels[i] = pgUUID(d.ID), d.OccurredAt, d.Project, pgUUID(d.PublicationID), d.Channel
		externalIDs[i], addresses[i], statuses[i], reasons[i] = text(d.RecipientExternalID), text(d.Address), string(d.Status), text(string(d.Reason))
		counts[i], at[i] = int32(d.AttemptCount), d.At
		if d.Flow.ID != 0 { // a flow_batch's: NULL in a Direct message
			flowIDs[i], flowKeys[i] = pgtype.Int8{Int64: d.Flow.ID, Valid: true}, text(d.Flow.Key)
			templateKeys[i], versions[i] = text(d.Template.Key), pgtype.Int4{Int32: int32(d.Template.Version), Valid: true}
		}
	}
	// pgx surfaces the query's error through ForEachRow. The Flow and the
	// Template never change on a conflict: the same id is the same lot's.
	rows, _ := tx.Query(ctx, `INSERT INTO deliveries (id, occurred_at, project, publication_id, channel, recipient_external_id,
			address, status, reason, attempt_count, flow_id, flow_key, template_key, template_version, created_at, updated_at)
		SELECT id, occurred_at, project, publication_id, channel, recipient_external_id, address, status, reason, attempt_count,
			flow_id, flow_key, template_key, template_version, at, at
		FROM unnest($1::uuid[], $2::timestamptz[], $3::text[], $4::uuid[], $5::text[], $6::text[], $7::text[], $8::text[],
			$9::text[], $10::int[], $11::timestamptz[], $12::bigint[], $13::text[], $14::text[], $15::int[])
			AS d (id, occurred_at, project, publication_id, channel, recipient_external_id, address, status, reason, attempt_count, at,
				flow_id, flow_key, template_key, template_version)
		ON CONFLICT (id, occurred_at) DO UPDATE SET status = excluded.status, reason = excluded.reason,
			attempt_count = excluded.attempt_count, address = coalesce(excluded.address, deliveries.address), updated_at = excluded.updated_at
		WHERE deliveries.status NOT IN ('sent', 'failed', 'skipped')
		RETURNING new.id, new.occurred_at, old.status, new.status, new.reason`,
		ids, occurred, projects, publications, channels, externalIDs, addresses, statuses, reasons, counts, at, flowIDs, flowKeys, templateKeys, versions)
	var changed []changedDelivery
	var c changedDelivery
	var id pgtype.UUID
	var old, reason pgtype.Text
	_, err := pgx.ForEachRow(rows, []any{&id, &c.occurredAt, &old, &c.status, &reason}, func() error {
		if old.Valid && old.String == string(c.status) {
			return nil // moved forward within its status: sending again, with a new Attempt
		}
		c.id, c.reason = uuid.UUID(id.Bytes), domain.DeliveryReason(reason.String)
		changed = append(changed, c)
		return nil
	})
	return changed, err
}

// recordAttempts inserts the Attempts or writes the outcome of the ones still
// sending. It returns the ones it moved out of sending.
func recordAttempts(ctx context.Context, tx pgx.Tx, as []domain.AttemptRecord) ([]doneAttempt, error) {
	if len(as) == 0 {
		return nil, nil
	}
	n := len(as)
	ids, occurred, started := make([]pgtype.UUID, n), make([]time.Time, n), make([]time.Time, n)
	numbers, statuses := make([]int32, n), make([]pgtype.Int4, n)
	durations := make([]pgtype.Int8, n)
	results, providers := make([]string, n), make([]string, n)
	messageIDs, codes, errs := make([]pgtype.Text, n), make([]pgtype.Text, n), make([]pgtype.Text, n)
	for i, a := range as {
		ids[i], occurred[i], numbers[i], started[i], results[i], providers[i] = pgUUID(a.DeliveryID), a.OccurredAt, int32(a.Number), a.StartedAt, string(a.Result), a.Provider
		if a.Result != domain.ResultSending {
			durations[i] = pgtype.Int8{Int64: a.Duration.Milliseconds(), Valid: true}
		}
		if a.HTTPStatus != 0 {
			statuses[i] = pgtype.Int4{Int32: int32(a.HTTPStatus), Valid: true}
		}
		// What the Provider answered may hold a NUL, which text refuses and would requeue the Publication forever.
		messageIDs[i], codes[i] = text(noNUL(a.ProviderMessageID)), text(noNUL(a.ProviderCode))
		errs[i] = text(truncate(noNUL(a.Error), maxError))
	}
	// pgx surfaces the query's error through ForEachRow.
	rows, _ := tx.Query(ctx, `INSERT INTO attempts (delivery_id, occurred_at, number, started_at, duration_ms, result, provider,
			provider_message_id, http_status, provider_code, error)
		SELECT * FROM unnest($1::uuid[], $2::timestamptz[], $3::int[], $4::timestamptz[], $5::bigint[], $6::text[], $7::text[],
			$8::text[], $9::int[], $10::text[], $11::text[])
		ON CONFLICT (delivery_id, number, occurred_at) DO UPDATE SET started_at = excluded.started_at, duration_ms = excluded.duration_ms,
			result = excluded.result, provider_message_id = excluded.provider_message_id, http_status = excluded.http_status,
			provider_code = excluded.provider_code, error = excluded.error
		WHERE attempts.result = 'sending'
		RETURNING delivery_id, started_at, duration_ms, result, provider`,
		ids, occurred, numbers, started, durations, results, providers, messageIDs, statuses, codes, errs)
	var done []doneAttempt
	var a doneAttempt
	var id pgtype.UUID
	var ms pgtype.Int8
	_, err := pgx.ForEachRow(rows, []any{&id, &a.startedAt, &ms, &a.result, &a.provider}, func() error {
		if a.result == domain.ResultSending {
			return nil // inserted, or written again, still without an outcome
		}
		a.deliveryID, a.duration = uuid.UUID(id.Bytes), time.Duration(ms.Int64)*time.Millisecond
		done = append(done, a)
		return nil
	})
	return done, err
}

func (h *History) Reject(ctx context.Context, r domain.RejectedPublication) (err error) {
	defer classify(&err)
	var detail []byte
	if r.Errors != nil {
		// A field path echoes the body's keys, and jsonb refuses a NUL: it would requeue the Publication forever.
		errs := make(domain.FieldErrors, len(r.Errors))
		for i, e := range r.Errors {
			errs[i] = domain.FieldError{Field: noNUL(e.Field), Rule: e.Rule}
		}
		if detail, err = json.Marshal(errs); err != nil {
			return err
		}
	}
	var id pgtype.UUID
	if r.PublicationID != nil {
		id = pgUUID(*r.PublicationID)
	}
	_, err = h.pool.Exec(ctx, `INSERT INTO rejected_publications (project, received_at, publication_id, reason, detail)
		VALUES ($1, $2, $3, $4, $5)`, r.Project, r.ReceivedAt, id, string(r.Reason), detail)
	return err
}

// RecordReport is one UPDATE, without an explicit transaction, by the query
// of the report's type; it never goes through Record, so it counts in
// dispatcher_delivery_reports_total and not in dispatcher_deliveries_total.
// ponytail: um UPDATE por report; juntar reports em UPDATE … FROM unnest se o S10 acusar o Postgres.
func (h *History) RecordReport(ctx context.Context, r domain.ReportRecord) (_ bool, err error) {
	defer classify(&err)
	q := db.New(h.pool)
	// The four queries take the same params: one struct converts to each.
	p := db.RecordDeliveredParams{ReportedAt: pgtype.Timestamptz{Time: r.ReportedAt, Valid: true}, Project: r.Project, Channel: r.Channel,
		ID: pgUUID(r.DeliveryID), OccurredAt: pgtype.Timestamptz{Time: r.OccurredAt, Valid: true}}
	var n int64
	switch r.Type {
	case domain.ReportDelivered:
		n, err = q.RecordDelivered(ctx, p)
	case domain.ReportBounced:
		n, err = q.RecordBounced(ctx, db.RecordBouncedParams(p))
	case domain.ReportComplained:
		n, err = q.RecordComplained(ctx, db.RecordComplainedParams(p))
	case domain.ReportRejected:
		n, err = q.RecordRejected(ctx, db.RecordRejectedParams(p))
	default:
		return false, fmt.Errorf("unknown report type %q", r.Type)
	}
	if err != nil {
		return false, err
	}
	countReport(r, n == 1)
	return n == 1, nil
}

// countReport counts a RecordReport that did not fail.
func countReport(r domain.ReportRecord, recorded bool) {
	deliveryReportsTotal.WithLabelValues(r.Project, r.Channel, r.Provider, string(r.Type), string(domain.ReportResultOf(recorded))).Inc()
}

func (h *History) RejectedPublications(ctx context.Context, f ports.RejectedFilter, limit int) ([]domain.RejectedPublication, error) {
	rows, err := h.pool.Query(ctx, `SELECT id, received_at, publication_id, reason, detail FROM rejected_publications
		WHERE project = $1 AND received_at >= $2 AND received_at < $3 AND (received_at, id) < ($4, $5)
		ORDER BY received_at DESC, id DESC LIMIT $6`, f.Project, f.From, f.To, f.After.ReceivedAt, f.After.ID, limit)
	if err != nil {
		return nil, err
	}
	var out []domain.RejectedPublication
	var r domain.RejectedPublication
	var id pgtype.UUID
	var detail []byte
	_, err = pgx.ForEachRow(rows, []any{&r.ID, &r.ReceivedAt, &id, &r.Reason, &detail}, func() error {
		r.Project, r.PublicationID, r.Errors = f.Project, nil, nil
		if id.Valid {
			u := uuid.UUID(id.Bytes)
			r.PublicationID = &u
		}
		if detail != nil {
			if err := json.Unmarshal(detail, &r.Errors); err != nil {
				return err
			}
		}
		out = append(out, r)
		return nil
	})
	return out, err
}

// partitionsLock is the advisory lock key of the partition job.
const partitionsLock = 0x6d64_7061_7274 // "mdpart"

// historyTables are the partitioned tables of the history.
var historyTables = []string{"publications", "deliveries", "attempts", "rejected_publications", "flow_runs"}

// ErrCreateGaveUp and ErrDropGaveUp are the partition job stopping, for a lock
// held past the 5 s lock_timeout; the next run tries again. A creation that
// gives up drops nothing.
var (
	ErrCreateGaveUp = errors.New("partition creation gave up waiting for a lock")
	ErrDropGaveUp   = errors.New("partition drop gave up waiting for a lock")
)

// RunPartitionJob makes, for every history table, the daily partitions (UTC)
// from today − retentionDays to today + domain.DaysAhead + 1, then drops the
// ones of the days before that window, under an advisory lock: with wait, a
// replica arriving later waits for the first; without, it skips while another
// holds it. After the partitions, only without wait (the hourly tick, not the
// boot), it releases the lock and deletes the idempotency_keys older than
// 24 h in batches (deleteStaleIdempotencyKeys). It returns how many
// partitions it created and dropped and how many keys it deleted. The day past
// domain.DaysAhead covers the hour after midnight UTC, before the next tick,
// when now + DaysAhead already falls on it.
func RunPartitionJob(ctx context.Context, pool *pgxpool.Pool, retentionDays int, now time.Time, wait bool) (created, dropped, deleted int, err error) {
	conn, err := pool.Acquire(ctx) // the lock is the session's: one connection for all of it
	if err != nil {
		return 0, 0, 0, err
	}
	defer conn.Release()
	if wait {
		_, err = conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, partitionsLock)
	} else {
		var locked bool
		if err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, partitionsLock).Scan(&locked); err == nil && !locked {
			return 0, 0, 0, nil // another replica is running it
		}
	}
	if err != nil {
		return 0, 0, 0, err
	}
	unlock := sync.OnceFunc(func() {
		if _, err := conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, partitionsLock); err != nil {
			// The lock dies with the session: Release destroys a closed connection
			// instead of pooling one that still holds it.
			conn.Conn().Close(context.WithoutCancel(ctx))
		}
	})
	defer unlock()
	today := now.UTC().Truncate(24 * time.Hour)
	first := today.AddDate(0, 0, -retentionDays)
	for day := first; !day.After(today.AddDate(0, 0, domain.DaysAhead+1)); day = day.AddDate(0, 0, 1) {
		for _, table := range historyTables {
			name := fmt.Sprintf("%s_p%s", table, day.Format("20060102"))
			var exists bool
			if err := conn.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&exists); err != nil {
				return created, dropped, 0, err
			}
			if exists {
				continue
			}
			err := underLockTimeout(ctx, conn, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s')`,
				name, table, day.Format("2006-01-02 15:04-07"), day.AddDate(0, 0, 1).Format("2006-01-02 15:04-07")), ErrCreateGaveUp, name)
			if err != nil {
				return created, dropped, 0, err
			}
			created++
		}
	}
	// ponytail: sem ANALYZE do pai; rodar ANALYZE ONLY no job se um plano ruim aparecer.
	for _, table := range historyTables {
		rows, _ := conn.Query(ctx, `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
			WHERE i.inhparent = $1::regclass`, table)
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return created, dropped, 0, err
		}
		for _, name := range names {
			day, err := time.Parse("20060102", strings.TrimPrefix(name, table+"_p"))
			if err != nil || !day.Before(first) {
				continue // not one of the job's, or inside the window
			}
			if err := underLockTimeout(ctx, conn, `DROP TABLE `+pgx.Identifier{name}.Sanitize(), ErrDropGaveUp, name); err != nil {
				return created, dropped, 0, err
			}
			dropped++
		}
	}
	if wait {
		return created, dropped, 0, nil
	}
	// A replica booting waits for the lock: it must not wait for a backlog of keys.
	// The batches go through the pool: a failed unlock has closed conn.
	unlock()
	deleted, err = deleteStaleIdempotencyKeys(ctx, pool, now.Add(-idempotencyKeyTTL))
	return created, dropped, deleted, err
}

// idempotencyKeysBatch is how many keys each commit of deleteStaleIdempotencyKeys deletes at most.
const idempotencyKeysBatch = 10_000

// deleteStaleIdempotencyKeys deletes the idempotency_keys created before
// cutoff, one commit per batch, until a batch deletes fewer than a full one:
// a day of keys is no long transaction holding back the vacuum of the other
// tables. The outer filter spares a key the INSERT took over after the
// subquery chose it. A failing batch stops it; the committed ones stay, and
// it returns how many they deleted.
func deleteStaleIdempotencyKeys(ctx context.Context, pool *pgxpool.Pool, cutoff time.Time) (int, error) {
	deleted := 0
	for {
		tag, err := pool.Exec(ctx, `DELETE FROM idempotency_keys WHERE (project, key) IN (
				SELECT project, key FROM idempotency_keys WHERE created_at < $1 ORDER BY created_at LIMIT $2)
			AND created_at < $1`, cutoff, idempotencyKeysBatch)
		if err != nil {
			return deleted, err
		}
		deleted += int(tag.RowsAffected())
		if tag.RowsAffected() < idempotencyKeysBatch {
			return deleted, nil
		}
	}
}

// underLockTimeout runs sql in its own transaction under the 5 s lock_timeout,
// so a long query on the parent table makes it give up instead of queueing the
// inserts behind it: gaveUp, with the partition's name.
func underLockTimeout(ctx context.Context, conn *pgxpool.Conn, sql string, gaveUp error, name string) error {
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		// SET LOCAL: the pooled connection goes back to the inserts without it.
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '5s'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, sql)
		return err
	})
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "55P03" {
		return fmt.Errorf("%w: %s", gaveUp, name)
	}
	return err
}

func pgUUID(u uuid.UUID) pgtype.UUID { return pgtype.UUID{Bytes: u, Valid: true} }

func pgUUIDs(us []uuid.UUID) []pgtype.UUID {
	out := make([]pgtype.UUID, len(us))
	for i, u := range us {
		out[i] = pgUUID(u)
	}
	return out
}

// text is s, or NULL for "".
func text(s string) pgtype.Text { return pgtype.Text{String: s, Valid: s != ""} }

func noNUL(s string) string { return strings.ReplaceAll(s, "\x00", "") }

// truncate cuts s to at most n bytes, on a rune boundary.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
