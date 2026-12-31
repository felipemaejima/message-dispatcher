// Package redis is the Redis Streams adapter of the Publisher and Consumer
// ports: go-redis stays inside this folder.
package redis

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/brokers/metrics"
	goredis "github.com/redis/go-redis/v9"
)

// group is the consumer group of both streams.
const group = "dispatcher"

// queues are the queues the topology declares and Consume reads.
var queues = [...]domain.Queue{domain.QueueDefault, domain.QueueBulk}

// prefetch is how many messages a replica handles at once per stream, one
// goroutine each: the RabbitMQ adapter's, calibrated on benchmark S1.
const prefetch = 400

// settleTimeout bounds each outcome, and the DELCONSUMER on the way out: they
// run after a SIGTERM too, so never on the cancelled ctx.
const settleTimeout = 5 * time.Second

// Broker is the client pool of a process to Redis, on the streams of the queue
// and of the bulk queue: the Publisher of serve and the Consumer of work.
// ponytail: Redis de um nó; hash tag {<MESSAGES_QUEUE>} nas chaves se o Cluster entrar.
type Broker struct {
	client             *goredis.Client
	queue              string
	minDelay, maxDelay time.Duration
	consumer           string        // the os.Hostname(): the container's id in Compose
	block              time.Duration // how long a read waits for an entry, and a stop for the read

	consuming atomic.Int32 // streams read now, inside Consume
}

var (
	_ ports.Publisher = (*Broker)(nil)
	_ ports.Consumer  = (*Broker)(nil)
)

// Dial opens the pool on url (redis:// or rediss://) and declares the
// topology, idempotently: the group dispatcher on queue and queue.bulk, from
// ID 0, so entries published before it are read too. A returned message waits
// minDelay, or min(minDelay × n, maxDelay) on a retry(attempt, n). Without
// Redis it fails, and the process does not start. Its error never echoes url.
func Dial(ctx context.Context, url, queue string, minDelay, maxDelay time.Duration) (*Broker, error) {
	opt, err := goredis.ParseURL(url)
	if err != nil {
		return nil, errors.New("REDIS_URL must be redis://[:password@]host[:port][/db] or rediss://")
	}
	// The callers' ctx bounds every command, the 5 s of a publish included.
	opt.ContextTimeoutEnabled = true
	consumer, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	b := &Broker{client: goredis.NewClient(opt), queue: queue, minDelay: minDelay, maxDelay: maxDelay, consumer: consumer, block: 5 * time.Second}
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

// Consume reads queue and queue.bulk, one goroutine each, into the same
// handler: up to prefetch handlers at once per stream, each entry on its own
// goroutine with its body field (empty when absent), and applies each outcome
// on the stream it came from. When ctx ends it stops reading, cancels the ctx
// the handlers got and returns once the last outcome is applied, deleting this
// consumer from both groups. A retry(postgres) on either stream does the same,
// keeping the consumer, and returns ports.ErrConsumerPaused, unless ctx ended
// too. A Redis error on a read or an outcome does the same and returns it: the
// entries without an outcome stay in the PEL.
// ponytail: mesmo prefetch nos dois streams; prefetch próprio da bulk se o head-of-line do S4 pedir.
func (b *Broker) Consume(ctx context.Context, handler func(ctx context.Context, body []byte) domain.Outcome) error {
	// The handlers get the same ctx as the readers: whatever stops reading cancels them too.
	reading, stopReading := context.WithCancel(ctx)
	defer stopReading()
	var (
		once   sync.Once
		lost   error
		paused atomic.Bool
	)
	stop := func(err error) { // the first lost connection wins
		if err != nil {
			once.Do(func() { lost = err })
		}
		stopReading()
	}
	var readers, inFlight sync.WaitGroup
	for _, q := range queues {
		readers.Go(func() {
			b.consuming.Add(1)
			defer b.consuming.Add(-1)
			slots := make(chan struct{}, prefetch)
			for reading.Err() == nil { // checked first: select picks at random when a slot is also free
				select { // wait for a free slot
				case slots <- struct{}{}:
				case <-reading.Done():
					return
				}
				free := 1 // and every other free slot: only this goroutine fills them
				for len(slots) < prefetch {
					slots <- struct{}{}
					free++
				}
				entries, err := b.read(q, free)
				for range free - len(entries) {
					<-slots
				}
				for _, e := range entries {
					inFlight.Go(func() {
						defer func() { <-slots }()
						out := handler(reading, e.body)
						if err := b.apply(q, e.id, e.body, out); err != nil {
							stop(err)
						}
						if out == domain.RetryPostgres {
							paused.Store(true)
							stop(nil)
						}
					})
				}
				if err != nil {
					stop(err)
				}
			}
		})
	}
	readers.Wait()
	inFlight.Wait()
	switch {
	case lost != nil:
		return lost
	case ctx.Err() == nil && paused.Load():
		return ports.ErrConsumerPaused
	}
	// Every outcome applied: the PEL is empty, and deleting the consumer drops nothing.
	// ponytail: consumer de réplica que caiu fica no grupo; DELCONSUMER dos ociosos se o XINFO CONSUMERS crescer.
	settle, cancel := context.WithTimeout(context.Background(), settleTimeout)
	defer cancel()
	for _, q := range queues {
		if err := b.client.XGroupDelConsumer(settle, b.name(q), group, b.consumer).Err(); err != nil {
			return err
		}
	}
	return nil
}

// Consuming is work's /health check of the consumer, outside the Consumer port:
// true only while both streams are read inside Consume.
func (b *Broker) Consuming() bool { return b.consuming.Load() == int32(len(queues)) }

// entry is a read entry: its id and its body field.
type entry struct {
	id   string
	body []byte
}

// read reads up to count new entries of queue's stream for this consumer,
// waiting up to block for one. Neither a SIGTERM nor a pause cancels it: the
// entries it read are in the PEL, and each must get an outcome.
func (b *Broker) read(queue domain.Queue, count int) ([]entry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), b.block+settleTimeout)
	defer cancel()
	streams, err := b.client.XReadGroup(ctx, &goredis.XReadGroupArgs{Group: group, Consumer: b.consumer,
		Streams: []string{b.name(queue), ">"}, Count: int64(count), Block: b.block}).Result()
	if errors.Is(err, goredis.Nil) { // no entry within block
		return nil, nil
	}
	var entries []entry
	for _, s := range streams {
		for _, m := range s.Messages {
			body, _ := m.Values["body"].(string)
			entries = append(entries, entry{id: m.ID, body: []byte(body)})
		}
	}
	return entries, err
}

// apply applies out to the entry id of queue's stream: an ack deletes it; a
// dead-letter adds it to queue.dead with its reason, and a return to the sorted
// set of its stream, due after delay(out), each in one MULTI with the delete.
// It counts the outcome, labelled as in docs/specs/telemetry.md#consumer, only
// once the EXEC went through.
// ponytail: body inteiro no sorted set e 100 por script; menos por script se um lote grande travar o Redis.
func (b *Broker) apply(queue domain.Queue, id string, body []byte, out domain.Outcome) error {
	ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
	defer cancel()
	stream := b.name(queue)
	// KEEPREF is Redis's default: go-redis asks for the mode.
	ack := func(c goredis.Cmdable) error { return c.XAckDel(ctx, stream, group, "KEEPREF", id).Err() }
	var err error
	switch out.Kind {
	case domain.OutcomeAck:
		err = ack(b.client)
	case domain.OutcomeDeadLetter:
		_, err = b.client.TxPipelined(ctx, func(tx goredis.Pipeliner) error {
			tx.XAdd(ctx, &goredis.XAddArgs{Stream: b.queue + ".dead", Values: []any{"body", body, "reason", string(out.Reason)}})
			return ack(tx)
		})
	default:
		due := time.Now().Add(b.delay(out)).UnixMilli()
		_, err = b.client.TxPipelined(ctx, func(tx goredis.Pipeliner) error {
			tx.ZAdd(ctx, stream+".delayed", goredis.Z{Score: float64(due), Member: body})
			return ack(tx)
		})
	}
	if err != nil {
		return err
	}
	metrics.ConsumerOutcomes.WithLabelValues(outcomeLabel(out), string(queue)).Inc()
	if out.Kind == domain.OutcomeDeadLetter {
		metrics.RejectedPublications.WithLabelValues(string(out.Reason), string(queue)).Inc()
	}
	return nil
}

// delay is how long a returned message waits: min(minDelay × n, maxDelay) on a
// retry(attempt, n), minDelay on every other return.
func (b *Broker) delay(out domain.Outcome) time.Duration {
	if out.Kind == domain.OutcomeRetry && out.Cause == domain.CauseAttempt {
		return min(b.minDelay*time.Duration(out.Attempt), b.maxDelay)
	}
	return b.minDelay
}

// outcomeLabel is the outcome label of out.
func outcomeLabel(out domain.Outcome) string {
	switch {
	case out.Kind == domain.OutcomeAck:
		return "ack"
	case out.Kind == domain.OutcomeDeadLetter:
		return "dead_letter"
	case out.Cause == domain.CauseAttempt:
		return "retry"
	case out.Cause == domain.CauseRateLimit:
		return "deferred"
	}
	return "requeued"
}

// moveBatch is the most members one run of moveScript moves.
const moveBatch = 100

// moveScript moves up to moveBatch members of the sorted set KEYS[1] due by
// ARGV[1] (ms) to the stream KEYS[2], in the field body, and returns how many.
// The XADD creates a deleted stream: a member never leaves the set without
// reaching a stream. Atomic, so movers at once never move a member twice.
var moveScript = goredis.NewScript(`
local due = redis.call('ZRANGE', KEYS[1], '-inf', ARGV[1], 'BYSCORE', 'LIMIT', 0, ARGV[2])
for _, body in ipairs(due) do
	redis.call('XADD', KEYS[2], '*', 'body', body)
	redis.call('ZREM', KEYS[1], body)
end
return #due`)

// MoveDelayed is work's mover, outside the Consumer port: every second until
// ctx ends, it moves the due messages of each stream's sorted set back to the
// stream, through the pauses, when Consume has returned. A failed move is
// tried again on the next tick; a Redis down also fails Consume's read.
func (b *Broker) MoveDelayed(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		for _, q := range queues {
			b.moveDue(ctx, q)
		}
	}
}

// moveDue moves the due messages of queue's sorted set, moveBatch per script,
// until a script moves fewer. "Due" is this process's clock, as in apply.
func (b *Broker) moveDue(ctx context.Context, queue domain.Queue) error {
	stream := b.name(queue)
	for {
		n, err := moveScript.Run(ctx, b.client, []string{stream + ".delayed", stream}, time.Now().UnixMilli(), moveBatch).Int()
		if err != nil || n < moveBatch {
			return err
		}
	}
}
