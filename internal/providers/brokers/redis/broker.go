// Package redis is the Redis Streams adapter of the Publisher and Consumer
// ports: go-redis stays inside this folder.
package redis

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"slices"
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

// ClaimMinIdle is how long an entry sits in a consumer's PEL without a
// heartbeat before a read of any consumer of the group takes it: its consumer
// crashed.
const ClaimMinIdle = 60 * time.Second

// HeartbeatInterval is how often Consume resets the idle time of the entries in
// hand, well under ClaimMinIdle.
const HeartbeatInterval = 20 * time.Second

// deliveryLimit is the most deliveries an entry gets before the adapter
// dead-letters it as delivery_limit, without the handler: the RabbitMQ
// x-delivery-limit. Only a crash or a lost connection counts a delivery.
const deliveryLimit = 20

// Broker is the client pool of a process to Redis, on the streams of the queue
// and of the bulk queue: the Publisher of serve and the Consumer of work.
// ponytail: Redis de um nó; hash tag {<MESSAGES_QUEUE>} nas chaves se o Cluster entrar.
type Broker struct {
	client             *goredis.Client
	queue              string
	minDelay, maxDelay time.Duration
	consumer           string        // the os.Hostname(): the container's id in Compose
	block              time.Duration // how long a read waits for an entry, and a stop for the read
	claimMinIdle       time.Duration
	heartbeat          time.Duration

	consuming atomic.Int32 // streams read now, inside Consume
}

var (
	_ ports.Publisher = (*Broker)(nil)
	_ ports.Consumer  = (*Broker)(nil)
)

// Dial opens the pool on url (redis:// or rediss://) and declares the
// topology, idempotently: the group dispatcher on queue and queue.bulk, from
// ID 0, so entries published before it are read too. A returned message waits
// minDelay, or min(minDelay × n, maxDelay) on a retry(attempt, n). Consume
// takes the entries idle for claimMinIdle in any consumer's PEL, and resets
// the idle time of its own every heartbeat (ClaimMinIdle and HeartbeatInterval
// in production). Without Redis it fails, and the process does not start. Its
// error never echoes url.
func Dial(ctx context.Context, url, queue string, minDelay, maxDelay, claimMinIdle, heartbeat time.Duration) (*Broker, error) {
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
	b := &Broker{client: goredis.NewClient(opt), queue: queue, minDelay: minDelay, maxDelay: maxDelay, consumer: consumer, block: 5 * time.Second,
		claimMinIdle: claimMinIdle, heartbeat: heartbeat}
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
// on the stream it came from. An entry delivered over deliveryLimit times
// goes to the dead-letter as delivery_limit, without the handler. Every
// heartbeat, it resets the idle time of the entries in hand, so no other
// consumer's CLAIM takes them. When ctx ends it stops reading, cancels the ctx
// the handlers got and returns once the last outcome is applied, deleting this
// consumer from both groups. A retry(postgres) on either stream does the same,
// keeping the consumer, and returns ports.ErrConsumerPaused, unless ctx ended
// too. A Redis error on a read, a heartbeat or an outcome does the same and returns it: the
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
	var readers, inFlight, beating sync.WaitGroup
	handled := make(chan struct{}) // closed once the last handler finished: the heartbeat stops
	for _, q := range queues {
		inHand := &held{ids: map[string]bool{}}
		beating.Go(func() {
			if err := b.beat(q, inHand, handled); err != nil {
				stop(err)
			}
		})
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
				inHand.add(entries)
				for range free - len(entries) {
					<-slots
				}
				for _, e := range entries {
					inFlight.Go(func() {
						defer func() { <-slots }()
						poison := e.delivered > deliveryLimit
						out := domain.DeadLetter(domain.ReasonDeliveryLimit)
						if !poison {
							out = handler(reading, e.body)
						}
						err := b.apply(q, e.id, e.body, out)
						if err != nil {
							stop(err)
						} else if poison { // the adapter never reads the body: no project nor id
							slog.Warn("publication dead-lettered", "reason", domain.ReasonDeliveryLimit, "queue", q)
						}
						inHand.drop(e.id)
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
	close(handled)
	beating.Wait() // before lost is read, and before a late XCLAIM could bring back the deleted consumer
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

// entry is a read entry: its id, its body field and how many times it was
// delivered before.
type entry struct {
	id        string
	body      []byte
	delivered int64
}

// held is the ids of the entries in hand on a stream: read, without an
// outcome applied yet.
type held struct {
	sync.Mutex
	ids map[string]bool
}

func (h *held) add(entries []entry) {
	h.Lock()
	defer h.Unlock()
	for _, e := range entries {
		h.ids[e.id] = true
	}
}

func (h *held) drop(id string) {
	h.Lock()
	defer h.Unlock()
	delete(h.ids, id)
}

// beat resets, every heartbeat until done closes, the idle time of the entries
// in hand on queue's stream, so no read's CLAIM takes them while a handler
// runs, however long. JUSTID leaves the delivery counter alone. A Redis error
// is returned: the connection is lost.
func (b *Broker) beat(queue domain.Queue, inHand *held, done <-chan struct{}) error {
	tick := time.NewTicker(b.heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return nil
		case <-tick.C:
		}
		inHand.Lock()
		ids := slices.Collect(maps.Keys(inHand.ids))
		inHand.Unlock()
		if len(ids) == 0 { // an XCLAIM without ids is a syntax error
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
		err := b.client.XClaimJustID(ctx, &goredis.XClaimArgs{Stream: b.name(queue), Group: group, Consumer: b.consumer, Messages: ids}).Err()
		cancel()
		if err != nil {
			return err
		}
	}
}

// read reads up to count entries of queue's stream for this consumer: first
// those idle for claimMinIdle in any consumer's PEL, then new ones, waiting up
// to block for one. Neither a SIGTERM nor a pause cancels it: the
// entries it read are in the PEL, and each must get an outcome.
func (b *Broker) read(queue domain.Queue, count int) ([]entry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), b.block+settleTimeout)
	defer cancel()
	streams, err := b.client.XReadGroup(ctx, &goredis.XReadGroupArgs{Group: group, Consumer: b.consumer,
		Streams: []string{b.name(queue), ">"}, Count: int64(count), Block: b.block, Claim: b.claimMinIdle}).Result()
	if errors.Is(err, goredis.Nil) { // no entry within block
		return nil, nil
	}
	var entries []entry
	for _, s := range streams {
		for _, m := range s.Messages {
			body, _ := m.Values["body"].(string)
			entries = append(entries, entry{id: m.ID, body: []byte(body), delivered: m.DeliveredCount})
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
