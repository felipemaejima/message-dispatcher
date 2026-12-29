package postgres

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/jackc/pgx/v5/pgxpool"
)

// idempotencyKeysOn returns the adapter on a fresh database with the Project acme.
func idempotencyKeysOn(t *testing.T) (*IdempotencyKeys, *pgxpool.Pool) {
	t.Helper()
	pool := migratedPool(t)
	if _, err := pool.Exec(context.Background(), `INSERT INTO projects (slug) VALUES ('acme')`); err != nil {
		t.Fatalf("erro criando o Project: %v", err)
	}
	return NewIdempotencyKeys(pool), pool
}

// request is a POST of acme with key and a body whose fingerprint is body, stamped now.
func request(key, body string) ports.IdempotencyKey {
	return ports.IdempotencyKey{Project: "acme", Key: key, Fingerprint: []byte(body), ID: uuid.New(),
		OccurredAt: time.Now().UTC().Truncate(time.Microsecond)}
}

func TestTwoAPIReplicasTakingTheSameNewKeyAtOncePublishOnlyOnce(t *testing.T) {
	keys, _ := idempotencyKeysOn(t)
	now := time.Now()
	for _, key := range []string{"k1", "k2", "k3", "k4", "k5"} {
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { _, _, _, errs[i] = keys.Take(context.Background(), request(key, "body"), now) })
		}
		wg.Wait()

		won := errs[0] == nil || errs[1] == nil
		inFlight := errors.Is(errs[0], domain.ErrIdempotencyKeyInFlight) || errors.Is(errs[1], domain.ErrIdempotencyKeyInFlight)
		if !won || !inFlight {
			t.Errorf("%s: %v, want one win and one in flight", key, errs)
		}
	}
}

func TestIntegratedSystemRepeatingAPostGetsTheStoredStampOnceTheLockIsFreeOrExpired(t *testing.T) {
	keys, _ := idempotencyKeysOn(t)
	ctx := context.Background()
	t0 := time.Now()
	first := request("order-42", "body")
	if _, _, replayed, err := keys.Take(ctx, first, t0); err != nil || replayed {
		t.Fatalf("primeira tomada: replayed %v, %v; quer a chave nova", replayed, err)
	}

	if _, _, _, err := keys.Take(ctx, request("order-42", "body"), t0.Add(29*time.Second)); !errors.Is(err, domain.ErrIdempotencyKeyInFlight) {
		t.Errorf("com a trava tomada: %v, quer em voo", err)
	}
	if _, _, _, err := keys.Take(ctx, request("order-42", "other body"), t0.Add(29*time.Second)); !errors.Is(err, domain.ErrIdempotencyKeyReused) {
		t.Errorf("com outro body: %v, quer reusada", err)
	}
	id, occurredAt, replayed, err := keys.Take(ctx, request("order-42", "body"), t0.Add(31*time.Second))
	if err != nil || !replayed || id != first.ID || occurredAt != first.OccurredAt {
		t.Errorf("com a trava vencida: %s at %s, replayed %v, %v; quer o carimbo guardado %s at %s", id, occurredAt, replayed, err, first.ID, first.OccurredAt)
	}

	if err := keys.Release(ctx, "acme", "order-42", t0.Add(31*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, replayed, err := keys.Take(ctx, request("order-42", "body"), t0.Add(32*time.Second)); err != nil || !replayed {
		t.Errorf("com a trava solta: replayed %v, %v; quer o replay", replayed, err)
	}
}

func TestIntegratedSystemWhosePostOutlivedItsLockDoesNotFreeTheLockARepetitionRetook(t *testing.T) {
	keys, _ := idempotencyKeysOn(t)
	ctx := context.Background()
	t0 := time.Now()
	keys.Take(ctx, request("order-42", "body"), t0)
	if _, _, replayed, err := keys.Take(ctx, request("order-42", "body"), t0.Add(31*time.Second)); err != nil || !replayed {
		t.Fatalf("retomada da trava vencida: replayed %v, %v", replayed, err)
	}

	if err := keys.Release(ctx, "acme", "order-42", t0); err != nil { // the first request ends past its 30 s
		t.Fatal(err)
	}

	if _, _, _, err := keys.Take(ctx, request("order-42", "body"), t0.Add(32*time.Second)); !errors.Is(err, domain.ErrIdempotencyKeyInFlight) {
		t.Errorf("com a trava da repetição: %v, quer em voo", err)
	}
}

func TestIntegratedSystemRepeatingAPostWhoseKeyTheJobDeletesMeanwhilePublishesItAnew(t *testing.T) {
	keys, pool := idempotencyKeysOn(t)
	ctx := context.Background()
	t0 := time.Now()
	keys.Take(ctx, request("order-42", "body"), t0)
	// The job deletes the row after the INSERT met it and before the lock reaches it.
	if _, err := pool.Exec(ctx, `
		CREATE FUNCTION vanish() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN DELETE FROM idempotency_keys WHERE project = OLD.project AND key = OLD.key; RETURN NULL; END $$;
		CREATE TRIGGER vanish BEFORE UPDATE ON idempotency_keys FOR EACH ROW EXECUTE FUNCTION vanish()`); err != nil {
		t.Fatal(err)
	}
	again := request("order-42", "body")

	id, _, replayed, err := keys.Take(ctx, again, t0.Add(31*time.Second))

	if err != nil || replayed || id != again.ID {
		t.Errorf("com a linha apagada: %s, replayed %v, %v; quer a chave nova com %s: ninguém está publicando", id, replayed, err, again.ID)
	}
}

func TestIntegratedSystemReusingAKeyAfter24HoursPublishesANewPublication(t *testing.T) {
	keys, _ := idempotencyKeysOn(t)
	ctx := context.Background()
	t0 := time.Now()
	keys.Take(ctx, request("order-42", "body"), t0)

	second := request("order-42", "other body")
	id, _, replayed, err := keys.Take(ctx, second, t0.Add(24*time.Hour+time.Second))

	if err != nil || replayed || id != second.ID {
		t.Fatalf("depois de 24 h: %s, replayed %v, %v; quer a chave nova com %s", id, replayed, err, second.ID)
	}
	keys.Release(ctx, "acme", "order-42", t0.Add(24*time.Hour+time.Second))
	if id, _, replayed, err := keys.Take(ctx, request("order-42", "other body"), t0.Add(24*time.Hour+2*time.Second)); err != nil || !replayed || id != second.ID {
		t.Errorf("replay da nova: %s, replayed %v, %v; quer %s", id, replayed, err, second.ID)
	}
}

func TestPartitionJobDeletesOnlyTheKeysOlderThan24Hours(t *testing.T) {
	keys, pool := idempotencyKeysOn(t)
	ctx := context.Background()
	now := time.Now()
	keys.Take(ctx, request("old", "body"), now.Add(-25*time.Hour))
	keys.Take(ctx, request("young", "body"), now.Add(-23*time.Hour))

	_, _, deleted, err := RunPartitionJob(ctx, pool, 2, now, true)

	if err != nil || deleted != 1 {
		t.Errorf("apagou %d (%v), quer 1", deleted, err)
	}
	if _, _, _, err := keys.Take(ctx, request("young", "other body"), now); !errors.Is(err, domain.ErrIdempotencyKeyReused) {
		t.Errorf("a chave de 23 h: %v, quer viva", err)
	}
}
