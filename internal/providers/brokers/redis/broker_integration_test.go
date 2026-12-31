package redis

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/brokers/metrics"
	"github.com/prometheus/client_golang/prometheus/testutil"
	goredis "github.com/redis/go-redis/v9"
)

// minDelay and maxDelay are the short delays the tests pass to Dial: room for retry(attempt, 3).
const (
	minDelay = time.Second
	maxDelay = 4 * time.Second
)

// brokerOn dials a Broker on a queue of its own, fresh, with the production
// reclaim, and returns it with a client to look at the streams.
func brokerOn(t *testing.T) (*Broker, *goredis.Client, string) {
	t.Helper()
	client, queue := redisOn(t)
	return dialOn(t, queue, ClaimMinIdle, HeartbeatInterval), client, queue
}

// dialOn dials a Broker on queue with claimMinIdle and heartbeat.
func dialOn(t *testing.T, queue string, claimMinIdle, heartbeat time.Duration) *Broker {
	t.Helper()
	b, err := Dial(context.Background(), os.Getenv("REDIS_URL"), queue, minDelay, maxDelay, claimMinIdle, heartbeat)
	if err != nil {
		t.Fatalf("erro no Dial: %v", err)
	}
	b.block = 100 * time.Millisecond // a stop waits out the read
	t.Cleanup(func() { b.Close() })
	return b
}

// redisOn is a client on REDIS_URL and a queue name of the test's own, whose
// keys it deletes at the end.
func redisOn(t *testing.T) (*goredis.Client, string) {
	t.Helper()
	if testing.Short() {
		t.Skip("integracao: exige Redis no ar")
	}
	url := os.Getenv("REDIS_URL")
	if url == "" {
		t.Skip("integracao: sem REDIS_URL no ambiente")
	}
	opt, err := goredis.ParseURL(url)
	if err != nil {
		t.Fatalf("REDIS_URL: %v", err)
	}
	client := goredis.NewClient(opt)
	queue := fmt.Sprintf("test.%s.%d", t.Name(), time.Now().UnixNano())
	t.Cleanup(func() {
		client.Del(context.Background(), queue, queue+".bulk", queue+".dead", queue+".delayed", queue+".bulk.delayed")
		client.Close()
	})
	return client, queue
}

// bodies are the body fields of the entries in stream, oldest first.
func bodies(t *testing.T, client *goredis.Client, stream string) []string {
	t.Helper()
	entries, err := client.XRange(context.Background(), stream, "-", "+").Result()
	if err != nil {
		t.Fatalf("XRANGE %s: %v", stream, err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, fmt.Sprint(e.Values["body"]))
	}
	return got
}

func TestAPIPublishingToAStreamThatDoesNotExistGetsAnErrorAndCreatesNothing(t *testing.T) {
	b, client, queue := brokerOn(t)
	client.Del(context.Background(), queue)

	err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{"version":2}`))

	if err == nil {
		t.Fatal("publish num stream inexistente voltou nil, want erro")
	}
	if n := client.Exists(context.Background(), queue).Val(); n != 0 {
		t.Errorf("o publish criou o stream %s", queue)
	}
}

func TestAPIPublishingPutsEachQueueOnItsOwnStreamWithTheBodyField(t *testing.T) {
	b, client, queue := brokerOn(t)

	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{"id":"default"}`)); err != nil {
		t.Fatalf("erro no publish da fila normal: %v", err)
	}
	if err := b.Publish(context.Background(), domain.QueueBulk, []byte(`{"id":"bulk"}`)); err != nil {
		t.Fatalf("erro no publish da bulk: %v", err)
	}

	if got := bodies(t, client, queue); len(got) != 1 || got[0] != `{"id":"default"}` {
		t.Errorf("stream %s: %q, want só a mensagem da fila normal", queue, got)
	}
	if got := bodies(t, client, queue+".bulk"); len(got) != 1 || got[0] != `{"id":"bulk"}` {
		t.Errorf("stream %s.bulk: %q, want só a mensagem da bulk", queue, got)
	}
}

func TestServeAndWorkDeclaringTheTopologyBothGetOneDispatcherGroupPerStream(t *testing.T) {
	_, client, queue := brokerOn(t)

	again, err := Dial(context.Background(), os.Getenv("REDIS_URL"), queue, minDelay, maxDelay, ClaimMinIdle, HeartbeatInterval)
	if err != nil {
		t.Fatalf("o segundo Dial falhou: %v", err)
	}
	defer again.Close()

	for _, stream := range []string{queue, queue + ".bulk"} {
		groups, err := client.XInfoGroups(context.Background(), stream).Result()
		if err != nil || len(groups) != 1 || groups[0].Name != "dispatcher" {
			t.Errorf("stream %s: grupos %+v (%v), want só dispatcher", stream, groups, err)
		}
	}
}

func TestSystemPublishingBeforeTheWorkerEverRanHasItsEntryReadByTheGroup(t *testing.T) {
	client, queue := redisOn(t)
	ctx := context.Background()
	if err := client.XAdd(ctx, &goredis.XAddArgs{Stream: queue, Values: []string{"body", `{"early":true}`}}).Err(); err != nil {
		t.Fatalf("XADD: %v", err)
	}

	b, err := Dial(ctx, os.Getenv("REDIS_URL"), queue, minDelay, maxDelay, ClaimMinIdle, HeartbeatInterval)
	if err != nil {
		t.Fatalf("erro no Dial: %v", err)
	}
	defer b.Close()

	read, err := client.XReadGroup(ctx, &goredis.XReadGroupArgs{Group: "dispatcher", Consumer: "test", Streams: []string{queue, ">"}, Count: 10, Block: -1}).Result()
	if err != nil || len(read) != 1 || len(read[0].Messages) != 1 || read[0].Messages[0].Values["body"] != `{"early":true}` {
		t.Errorf("leitura do grupo: %+v (%v), want a entrada publicada antes do grupo", read, err)
	}
}

func TestServeProbingTheBrokerGetsNilWithRedisUp(t *testing.T) {
	b, _, _ := brokerOn(t)

	if err := b.Ping(context.Background()); err != nil {
		t.Errorf("Ping: %v", err)
	}
}

func TestAPIPublishingWhileRedisTakesOver3sStillGetsTheConfirmWithinItsFiveSeconds(t *testing.T) {
	b, client, queue := brokerOn(t)
	// The write waits out the pause, as it would a slow fsync.
	if err := client.ClientPause(context.Background(), 3500*time.Millisecond).Err(); err != nil {
		t.Fatalf("CLIENT PAUSE: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := b.Publish(ctx, domain.QueueDefault, []byte(`{"slow":true}`)); err != nil {
		t.Fatalf("publish com 5 s de prazo falhou numa espera de 3,5 s: %v", err)
	}
	if got := bodies(t, client, queue); len(got) != 1 {
		t.Errorf("stream %s: %q, want a mensagem", queue, got)
	}
}

// consuming runs b.Consume with handler until the returned stop is called,
// which returns Consume's result.
func consuming(t *testing.T, b *Broker, handler func(context.Context, []byte) domain.Outcome) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.Consume(ctx, handler) }()
	return func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("Consume não voltou após o cancelamento")
			return nil
		}
	}
}

// eventually polls cond every 50 ms until it holds or 10 s pass.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("depois de 10 s: %s", what)
		}
	}
}

// pending is how many entries of stream the group has handed out without an outcome.
func pending(t *testing.T, client *goredis.Client, stream string) int64 {
	t.Helper()
	p, err := client.XPending(context.Background(), stream, "dispatcher").Result()
	if err != nil {
		t.Fatalf("XPENDING %s: %v", stream, err)
	}
	return p.Count
}

func TestWorkerAckingAMessageLeavesTheStreamAndThePELEmpty(t *testing.T) {
	b, client, queue := brokerOn(t)
	handled := make(chan string, 1)
	stop := consuming(t, b, func(_ context.Context, body []byte) domain.Outcome {
		handled <- string(body)
		return domain.Ack
	})

	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{"id":"1"}`)); err != nil {
		t.Fatal(err)
	}

	select {
	case body := <-handled:
		if body != `{"id":"1"}` {
			t.Errorf("handler recebeu %q", body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("o handler não recebeu a mensagem")
	}
	eventually(t, "o stream não esvaziou", func() bool { return client.XLen(context.Background(), queue).Val() == 0 })
	if err := stop(); err != nil {
		t.Fatalf("Consume devolveu %v", err)
	}
	if n := pending(t, client, queue); n != 0 {
		t.Errorf("PEL com %d entradas, want 0", n)
	}
}

func TestWorkerDeadLetteringAMessagePutsItOnTheDeadStreamWithTheReasonAndTakesItOff(t *testing.T) {
	b, client, queue := brokerOn(t)
	before := testutil.ToFloat64(metrics.RejectedPublications.WithLabelValues("unsupported_version", "bulk"))
	stop := consuming(t, b, func(context.Context, []byte) domain.Outcome {
		return domain.DeadLetter(domain.ReasonUnsupportedVersion)
	})

	if err := b.Publish(context.Background(), domain.QueueBulk, []byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}

	eventually(t, "nada chegou à .dead", func() bool { return client.XLen(context.Background(), queue+".dead").Val() == 1 })
	if err := stop(); err != nil {
		t.Fatalf("Consume devolveu %v", err)
	}
	dead, _ := client.XRange(context.Background(), queue+".dead", "-", "+").Result()
	if len(dead) != 1 || dead[0].Values["body"] != `{"version":1}` || dead[0].Values["reason"] != "unsupported_version" {
		t.Errorf("na .dead: %+v, want o body com reason unsupported_version", dead)
	}
	if n := client.XLen(context.Background(), queue+".bulk").Val(); n != 0 {
		t.Errorf("%d entradas na bulk, want 0", n)
	}
	if n := pending(t, client, queue+".bulk"); n != 0 {
		t.Errorf("PEL da bulk com %d entradas, want 0", n)
	}
	if got := testutil.ToFloat64(metrics.RejectedPublications.WithLabelValues("unsupported_version", "bulk")) - before; got != 1 {
		t.Errorf("rejected_publications cresceu %v, want 1", got)
	}
}

// handleOnce consumes until handler has run once, stops the consumer and
// returns when that outcome was applied, with Consume's result.
func handleOnce(t *testing.T, b *Broker, out domain.Outcome) (time.Time, error) {
	t.Helper()
	handled := make(chan struct{})
	var once sync.Once
	stop := consuming(t, b, func(context.Context, []byte) domain.Outcome {
		once.Do(func() { close(handled) })
		return out
	})
	select {
	case <-handled:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout aguardando a mensagem")
	}
	settled := time.Now()
	return settled, stop()
}

func TestWorkerReturningAMessageGetsItBackOnItsStreamAfterTheDelayOfItsOutcome(t *testing.T) {
	for _, tc := range []struct {
		name     string
		queue    domain.Queue
		out      domain.Outcome
		min, max time.Duration // the wait, give or take the mover's 1 s tick
	}{
		{"retry(attempt, 3) na bulk", domain.QueueBulk, domain.RetryAttempt(3), 3 * minDelay, 3*minDelay + 2*time.Second},
		{"retry(rate_limit)", domain.QueueDefault, domain.RetryRateLimit, minDelay, minDelay + 2*time.Second},
		{"retry(postgres)", domain.QueueDefault, domain.RetryPostgres, minDelay, minDelay + 2*time.Second},
		{"requeue", domain.QueueDefault, domain.Requeue, minDelay, minDelay + 2*time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, client, queue := brokerOn(t)
			stream, other := queue, queue+".bulk"
			if tc.queue == domain.QueueBulk {
				stream, other = other, stream
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go b.MoveDelayed(ctx)
			if err := b.Publish(context.Background(), tc.queue, []byte(`{"back":true}`)); err != nil {
				t.Fatal(err)
			}

			settled, err := handleOnce(t, b, tc.out)
			if err != nil && !errors.Is(err, ports.ErrConsumerPaused) {
				t.Fatalf("Consume devolveu %v", err)
			}
			if n := client.XLen(context.Background(), stream).Val(); n != 0 {
				t.Fatalf("%d entradas no stream logo após o desfecho, want 0: a mensagem espera no sorted set", n)
			}
			eventually(t, "a mensagem não voltou ao stream", func() bool { return client.XLen(context.Background(), stream).Val() == 1 })

			if waited := time.Since(settled); waited < tc.min || waited > tc.max {
				t.Errorf("voltou em %v, want entre %v e %v", waited, tc.min, tc.max)
			}
			if got := bodies(t, client, stream); got[0] != `{"back":true}` {
				t.Errorf("voltou %q, want o mesmo body", got)
			}
			if n := client.XLen(context.Background(), other).Val(); n != 0 {
				t.Errorf("%d entradas no outro stream, want 0: volta ao stream de origem", n)
			}
		})
	}
}

func TestTwoWorkersMovingTheSameDelayedMessagesAtOnceDeliverEachOnce(t *testing.T) {
	b, client, queue := brokerOn(t)
	other, err := Dial(context.Background(), os.Getenv("REDIS_URL"), queue, minDelay, maxDelay, ClaimMinIdle, HeartbeatInterval)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	const n = 250 // more than one script's 100
	due := float64(time.Now().UnixMilli())
	for i := range n {
		client.ZAdd(context.Background(), queue+".delayed", goredis.Z{Score: due, Member: fmt.Sprintf(`{"n":%d}`, i)})
	}
	client.ZAdd(context.Background(), queue+".delayed", goredis.Z{Score: due + 60_000, Member: `{"later":true}`})

	var wg sync.WaitGroup
	for _, mover := range []*Broker{b, other} {
		wg.Go(func() {
			if err := mover.moveDue(context.Background(), domain.QueueDefault); err != nil {
				t.Errorf("moveDue: %v", err)
			}
		})
	}
	wg.Wait()

	got := bodies(t, client, queue)
	seen := map[string]bool{}
	for _, body := range got {
		seen[body] = true
	}
	if len(got) != n || len(seen) != n {
		t.Errorf("%d entradas no stream, %d distintas, want %d de cada", len(got), len(seen), n)
	}
	if left, _ := client.ZRange(context.Background(), queue+".delayed", 0, -1).Result(); len(left) != 1 || left[0] != `{"later":true}` {
		t.Errorf("no sorted set ficou %q, want só a que ainda não venceu", left)
	}
}

// consumers are the consumers of the group on stream.
func consumers(t *testing.T, client *goredis.Client, stream string) []goredis.XInfoConsumer {
	t.Helper()
	got, err := client.XInfoConsumers(context.Background(), stream, "dispatcher").Result()
	if err != nil {
		t.Fatalf("XINFO CONSUMERS %s: %v", stream, err)
	}
	return got
}

func TestWorkerHittingAPostgresFailureOnOneStreamPausesBothOnceTheirHandlersFinish(t *testing.T) {
	b, client, queue := brokerOn(t)
	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{"in":"flight"}`)); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	var finished atomic.Bool
	done := make(chan error, 1)
	go func() {
		done <- b.Consume(context.Background(), func(hctx context.Context, body []byte) domain.Outcome {
			if string(body) == `{"postgres":"down"}` {
				<-release
				return domain.RetryPostgres
			}
			close(started)
			<-hctx.Done() // the pause stops it as a SIGTERM would
			time.Sleep(50 * time.Millisecond)
			finished.Store(true)
			return domain.Requeue
		})
	}()
	<-started
	if err := b.Publish(context.Background(), domain.QueueBulk, []byte(`{"postgres":"down"}`)); err != nil {
		t.Fatal(err)
	}

	close(release)

	select {
	case err := <-done:
		if !errors.Is(err, ports.ErrConsumerPaused) {
			t.Fatalf("Consume devolveu %v, want ports.ErrConsumerPaused", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Consume não pausou")
	}
	if !finished.Load() {
		t.Error("Consume voltou antes do handler da fila normal terminar")
	}
	if b.Consuming() {
		t.Error("Consuming() true na pausa, want false")
	}
	if n := client.ZCard(context.Background(), queue+".delayed").Val() + client.ZCard(context.Background(), queue+".bulk.delayed").Val(); n != 2 {
		t.Errorf("%d mensagens nos sorted sets, want as 2 devolvidas", n)
	}
	if len(consumers(t, client, queue)) != 1 {
		t.Error("a pausa apagou o consumer, want ele mantido para a volta")
	}
}

func TestWorkerStoppingAppliesTheLeftoverAsRequeueAndLeavesTheGroup(t *testing.T) {
	b, client, queue := brokerOn(t)
	for i := range 3 {
		if err := b.Publish(context.Background(), domain.QueueDefault, fmt.Appendf(nil, `{"n":%d}`, i)); err != nil {
			t.Fatal(err)
		}
	}
	var handled atomic.Int32
	started := make(chan struct{}, 3)
	stop := consuming(t, b, func(hctx context.Context, body []byte) domain.Outcome {
		started <- struct{}{}
		<-hctx.Done() // SIGTERM: the handler stops calling the Provider
		if handled.Add(1) == 1 {
			return domain.Ack
		}
		return domain.Requeue
	})
	for range 3 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("timeout aguardando as mensagens")
		}
	}
	if !b.Consuming() {
		t.Error("Consuming() false lendo os dois streams, want true")
	}

	if err := stop(); err != nil {
		t.Fatalf("Consume devolveu %v", err)
	}

	if handled.Load() != 3 {
		t.Errorf("handler terminou %d vezes, want 3", handled.Load())
	}
	if n := client.ZCard(context.Background(), queue+".delayed").Val(); n != 2 {
		t.Errorf("%d mensagens no sorted set, want as 2 da sobra", n)
	}
	if n := client.XLen(context.Background(), queue).Val(); n != 0 {
		t.Errorf("%d entradas no stream, want 0", n)
	}
	for _, stream := range []string{queue, queue + ".bulk"} {
		if c := consumers(t, client, stream); len(c) != 0 {
			t.Errorf("consumers em %s: %+v, want nenhum depois da saída limpa", stream, c)
		}
	}
}

func TestSystemPublishingAnEntryWithoutBodyHasItDeadLetteredAsMalformed(t *testing.T) {
	b, client, queue := brokerOn(t)
	got := make(chan []byte, 1)
	stop := consuming(t, b, func(_ context.Context, body []byte) domain.Outcome {
		got <- body
		var r *domain.Rejection
		if _, err := domain.ParsePublication(body); errors.As(err, &r) {
			return domain.DeadLetter(r.Reason)
		}
		return domain.Ack
	})

	if err := client.XAdd(context.Background(), &goredis.XAddArgs{Stream: queue, Values: []string{"payload", `{"version":2}`}}).Err(); err != nil {
		t.Fatal(err)
	}

	if body := <-got; len(body) != 0 {
		t.Errorf("handler recebeu %q, want o corpo vazio", body)
	}
	eventually(t, "nada chegou à .dead", func() bool { return client.XLen(context.Background(), queue+".dead").Val() == 1 })
	if err := stop(); err != nil {
		t.Fatalf("Consume devolveu %v", err)
	}
	dead, _ := client.XRange(context.Background(), queue+".dead", "-", "+").Result()
	if dead[0].Values["body"] != "" || dead[0].Values["reason"] != "malformed" {
		t.Errorf("na .dead: %+v, want body vazio com reason malformed", dead[0].Values)
	}
}

func TestWorkerLosingRedisCancelsTheMessagesInFlightAndReturnsTheLoss(t *testing.T) {
	b, _, _ := brokerOn(t)
	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	inFlight := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- b.Consume(context.Background(), func(hctx context.Context, body []byte) domain.Outcome {
			close(inFlight)
			<-hctx.Done() // only the lost connection stops it
			return domain.Requeue
		})
	}()
	<-inFlight

	b.Close()

	select {
	case err := <-done:
		if err == nil || errors.Is(err, ports.ErrConsumerPaused) {
			t.Fatalf("Consume devolveu %v, want a perda da conexão", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Consume não voltou: o handler não foi cancelado")
	}
}

func TestWorkerWithEveryPrefetchSlotBusyReadsTheNextMessageOnlyOnceAHandlerFinishes(t *testing.T) {
	b, client, queue := brokerOn(t)
	for i := range prefetch + 1 {
		if err := b.Publish(context.Background(), domain.QueueDefault, fmt.Appendf(nil, `{"n":%d}`, i)); err != nil {
			t.Fatal(err)
		}
	}
	var started atomic.Int32
	release := make(chan struct{})
	stop := consuming(t, b, func(context.Context, []byte) domain.Outcome {
		if started.Add(1) <= prefetch {
			<-release
		}
		return domain.Ack
	})
	eventually(t, "o prefetch não encheu", func() bool { return started.Load() == prefetch })
	time.Sleep(3 * b.block) // reads that would hand out the last one

	if n := started.Load(); n != prefetch {
		t.Errorf("%d handlers ao mesmo tempo, want %d", n, prefetch)
	}
	close(release)
	eventually(t, "o stream não esvaziou", func() bool { return client.XLen(context.Background(), queue).Val() == 0 })
	if err := stop(); err != nil {
		t.Fatalf("Consume devolveu %v", err)
	}
	if n := started.Load(); n != prefetch+1 {
		t.Errorf("handler rodou %d vezes, want %d", n, prefetch+1)
	}
}

// readAsCrashed reads the one entry of stream as a consumer that then crashes:
// it stays in that consumer's PEL, without an outcome. It returns its id.
func readAsCrashed(t *testing.T, client *goredis.Client, stream string) string {
	t.Helper()
	read, err := client.XReadGroup(context.Background(), &goredis.XReadGroupArgs{Group: "dispatcher", Consumer: "crashed",
		Streams: []string{stream, ">"}, Count: 1, Block: -1}).Result()
	if err != nil || len(read) != 1 || len(read[0].Messages) != 1 {
		t.Fatalf("leitura do consumer que cai: %+v (%v)", read, err)
	}
	return read[0].Messages[0].ID
}

func TestWorkerGetsTheMessageAReplicaThatCrashedHadInHandOnceClaimMinIdlePasses(t *testing.T) {
	client, queue := redisOn(t)
	const claimMinIdle = 450 * time.Millisecond // not a multiple of the read's block
	b := dialOn(t, queue, claimMinIdle, HeartbeatInterval)
	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{"orphan":true}`)); err != nil {
		t.Fatal(err)
	}
	crashed := time.Now() // before the read: Redis counts the idle time from inside it
	readAsCrashed(t, client, queue)
	handled := make(chan time.Time, 1)
	stop := consuming(t, b, func(_ context.Context, body []byte) domain.Outcome {
		if string(body) == `{"orphan":true}` {
			handled <- time.Now()
		}
		return domain.Ack
	})

	select {
	case at := <-handled:
		if waited := at.Sub(crashed); waited < claimMinIdle {
			t.Errorf("tomada em %v, want depois do claimMinIdle de %v", waited, claimMinIdle)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a mensagem da réplica que caiu nunca chegou ao handler")
	}
	eventually(t, "o stream não esvaziou", func() bool { return client.XLen(context.Background(), queue).Val() == 0 })
	if err := stop(); err != nil {
		t.Fatalf("Consume devolveu %v", err)
	}
	if n := pending(t, client, queue); n != 0 {
		t.Errorf("PEL com %d entradas, want 0", n)
	}
}

func TestWorkerSlowOnAMessageKeepsItFromAnotherReplicaThroughTheHeartbeat(t *testing.T) {
	client, queue := redisOn(t)
	const claimMinIdle = 500 * time.Millisecond
	b := dialOn(t, queue, claimMinIdle, 100*time.Millisecond)
	if err := b.Publish(context.Background(), domain.QueueBulk, []byte(`{"slow":true}`)); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	stop := consuming(t, b, func(context.Context, []byte) domain.Outcome {
		close(started)
		<-release
		return domain.Ack
	})
	<-started

	// Another replica reads with the same CLAIM for several claimMinIdle.
	for deadline := time.Now().Add(4 * claimMinIdle); time.Now().Before(deadline); {
		read, err := client.XReadGroup(context.Background(), &goredis.XReadGroupArgs{Group: "dispatcher", Consumer: "other",
			Streams: []string{queue + ".bulk", ">"}, Count: 1, Block: 100 * time.Millisecond, Claim: claimMinIdle}).Result()
		if err != nil && !errors.Is(err, goredis.Nil) {
			t.Fatalf("leitura da outra réplica: %v", err)
		}
		if len(read) > 0 && len(read[0].Messages) > 0 {
			t.Fatalf("a outra réplica tomou %v enquanto o handler rodava", read[0].Messages[0].Values)
		}
	}

	close(release)
	eventually(t, "a bulk não esvaziou", func() bool { return client.XLen(context.Background(), queue+".bulk").Val() == 0 })
	if err := stop(); err != nil {
		t.Fatalf("Consume devolveu %v", err)
	}
}

// crashedTimes leaves the one entry of stream in the PEL of a crashed
// consumer, idle for long, as if delivered and lost delivered times.
func crashedTimes(t *testing.T, client *goredis.Client, stream string, delivered int) {
	t.Helper()
	id := readAsCrashed(t, client, stream)
	if err := client.Do(context.Background(), "XCLAIM", stream, "dispatcher", "crashed", 0, id,
		"IDLE", time.Hour.Milliseconds(), "RETRYCOUNT", delivered, "JUSTID").Err(); err != nil {
		t.Fatalf("XCLAIM RETRYCOUNT: %v", err)
	}
	p, err := client.XPendingExt(context.Background(), &goredis.XPendingExtArgs{Stream: stream, Group: "dispatcher", Start: "-", End: "+", Count: 1}).Result()
	if err != nil || len(p) != 1 || p[0].RetryCount != int64(delivered) {
		t.Fatalf("PEL forjado: %+v (%v), want %d entregas", p, err, delivered)
	}
}

func TestWorkerGivenAMessageThatCrashedTheReplicasOver20TimesDeadLettersItWithoutHandlingIt(t *testing.T) {
	client, queue := redisOn(t)
	b := dialOn(t, queue, 100*time.Millisecond, HeartbeatInterval)
	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{"poison":true}`)); err != nil {
		t.Fatal(err)
	}
	crashedTimes(t, client, queue, 21)
	outcomes := testutil.ToFloat64(metrics.ConsumerOutcomes.WithLabelValues("dead_letter", "default"))
	rejected := testutil.ToFloat64(metrics.RejectedPublications.WithLabelValues("delivery_limit", "default"))
	var logs bytes.Buffer // read once Consume returned: no writer left
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	var called atomic.Bool
	stop := consuming(t, b, func(context.Context, []byte) domain.Outcome {
		called.Store(true)
		return domain.Ack
	})

	eventually(t, "nada chegou à .dead", func() bool { return client.XLen(context.Background(), queue+".dead").Val() == 1 })
	if err := stop(); err != nil {
		t.Fatalf("Consume devolveu %v", err)
	}

	if called.Load() {
		t.Error("o handler recebeu o poison, want a .dead sem chamá-lo")
	}
	dead, _ := client.XRange(context.Background(), queue+".dead", "-", "+").Result()
	if dead[0].Values["body"] != `{"poison":true}` || dead[0].Values["reason"] != "delivery_limit" {
		t.Errorf("na .dead: %+v, want o body com reason delivery_limit", dead[0].Values)
	}
	if n := client.XLen(context.Background(), queue).Val() + pending(t, client, queue); n != 0 {
		t.Errorf("o poison ficou no stream ou no PEL (%d)", n)
	}
	if got := testutil.ToFloat64(metrics.ConsumerOutcomes.WithLabelValues("dead_letter", "default")) - outcomes; got != 1 {
		t.Errorf("consumer_outcomes{dead_letter} cresceu %v, want 1", got)
	}
	if got := testutil.ToFloat64(metrics.RejectedPublications.WithLabelValues("delivery_limit", "default")) - rejected; got != 1 {
		t.Errorf("rejected_publications{delivery_limit} cresceu %v, want 1", got)
	}
	var line map[string]any
	if err := json.Unmarshal(logs.Bytes(), &line); err != nil || line["level"] != "WARN" || line["reason"] != "delivery_limit" ||
		line["queue"] != "default" || line["project"] != nil || line["publication_id"] != nil {
		t.Errorf("log %s (%v), want um warn com reason e queue, sem project nem id", logs.Bytes(), err)
	}
}

func TestWorkerGivenAMessageThatCrashedTheReplicas20TimesStillHandlesIt(t *testing.T) {
	client, queue := redisOn(t)
	b := dialOn(t, queue, 100*time.Millisecond, HeartbeatInterval)
	if err := b.Publish(context.Background(), domain.QueueDefault, []byte(`{"unlucky":true}`)); err != nil {
		t.Fatal(err)
	}
	crashedTimes(t, client, queue, 20)
	handled := make(chan struct{})
	stop := consuming(t, b, func(context.Context, []byte) domain.Outcome {
		close(handled)
		return domain.Ack
	})

	select {
	case <-handled:
	case <-time.After(5 * time.Second):
		t.Fatal("o handler não recebeu a mensagem de 20 entregas")
	}
	if err := stop(); err != nil {
		t.Fatalf("Consume devolveu %v", err)
	}
	if n := client.XLen(context.Background(), queue+".dead").Val(); n != 0 {
		t.Errorf("%d entradas na .dead, want 0", n)
	}
}
