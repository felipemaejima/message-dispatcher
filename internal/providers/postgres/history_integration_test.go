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
func firstTouch(occurredAt time.Time) domain.HistoryBatch {
	pub := uuid.New()
	id := domain.DeliveryID("acme", pub, "", "e:u1", "email")
	at := time.Now().UTC().Truncate(time.Microsecond)
	return domain.HistoryBatch{
		Publication: &domain.PublicationRecord{Project: "acme", ID: pub, OccurredAt: occurredAt, Type: "direct_message", RecipientCount: 1, ReceivedAt: at},
		Deliveries: []domain.DeliveryRecord{{ID: id, OccurredAt: occurredAt, Project: "acme", PublicationID: pub, Channel: "email",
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

func TestTwoReplicasWithTheSamePublicationNeverTurnASentDeliveryIntoFailed(t *testing.T) {
	history, pool := historyOn(t)
	ctx := context.Background()
	first := firstTouch(time.Now().UTC().Truncate(time.Microsecond))
	history.Record(ctx, first)
	if err := history.Record(ctx, outcome(first, domain.StatusSent, "", domain.ResultSucceeded, "")); err != nil {
		t.Fatal(err)
	}

	if err := history.Record(ctx, outcome(first, domain.StatusFailed, domain.AttemptsExhausted, "transient", "down")); err != nil {
		t.Fatal(err)
	}

	var status, result string
	var duration int64
	pool.QueryRow(ctx, `SELECT d.status, a.result, a.duration_ms FROM deliveries d JOIN attempts a ON a.delivery_id = d.id`).Scan(&status, &result, &duration)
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

func TestProviderErrorIsKeptUpTo1KiB(t *testing.T) {
	history, pool := historyOn(t)
	ctx := context.Background()
	first := firstTouch(time.Now().UTC().Truncate(time.Microsecond))
	history.Record(ctx, first)

	history.Record(ctx, outcome(first, domain.StatusFailed, domain.ProviderRejected, "permanent", strings.Repeat("é", 1000)))

	var message string
	pool.QueryRow(ctx, `SELECT error FROM attempts`).Scan(&message)
	if len(message) != 1024 || message != strings.Repeat("é", 512) {
		t.Errorf("error com %d bytes, quer 1024", len(message))
	}
}

func TestProviderAnsweringWithANULStillGetsTheOutcomeRecorded(t *testing.T) {
	history, pool := historyOn(t)
	ctx := context.Background()
	first := firstTouch(time.Now().UTC().Truncate(time.Microsecond))
	history.Record(ctx, first)
	second := outcome(first, domain.StatusFailed, domain.ProviderRejected, "permanent", "bad\x00to")
	second.Attempts[0].ProviderCode = "x\x00y"

	if err := history.Record(ctx, second); err != nil {
		t.Fatalf("erro gravando: %v", err)
	}

	var message, code string
	pool.QueryRow(ctx, `SELECT error, provider_code FROM attempts`).Scan(&message, &code)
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

	var reason, detail, stored string
	pool.QueryRow(ctx, `SELECT reason, detail::text, publication_id::text FROM rejected_publications`).Scan(&reason, &detail, &stored)
	if err != nil || reason != "invalid" || detail != `[{"rule": "min", "field": "to"}]` || stored != id.String() {
		t.Errorf("gravou %s %s %v (%v), quer invalid com os erros e o id", reason, detail, stored, err)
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

	if err != nil || errAgain != nil || created != 4*(2+1+8) || again != 0 {
		t.Errorf("criou %d e depois %d (%v, %v), quer 44 e 0", created, again, err, errAgain)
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

	if err != nil || created != 4*3 || dropped != 4*6 {
		t.Errorf("criou %d e apagou %d (%v), quer 12 e 24", created, dropped, err)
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
	if names := partitionsOf(t, pool, "deliveries"); err != nil || created != 3 || dropped != 4 || names[0] != "deliveries_p20261219" || names[10] != "deliveries_p20261229" {
		t.Errorf("no tick seguinte criou %d e apagou %d (%v), partições %v, quer 3, 4 e de deliveries_p20261219 a deliveries_p20261229", created, dropped, err, names)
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
