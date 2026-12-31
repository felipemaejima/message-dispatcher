// Package redis is the Redis Streams adapter of the Publisher port: go-redis
// stays inside this folder.
package redis

import (
	"context"
	"errors"
	"strings"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	goredis "github.com/redis/go-redis/v9"
)

// group is the consumer group of both streams.
const group = "dispatcher"

// queues are the queues the topology declares.
var queues = [...]domain.Queue{domain.QueueDefault, domain.QueueBulk}

// Broker is the client pool of a process to Redis, on the streams of the queue
// and of the bulk queue: the Publisher of serve.
// ponytail: Redis de um nó; hash tag {<MESSAGES_QUEUE>} nas chaves se o Cluster entrar.
type Broker struct {
	client *goredis.Client
	queue  string
}

var _ ports.Publisher = (*Broker)(nil)

// Dial opens the pool on url (redis:// or rediss://) and declares the
// topology, idempotently: the group dispatcher on queue and queue.bulk, from
// ID 0, so entries published before it are read too. Without Redis it fails,
// and the process does not start. Its error never echoes url.
func Dial(ctx context.Context, url, queue string) (*Broker, error) {
	opt, err := goredis.ParseURL(url)
	if err != nil {
		return nil, errors.New("REDIS_URL must be redis://[:password@]host[:port][/db] or rediss://")
	}
	// The callers' ctx bounds every command, the 5 s of a publish included.
	opt.ContextTimeoutEnabled = true
	b := &Broker{client: goredis.NewClient(opt), queue: queue}
	for _, q := range queues {
		err := b.client.XGroupCreateMkStream(ctx, b.name(q), group, "0").Err()
		if err != nil && !strings.HasPrefix(err.Error(), "BUSYGROUP") {
			b.client.Close()
			return nil, err
		}
	}
	return b, nil
}

// Close closes the pool.
func (b *Broker) Close() error { return b.client.Close() }

// Ping is serve's /health check of the broker, outside the Publisher port: a
// PING. The pool reopens a dropped connection by itself.
func (b *Broker) Ping(ctx context.Context) error { return b.client.Ping(ctx).Err() }

// Publish appends body to queue's stream in the field body. With
// appendfsync always, Redis answers only after the fsync: the answer is the
// confirm. A stream that does not exist is an error, never created.
func (b *Broker) Publish(ctx context.Context, queue domain.Queue, body []byte) error {
	err := b.client.XAdd(ctx, &goredis.XAddArgs{Stream: b.name(queue), NoMkStream: true, Values: []any{"body", body}}).Err()
	if errors.Is(err, goredis.Nil) {
		return errors.New("redis: stream " + b.name(queue) + " does not exist")
	}
	return err
}

// name is the queue's stream: MESSAGES_QUEUE, or MESSAGES_QUEUE.bulk.
func (b *Broker) name(queue domain.Queue) string {
	if queue == domain.QueueBulk {
		return b.queue + ".bulk"
	}
	return b.queue
}
