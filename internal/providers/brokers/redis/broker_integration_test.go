package redis

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	goredis "github.com/redis/go-redis/v9"
)

// brokerOn dials a Broker on a queue of its own, fresh, and returns it with a
// client to look at the streams.
func brokerOn(t *testing.T) (*Broker, *goredis.Client, string) {
	t.Helper()
	client, queue := redisOn(t)
	b, err := Dial(context.Background(), os.Getenv("REDIS_URL"), queue)
	if err != nil {
		t.Fatalf("erro no Dial: %v", err)
	}
	t.Cleanup(func() { b.Close() })
	return b, client, queue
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
		client.Del(context.Background(), queue, queue+".bulk", queue+".dead")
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

	again, err := Dial(context.Background(), os.Getenv("REDIS_URL"), queue)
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

	b, err := Dial(ctx, os.Getenv("REDIS_URL"), queue)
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
