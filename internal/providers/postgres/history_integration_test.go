package postgres

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
)

// historyOn returns the History adapter on a fresh database with the
// partitions of a 30-day retention around now.
func historyOn(t *testing.T) (*History, *pgxpool.Pool) {
	t.Helper()
	pool := migratedPool(t)
	if _, _, _, err := RunPartitionJob(context.Background(), pool, 30, time.Now(), true); err != nil {
		t.Fatalf("erro criando as partições: %v", err)
	}
	return NewHistory(pool), pool
}

// firstTouch is the first transaction of a Publication with one Delivery sending
// and its Attempt, occurred at occurredAt.
func firstTouch(occurredAt time.Time) domain.HistoryBatch { return firstTouchOf("acme", occurredAt) }

// firstTouchOf is firstTouch for project.
func firstTouchOf(project string, occurredAt time.Time) domain.HistoryBatch {
	pub := uuid.New()
	id := domain.DeliveryID(project, pub, "", "e:u1", "email")
	at := time.Now().UTC().Truncate(time.Microsecond)
	return domain.HistoryBatch{
		Publication: &domain.PublicationRecord{Project: project, ID: pub, OccurredAt: occurredAt, Type: "direct_message", RecipientCount: 1, ReceivedAt: at},
		Deliveries: []domain.DeliveryRecord{{ID: id, OccurredAt: occurredAt, Project: project, PublicationID: pub, Channel: "email",
			RecipientExternalID: "u1", Address: "a@b.com", Status: domain.StatusSending, AttemptCount: 1, At: at}},
		Attempts: []domain.AttemptRecord{{DeliveryID: id, OccurredAt: occurredAt, Number: 1, StartedAt: at, Result: domain.ResultSending, Provider: "fake"}},
	}
}

// outcome is the second transaction of first, with the Delivery status and the Attempt result.
func outcome(first domain.HistoryBatch, status domain.DeliveryStatus, reason domain.DeliveryReason, result domain.AttemptResult, message string) domain.HistoryBatch {
	d, a := first.Deliveries[0], first.Attempts[0]
	d.Status, d.Reason, a.Result, a.Error, a.Duration = status, reason, result, message, 120*time.Millisecond
	return domain.HistoryBatch{Deliveries: []domain.DeliveryRecord{d}, Attempts: []domain.AttemptRecord{a}}
}

// record is a Record the test needs to have gone through before it acts.
func record(t *testing.T, history *History, batch domain.HistoryBatch) {
	t.Helper()
	if err := history.Record(context.Background(), batch); err != nil {
		t.Fatalf("erro gravando: %v", err)
	}
}

func count(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatalf("contando %s: %v", table, err)
	}
	return n
}

func TestWorkerRedeliveringAPublicationWritesNoRowTwice(t *testing.T) {
	history, pool := historyOn(t)
	ctx := context.Background()
	first := firstTouch(time.Now().UTC().Truncate(time.Microsecond))

	for range 2 {
		if err := history.Record(ctx, first); err != nil {
			t.Fatalf("erro gravando: %v", err)
		}
	}

	for _, table := range []string{"publications", "deliveries", "attempts"} {
		if n := count(t, pool, table); n != 1 {
			t.Errorf("%s com %d linhas, quer 1", table, n)
		}
	}
	got, err := history.Deliveries(ctx, "acme", first.Publication.OccurredAt, []uuid.UUID{first.Deliveries[0].ID, uuid.New()})
	if want := (domain.DeliveryState{Status: domain.StatusSending, AttemptCount: 1}); err != nil || len(got) != 1 || got[first.Deliveries[0].ID] != want {
		t.Errorf("leu %v (%v), quer só a Delivery gravada, %v", got, err, want)
	}
	if got, _ := history.Deliveries(ctx, "acme", first.Publication.OccurredAt.Add(time.Microsecond), []uuid.UUID{first.Deliveries[0].ID}); len(got) != 0 {
		t.Errorf("leu %v com outro occurred_at, quer nada", got)
	}
}

// metricProject is a Project of its own, so a test reads the global counters
// of the history without the other tests' counts.
func metricProject() string { return "metrics-" + uuid.New().String() }

func deliveriesCount(project string, status domain.DeliveryStatus, reason domain.DeliveryReason) float64 {
	return testutil.ToFloat64(deliveriesTotal.WithLabelValues(project, "email", string(status), string(reason)))
}

func attemptsCount(project string, result domain.AttemptResult) float64 {
	return testutil.ToFloat64(attemptsTotal.WithLabelValues(project, "email", "fake", string(result)))
}

// histogram reads what o has observed.
func histogram(t *testing.T, o prometheus.Observer) *dto.Histogram {
	t.Helper()
	var m dto.Metric
	if err := o.(prometheus.Metric).Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetHistogram()
}

func TestOperatorSeesARedeliveredPublicationCountedOnce(t *testing.T) {
	history, _ := historyOn(t)
	ctx := context.Background()
	project := metricProject()
	first := firstTouchOf(project, time.Now().UTC().Truncate(time.Microsecond))
	second := outcome(first, domain.StatusSent, "", domain.ResultSucceeded, "")

	for _, batch := range []domain.HistoryBatch{first, first, second, second} {
		if err := history.Record(ctx, batch); err != nil {
			t.Fatalf("erro gravando: %v", err)
		}
	}

	if n := deliveriesCount(project, domain.StatusSending, ""); n != 1 {
		t.Errorf("deliveries sending %v, quer 1", n)
	}
	if n := deliveriesCount(project, domain.StatusSent, ""); n != 1 {
		t.Errorf("deliveries sent %v, quer 1", n)
	}
	if n := attemptsCount(project, domain.ResultSucceeded); n != 1 {
		t.Errorf("attempts succeeded %v, quer 1", n)
	}
	if n := attemptsCount(project, domain.ResultSending); n != 0 {
		t.Errorf("attempts sending %v, quer 0: só conta a que saiu de sending", n)
	}
	if h := histogram(t, attemptDuration.WithLabelValues(project, "email", "fake")); h.GetSampleCount() != 1 || h.GetSampleSum() != 0.12 {
		t.Errorf("attempt_duration com %d amostras somando %v, quer uma de 0.12 s", h.GetSampleCount(), h.GetSampleSum())
	}
}

func TestOperatorSeesNoFailureCountedOverADeliveryAlreadySent(t *testing.T) {
	history, _ := historyOn(t)
	ctx := context.Background()
	project := metricProject()
	first := firstTouchOf(project, time.Now().UTC().Truncate(time.Microsecond))
	record(t, history, first)
	record(t, history, outcome(first, domain.StatusSent, "", domain.ResultSucceeded, ""))

	if err := history.Record(ctx, outcome(first, domain.StatusFailed, domain.AttemptsExhausted, "transient", "down")); err != nil {
		t.Fatal(err)
	}

	if n := deliveriesCount(project, domain.StatusFailed, domain.AttemptsExhausted); n != 0 {
		t.Errorf("deliveries failed %v, quer 0", n)
	}
	if n := attemptsCount(project, "transient"); n != 0 {
		t.Errorf("attempts transient %v, quer 0", n)
	}
}

func TestOperatorSeesADeliveryBackFromRetryingCountedAsSendingAndACrashResendNot(t *testing.T) {
	history, _ := historyOn(t)
	ctx := context.Background()
	project := metricProject()
	first := firstTouchOf(project, time.Now().UTC().Truncate(time.Microsecond))
	record(t, history, first)
	record(t, history, outcome(first, domain.StatusRetrying, "", "transient", "down"))
	again := first // the next round: Attempt 2, back to sending
	again.Publication, again.Deliveries, again.Attempts = nil, slices.Clone(first.Deliveries), slices.Clone(first.Attempts)
	again.Deliveries[0].AttemptCount, again.Attempts[0].Number = 2, 2

	if err := history.Record(ctx, again); err != nil {
		t.Fatal(err)
	}
	if n := deliveriesCount(project, domain.StatusSending, ""); n != 2 {
		t.Errorf("deliveries sending %v depois da volta do retrying, quer 2", n)
	}
	if n := deliveriesCount(project, domain.StatusRetrying, ""); n != 1 {
		t.Errorf("deliveries retrying %v, quer 1", n)
	}

	crash := again // a crash left Attempt 2 in sending: the redelivery makes Attempt 3
	crash.Deliveries, crash.Attempts = slices.Clone(again.Deliveries), slices.Clone(again.Attempts)
	crash.Deliveries[0].AttemptCount, crash.Attempts[0].Number = 3, 3
	if err := history.Record(ctx, crash); err != nil {
		t.Fatal(err)
	}
	if n := deliveriesCount(project, domain.StatusSending, ""); n != 2 {
		t.Errorf("deliveries sending %v depois do reenvio após crash, quer 2", n)
	}
}

func TestOperatorSeesTheEndToEndLatencyOfASentDeliveryIncludingItsWaitForTheChannelsRateLimit(t *testing.T) {
	history, _ := historyOn(t)
	ctx := context.Background()
	project := metricProject()
	occurredAt := time.Now().UTC().Truncate(time.Second)
	first := firstTouchOf(project, occurredAt)
	first.Attempts[0].StartedAt = occurredAt // provisional: the Provider is called only after the bucket's wait
	record(t, history, first)
	second := outcome(first, domain.StatusSent, "", domain.ResultSucceeded, "")
	second.Attempts[0].StartedAt = occurredAt.Add(2 * time.Second) // the Delivery waited 2 s for the Channel's bucket

	if err := history.Record(ctx, second); err != nil {
		t.Fatal(err)
	}

	// The corrected started_at, 2 s after occurred_at, plus the 120 ms of the Attempt.
	if h := histogram(t, deliveryLatency.WithLabelValues(project, "email")); h.GetSampleCount() != 1 || h.GetSampleSum() != 2.12 {
		t.Errorf("delivery_latency com %d amostras somando %v, quer uma de 2.12 s", h.GetSampleCount(), h.GetSampleSum())
	}
}

func TestOperatorSeesTheSizeAndDurationOfEachRecord(t *testing.T) {
	history, _ := historyOn(t)
	first := firstTouchOf(metricProject(), time.Now().UTC().Truncate(time.Microsecond))
	size, write := histogram(t, historyBatchSize), histogram(t, historyWrite)

	if err := history.Record(context.Background(), first); err != nil {
		t.Fatal(err)
	}

	after := histogram(t, historyBatchSize)
	if n, sum := after.GetSampleCount()-size.GetSampleCount(), after.GetSampleSum()-size.GetSampleSum(); n != 1 || sum != 1 {
		t.Errorf("history_batch_size ganhou %d amostras somando %v, quer uma de 1 Delivery", n, sum)
	}
	if after := histogram(t, historyWrite); after.GetSampleCount()-write.GetSampleCount() != 1 || after.GetSampleSum() <= write.GetSampleSum() {
		t.Errorf("history_write_seconds ganhou %d amostras, quer uma com duração", after.GetSampleCount()-write.GetSampleCount())
	}
}

func TestOperatorSeesNothingCountedForARecordThatFails(t *testing.T) {
	history, _ := historyOn(t)
	project := metricProject()
	first := firstTouchOf(project, time.Now().UTC().Truncate(time.Microsecond))
	first.Attempts[0].Result, first.Attempts[0].Duration = domain.ResultSucceeded, time.Second
	first.Attempts[0].OccurredAt = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC) // no partition for it
	size, write := histogram(t, historyBatchSize), histogram(t, historyWrite)

	if err := history.Record(context.Background(), first); err == nil {
		t.Fatal("gravou sem partição para a Attempt, quer erro")
	}

	if n := deliveriesCount(project, domain.StatusSending, ""); n != 0 {
		t.Errorf("deliveries sending %v, quer 0", n)
	}
	if n := attemptsCount(project, domain.ResultSucceeded); n != 0 {
		t.Errorf("attempts succeeded %v, quer 0", n)
	}
	if n := histogram(t, historyBatchSize).GetSampleCount() - size.GetSampleCount(); n != 0 {
		t.Errorf("history_batch_size ganhou %d amostras, quer 0", n)
	}
	if n := histogram(t, historyWrite).GetSampleCount() - write.GetSampleCount(); n != 0 {
		t.Errorf("history_write_seconds ganhou %d amostras, quer 0", n)
	}
}

func TestTwoReplicasWithTheSamePublicationNeverTurnASentDeliveryIntoFailed(t *testing.T) {
	history, pool := historyOn(t)
	ctx := context.Background()
	first := firstTouch(time.Now().UTC().Truncate(time.Microsecond))
	record(t, history, first)
	if err := history.Record(ctx, outcome(first, domain.StatusSent, "", domain.ResultSucceeded, "")); err != nil {
		t.Fatal(err)
	}

	if err := history.Record(ctx, outcome(first, domain.StatusFailed, domain.AttemptsExhausted, "transient", "down")); err != nil {
		t.Fatal(err)
	}

	var status, result string
	var duration int64
	if err := pool.QueryRow(ctx, `SELECT d.status, a.result, a.duration_ms FROM deliveries d JOIN attempts a ON a.delivery_id = d.id`).Scan(&status, &result, &duration); err != nil {
		t.Fatal(err)
	}
	if status != "sent" || result != "succeeded" || duration != 120 {
		t.Errorf("delivery %s, attempt %s em %d ms, quer sent e succeeded em 120 ms", status, result, duration)
	}
}

func TestWorkerRecordingAPublicationWritesTheWholeTreeOrNothing(t *testing.T) {
	history, pool := historyOn(t)
	ctx := context.Background()
	first := firstTouch(time.Now().UTC().Truncate(time.Microsecond))
	first.Attempts[0].OccurredAt = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC) // no partition for it

	if err := history.Record(ctx, first); err == nil {
		t.Fatal("gravou sem partição para a Attempt, quer erro")
	}

	for _, table := range []string{"publications", "deliveries", "attempts"} {
		if n := count(t, pool, table); n != 0 {
			t.Errorf("%s com %d linhas, quer 0", table, n)
		}
	}
}

func TestWorkerRecordingAnOccurredAtWithoutPartitionFailsWithoutWriting(t *testing.T) {
	history, pool := historyOn(t)

	if err := history.Record(context.Background(), firstTouch(time.Now().AddDate(0, 0, 9))); err == nil {
		t.Fatal("gravou 9 dias à frente, quer erro")
	}

	if n := count(t, pool, "publications") + count(t, pool, "deliveries"); n != 0 {
		t.Errorf("%d linhas gravadas, quer 0", n)
	}
}

func TestWorkerPausesWhenPostgresIsGoneButNotWhenItRefusesTheData(t *testing.T) {
	history, pool := historyOn(t)
	ctx := context.Background()

	err := history.Record(ctx, firstTouch(time.Now().AddDate(0, 0, 9))) // no partition for it
	if err == nil || errors.Is(err, ports.ErrPostgresTransient) {
		t.Errorf("gravou sem partição: %v, quer um erro de dados, sem o sentinela", err)
	}

	pool.Close() // closeOnce: o Cleanup não o fecha de novo
	if _, err := history.Deliveries(ctx, "acme", time.Now(), []uuid.UUID{uuid.New()}); !errors.Is(err, ports.ErrPostgresTransient) {
		t.Errorf("leu com o pool fechado: %v, quer o sentinela", err)
	}
}

func TestProjectSeesTheAttemptStartedWhenTheProviderWasCalledNotWhenItWasRecorded(t *testing.T) {
	history, pool := historyOn(t)
	ctx := context.Background()
	first := firstTouch(time.Now().UTC().Truncate(time.Microsecond))
	if err := history.Record(ctx, first); err != nil {
		t.Fatal(err)
	}
	second := outcome(first, domain.StatusSent, "", domain.ResultSucceeded, "")
	called := first.Attempts[0].StartedAt.Add(4 * time.Second) // the Delivery waited 4 s for the Channel's bucket
	second.Attempts[0].StartedAt = called

	if err := history.Record(ctx, second); err != nil {
		t.Fatal(err)
	}

	var started time.Time
	var ms int64
	if err := pool.QueryRow(ctx, `SELECT started_at, duration_ms FROM attempts`).Scan(&started, &ms); err != nil {
		t.Fatal(err)
	}
	if !started.Equal(called) || ms != 120 {
		t.Errorf("started_at %v e duration_ms %d, quer %v e 120", started, ms, called)
	}
}

func TestProviderErrorIsKeptUpTo1KiB(t *testing.T) {
	history, pool := historyOn(t)
	ctx := context.Background()
	first := firstTouch(time.Now().UTC().Truncate(time.Microsecond))
	record(t, history, first)

	record(t, history, outcome(first, domain.StatusFailed, domain.ProviderRejected, "permanent", strings.Repeat("é", 1000)))

	var message string
	if err := pool.QueryRow(ctx, `SELECT error FROM attempts`).Scan(&message); err != nil {
		t.Fatal(err)
	}
	if len(message) != 1024 || message != strings.Repeat("é", 512) {
		t.Errorf("error com %d bytes, quer 1024", len(message))
	}
}

func TestProviderAnsweringWithANULStillGetsTheOutcomeRecorded(t *testing.T) {
	history, pool := historyOn(t)
	ctx := context.Background()
	first := firstTouch(time.Now().UTC().Truncate(time.Microsecond))
	record(t, history, first)
	second := outcome(first, domain.StatusFailed, domain.ProviderRejected, "permanent", "bad\x00to")
	second.Attempts[0].ProviderCode = "x\x00y"

	if err := history.Record(ctx, second); err != nil {
		t.Fatalf("erro gravando: %v", err)
	}

	var message, code string
	if err := pool.QueryRow(ctx, `SELECT error, provider_code FROM attempts`).Scan(&message, &code); err != nil {
		t.Fatal(err)
	}
	if message != "badto" || code != "xy" {
		t.Errorf("gravou %q %q, quer sem o NUL", message, code)
	}
}

func TestWorkerRejectingAPublicationStoresTheReasonAndErrorsWithoutTheBody(t *testing.T) {
	history, pool := historyOn(t)
	ctx := context.Background()
	id := uuid.New()

	err := history.Reject(ctx, domain.RejectedPublication{Project: "acme", ReceivedAt: time.Now(), PublicationID: &id,
		Reason: domain.ReasonInvalid, Errors: domain.FieldErrors{{Field: "to", Rule: "min"}}})
	if err != nil {
		t.Fatal(err)
	}

	var reason, detail, stored string
	if err := pool.QueryRow(ctx, `SELECT reason, detail::text, publication_id::text FROM rejected_publications`).Scan(&reason, &detail, &stored); err != nil {
		t.Fatal(err)
	}
	if reason != "invalid" || detail != `[{"rule": "min", "field": "to"}]` || stored != id.String() {
		t.Errorf("gravou %s %s %v, quer invalid com os erros e o id", reason, detail, stored)
	}
	if err := history.Reject(ctx, domain.RejectedPublication{Project: "acme", ReceivedAt: time.Now(), Reason: domain.ReasonOutOfWindow}); err != nil {
		t.Errorf("rejeição sem id nem erros: %v", err)
	}
}

func TestReplicasBootingCreateEachPartitionOfTheWindowOnce(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 23, 59, 0, 0, time.FixedZone("BRT", -3*3600)) // already the 28th in UTC

	created, _, _, err := RunPartitionJob(ctx, pool, 2, now, true)
	again, _, _, errAgain := RunPartitionJob(ctx, pool, 2, now, true)

	if err != nil || errAgain != nil || created != 5*(2+1+8) || again != 0 {
		t.Errorf("criou %d e depois %d (%v, %v), quer 55 e 0", created, again, err, errAgain)
	}
	// today + 8: one day past the 7 accepted, for the hour after midnight UTC.
	if names := partitionsOf(t, pool, "deliveries"); len(names) != 11 || names[0] != "deliveries_p20261226" || names[10] != "deliveries_p20270105" {
		t.Errorf("partições %v, quer de deliveries_p20261226 a deliveries_p20270105", names)
	}
}

// partitionsOf lists the partitions of table, by name.
func partitionsOf(t *testing.T, pool *pgxpool.Pool, table string) []string {
	t.Helper()
	rows, _ := pool.Query(context.Background(), `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		JOIN pg_class p ON p.oid = i.inhparent WHERE p.relname = $1 ORDER BY 1`, table)
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("erro listando as partições de %s: %v", table, err)
	}
	return names
}

func TestHourlyTickDropsOnlyThePartitionsBeforeTheRetentionWindow(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	boot := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	RunPartitionJob(ctx, pool, 5, boot, true) // 2026-12-15 to 2026-12-28

	created, dropped, _, err := RunPartitionJob(ctx, pool, 2, boot.AddDate(0, 0, 3), false) // window 2026-12-21 to 2026-12-31

	if err != nil || created != 5*3 || dropped != 5*6 {
		t.Errorf("criou %d e apagou %d (%v), quer 15 e 30", created, dropped, err)
	}
	for _, table := range historyTables {
		names := partitionsOf(t, pool, table)
		if len(names) != 11 || names[0] != table+"_p20261221" || names[10] != table+"_p20261231" {
			t.Errorf("partições %v, quer de %s_p20261221 a %s_p20261231", names, table, table)
		}
	}
}

func TestHourlyTickSkipsWhileAnotherReplicaRunsTheJob(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	other, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("erro pegando a conexão da outra réplica: %v", err)
	}
	defer other.Release()
	other.Exec(ctx, `SELECT pg_advisory_lock($1)`, partitionsLock)
	defer other.Exec(ctx, `SELECT pg_advisory_unlock($1)`, partitionsLock)

	created, dropped, _, err := RunPartitionJob(ctx, pool, 2, time.Now(), false)

	if err != nil || created != 0 || dropped != 0 || len(partitionsOf(t, pool, "publications")) != 0 {
		t.Errorf("criou %d e apagou %d (%v) com o lock da outra réplica, quer pular o tick", created, dropped, err)
	}
}

func TestHourlyTickGivesUpDroppingWhileAQueryHoldsTheTableAndTheNextOneDrops(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	boot := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	RunPartitionJob(ctx, pool, 5, boot, true) // 2026-12-15 to 2026-12-28; the tick, with 2 days, creates nothing
	query, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("erro abrindo a consulta longa: %v", err)
	}
	query.Exec(ctx, `LOCK TABLE deliveries IN ACCESS SHARE MODE`)

	_, _, _, err = RunPartitionJob(ctx, pool, 2, boot, false)

	if !errors.Is(err, ErrDropGaveUp) || len(partitionsOf(t, pool, "deliveries")) != 14 {
		t.Errorf("com a consulta segurando deliveries: %v e %d partições, quer ErrDropGaveUp e as 14", err, len(partitionsOf(t, pool, "deliveries")))
	}
	query.Rollback(ctx)
	if _, dropped, _, err := RunPartitionJob(ctx, pool, 2, boot, false); err != nil || len(partitionsOf(t, pool, "deliveries")) != 11 {
		t.Errorf("no tick seguinte apagou %d (%v), quer as 3 de deliveries e as de attempts e rejected_publications", dropped, err)
	}
}

func TestHourlyTickGivesUpCreatingWhileAQueryHoldsTheTableAndTheNextOneCreates(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	boot := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	RunPartitionJob(ctx, pool, 2, boot, true) // 2026-12-18 to 2026-12-28
	query, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("erro abrindo a consulta longa: %v", err)
	}
	query.Exec(ctx, `LOCK TABLE deliveries IN ACCESS SHARE MODE`)

	created, dropped, _, err := RunPartitionJob(ctx, pool, 2, boot.AddDate(0, 0, 1), false) // wants 2026-12-29, drops 2026-12-18

	if !errors.Is(err, ErrCreateGaveUp) || created != 1 || dropped != 0 || len(partitionsOf(t, pool, "deliveries")) != 11 {
		t.Errorf("com a consulta segurando deliveries: %v, criou %d e apagou %d, quer ErrCreateGaveUp, só publications_p20261229 e nada apagado",
			err, created, dropped)
	}
	query.Rollback(ctx)
	created, dropped, _, err = RunPartitionJob(ctx, pool, 2, boot.AddDate(0, 0, 1), false)
	if names := partitionsOf(t, pool, "deliveries"); err != nil || created != 4 || dropped != 5 || names[0] != "deliveries_p20261219" || names[10] != "deliveries_p20261229" {
		t.Errorf("no tick seguinte criou %d e apagou %d (%v), partições %v, quer 4, 5 e de deliveries_p20261219 a deliveries_p20261229", created, dropped, err, names)
	}
}

func TestIntegratedSystemWalksTheRejectionsOfItsProjectNewestFirst(t *testing.T) {
	history, _ := historyOn(t)
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Microsecond)
	id := uuid.New()
	for _, r := range []domain.RejectedPublication{ // ids 1..6, in this order
		{Project: "acme", ReceivedAt: at.Add(-time.Hour), Reason: domain.ReasonOutOfWindow}, // before from
		{Project: "acme", ReceivedAt: at.Add(-time.Minute), PublicationID: &id, Reason: domain.ReasonInvalid,
			Errors: domain.FieldErrors{{Field: "to", Rule: "min"}}},
		{Project: "globex", ReceivedAt: at, Reason: domain.ReasonUnknownType},
		{Project: "acme", ReceivedAt: at, Reason: domain.ReasonUnknownType},
		{Project: "acme", ReceivedAt: at, Reason: domain.ReasonUnknownType},
		{Project: "acme", ReceivedAt: at, Reason: domain.ReasonUnsupportedVersion},
	} {
		if err := history.Reject(ctx, r); err != nil {
			t.Fatalf("erro gravando: %v", err)
		}
	}

	f := ports.RejectedFilter{Project: "acme", From: at.Add(-30 * time.Minute), To: at.Add(time.Second)}
	f.After = ports.RejectedPosition{ReceivedAt: f.To, ID: math.MaxInt64}
	var walked []domain.RejectedPublication
	for range 10 {
		page, err := history.RejectedPublications(ctx, f, 2)
		if err != nil {
			t.Fatalf("erro lendo: %v", err)
		}
		walked = append(walked, page...)
		if len(page) < 2 {
			break
		}
		last := page[len(page)-1]
		f.After = ports.RejectedPosition{ReceivedAt: last.ReceivedAt, ID: last.ID}
	}

	var ids []int64
	for _, r := range walked {
		ids = append(ids, r.ID)
	}
	if want := []int64{6, 5, 4, 2}; !slices.Equal(ids, want) {
		t.Fatalf("percorreu %v, quer %v", ids, want)
	}
	want := domain.RejectedPublication{ID: 2, Project: "acme", ReceivedAt: at.Add(-time.Minute), PublicationID: &id,
		Reason: domain.ReasonInvalid, Errors: domain.FieldErrors{{Field: "to", Rule: "min"}}}
	if got := walked[3]; !got.ReceivedAt.Equal(want.ReceivedAt) || got.Project != "acme" || *got.PublicationID != id ||
		got.Reason != want.Reason || !slices.Equal(got.Errors, want.Errors) {
		t.Errorf("leu %+v, quer %+v", got, want)
	}
	if walked[0].PublicationID != nil || walked[0].Errors != nil {
		t.Errorf("leu %+v, quer sem id nem erros", walked[0])
	}
}

func TestSystemPublishingAFieldNameWithANULStillGetsTheRejectionRecorded(t *testing.T) {
	history, pool := historyOn(t)

	err := history.Reject(context.Background(), domain.RejectedPublication{Project: "acme", ReceivedAt: time.Now(),
		Reason: domain.ReasonInvalid, Errors: domain.FieldErrors{{Field: "content.a\x00b", Rule: "pattern"}}})

	if err != nil || count(t, pool, "rejected_publications") != 1 {
		t.Errorf("erro %v, quer a rejeição gravada", err)
	}
}

func TestAFlowRunMovesFromBlockedToExpandedButNeverBackAndIsCountedEachTime(t *testing.T) {
	history, _ := historyOn(t)
	ctx := context.Background()
	project := metricProject()
	pub, at := uuid.New(), time.Now().UTC().Truncate(time.Microsecond)
	run := func(status domain.FlowRunStatus, version int, missing []string, count int) domain.FlowRun {
		r := domain.FlowRun{ID: domain.FlowRunID(project, pub, 42), OccurredAt: at, Project: project, PublicationID: pub,
			Flow: domain.FlowRef{ID: 42, Key: "receipts"}, Template: domain.TemplateRef{Key: "receipt", Version: version},
			Status: status, Missing: missing, RecipientCount: count, At: at}
		if status == domain.FlowRunBlocked {
			r.Reason = domain.FlowRunMissingData
		}
		return r
	}
	read := func() domain.FlowRun {
		t.Helper()
		p, err := history.Publication(ctx, project, pub, nil)
		if err != nil || p.Name != "order.paid" || p.Type != "event" || len(p.FlowRuns) != 1 {
			t.Fatalf("Publication %+v (%v), quer o Event order.paid com um Flow run", p, err)
		}
		return p.FlowRuns[0]
	}
	publication := &domain.PublicationRecord{Project: project, ID: pub, OccurredAt: at, Type: "event", Name: "order.paid", RecipientCount: 0, ReceivedAt: at}

	if err := history.Record(ctx, domain.HistoryBatch{Publication: publication, FlowRuns: []domain.FlowRun{run(domain.FlowRunBlocked, 1, []string{"data.z", "data.a"}, 0)}}); err != nil {
		t.Fatal(err)
	}
	if r := read(); r.Status != domain.FlowRunBlocked || r.Reason != "missing_data" || !slices.Equal(r.Missing, []string{"data.z", "data.a"}) || r.RecipientCount != 0 {
		t.Errorf("Flow run %+v, quer blocked com os caminhos na ordem", r)
	}
	if err := history.Record(ctx, domain.HistoryBatch{FlowRuns: []domain.FlowRun{run(domain.FlowRunExpanded, 2, nil, 5)}}); err != nil {
		t.Fatal(err)
	}
	for _, again := range []domain.FlowRun{run(domain.FlowRunBlocked, 3, []string{"data.a"}, 0), run(domain.FlowRunExpanded, 3, nil, 9)} {
		if err := history.Record(ctx, domain.HistoryBatch{FlowRuns: []domain.FlowRun{again}}); err != nil {
			t.Fatal(err)
		}
	}

	if r := read(); r.Status != domain.FlowRunExpanded || r.Template.Version != 2 || r.Missing != nil || r.Reason != "" || r.RecipientCount != 5 {
		t.Errorf("Flow run %+v, quer o expanded da versão 2 com 5, intocado depois", r)
	}
	for status, want := range map[string]float64{"blocked": 1, "expanded": 1} {
		if n := testutil.ToFloat64(flowRunsTotal.WithLabelValues(project, status)); n != want {
			t.Errorf("flow_runs_total %s %v, quer %v", status, n, want)
		}
	}
}

func TestProviderReportingADeliveryHasTheFirstReportOfEachTypeWinWithoutChangingItsStatus(t *testing.T) {
	history, _ := historyOn(t)
	ctx := context.Background()
	project := metricProject()
	occurredAt := time.Now().UTC().Truncate(time.Microsecond)
	first := firstTouchOf(project, occurredAt)
	for _, batch := range []domain.HistoryBatch{first, outcome(first, domain.StatusSent, "", domain.ResultSucceeded, "")} {
		if err := history.Record(ctx, batch); err != nil {
			t.Fatalf("erro gravando: %v", err)
		}
	}
	id := first.Deliveries[0].ID
	before, err := history.Delivery(ctx, project, id, &occurredAt)
	if err != nil {
		t.Fatal(err)
	}
	deliveredAt := time.Date(2026, 12, 27, 14, 3, 5, 123000000, time.UTC)
	report := domain.ReportRecord{Project: project, Channel: "email", Provider: "resend", DeliveryID: id, OccurredAt: occurredAt,
		Type: domain.ReportDelivered, ReportedAt: deliveredAt}
	with := func(change func(r *domain.ReportRecord)) domain.ReportRecord {
		r := report
		change(&r)
		return r
	}

	for _, tc := range []struct {
		name   string
		report domain.ReportRecord
		want   bool
	}{
		{"o primeiro", report, true},
		{"o segundo delivered", with(func(r *domain.ReportRecord) { r.ReportedAt = deliveredAt.Add(time.Hour) }), false},
		{"outro project", with(func(r *domain.ReportRecord) { r.Project = "globex" }), false},
		{"outro channel", with(func(r *domain.ReportRecord) { r.Channel = "sms" }), false},
		{"occurred_at sem partição", with(func(r *domain.ReportRecord) { r.OccurredAt = occurredAt.AddDate(-1, 0, 0) }), false},
		{"um bounced", with(func(r *domain.ReportRecord) {
			r.Type, r.ReportedAt = domain.ReportBounced, deliveredAt.Add(time.Minute)
		}), true},
	} {
		if recorded, err := history.RecordReport(ctx, tc.report); err != nil || recorded != tc.want {
			t.Errorf("%s: recorded %v (%v), quer %v", tc.name, recorded, err, tc.want)
		}
	}

	after, err := history.Delivery(ctx, project, id, &occurredAt)
	if err != nil {
		t.Fatal(err)
	}
	want := domain.Reports{DeliveredAt: deliveredAt, BouncedAt: deliveredAt.Add(time.Minute)}
	if !after.Reports.DeliveredAt.Equal(want.DeliveredAt) || !after.Reports.BouncedAt.Equal(want.BouncedAt) ||
		!after.Reports.ComplainedAt.IsZero() || !after.Reports.RejectedAt.IsZero() {
		t.Errorf("reports %+v, quer %+v", after.Reports, want)
	}
	if after.Status != domain.StatusSent || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("status %s e updated_at %v, quer sent e %v: o report não muda nenhum dos dois", after.Status, after.UpdatedAt, before.UpdatedAt)
	}
	if n := reportsCount(project, domain.ReportDelivered, domain.ReportRecorded); n != 1 {
		t.Errorf("delivered recorded %v, quer 1", n)
	}
	if n := reportsCount(project, domain.ReportDelivered, domain.ReportIgnored); n != 2 {
		t.Errorf("delivered ignored %v, quer 2: o segundo e o sem partição", n)
	}
	if n := reportsCount(project, domain.ReportBounced, domain.ReportRecorded); n != 1 {
		t.Errorf("bounced recorded %v, quer 1", n)
	}
}
