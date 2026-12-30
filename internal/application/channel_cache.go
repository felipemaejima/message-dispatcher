package application

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// channelTTL is how long a loaded Channel serves, from its load: the most a
// change of Channel takes to reach the worker.
const channelTTL = 30 * time.Second

// channelSlots is how many Provider calls of one Channel run at once in a
// replica: the prefetch, as benchmark calibrated it.
// ponytail: 400, igual ao prefetch, não trava nada; calibrado no S1 e no S5 (docs/benchmarks/2026-12-30-s5-semaphore.md):
// 200 já tira vazão com o fake. Um Provider real com pool menor pede outro valor.
const channelSlots = 400

// ChannelCache resolves the Channels a Publication names for the worker, per
// replica, without a query per Publication. Safe for concurrent use.
type ChannelCache struct {
	channels ports.Channels
	logger   *slog.Logger

	mu      sync.Mutex
	entries map[channelKey]cachedChannel
	sweptAt time.Time // last time the expired entries left entries
}

type channelKey struct{ project, name string }

// CachedChannel is a configured Channel with what paces its sends in this
// replica, kept across reloads: Limiter and pace, nil when rate_limit is null,
// and Slots, a semaphore of channelSlots.
type CachedChannel struct {
	domain.Channel
	Limiter *rate.Limiter
	Slots   chan struct{}
	pace    *pace
}

// pace is when a rate-limited Channel last called its Provider in this replica.
type pace struct {
	mu   sync.Mutex
	last time.Time
}

// next books the Channel's next call at at, or 1/limit after the last one if
// that is later, and returns it: read and advanced in one step, so two calls
// never book the same instant.
func (p *pace) next(at time.Time, limit rate.Limit) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	if earliest := p.last.Add(time.Duration(float64(time.Second) / float64(limit))); earliest.After(at) {
		at = earliest
	}
	p.last = at
	return at
}

// cachedChannel is a load of one name: configured false for a name the Project
// does not have.
type cachedChannel struct {
	CachedChannel
	configured bool
	loadedAt   time.Time
}

func NewChannelCache(channels ports.Channels, logger *slog.Logger) *ChannelCache {
	return &ChannelCache{channels: channels, logger: logger, entries: map[channelKey]cachedChannel{}}
}

// Channels returns the configured Channels of project among names, by name, to
// be read only: a name out of the map is not configured, whether the Project
// lacks it, its credentials are unreadable or it is out of the rule. The names
// missing or expired in the cache come in one query; on its error nothing is
// cached.
func (c *ChannelCache) Channels(ctx context.Context, project string, names []string) (map[string]CachedChannel, error) {
	out := map[string]CachedChannel{}
	var missing []string
	expired := map[string]CachedChannel{} // what paces the expired ones, should another call sweep them during the query
	c.mu.Lock()
	now := time.Now()
	for _, name := range slices.Compact(slices.Sorted(slices.Values(names))) {
		e, ok := c.entries[channelKey{project, name}]
		switch {
		case !domain.ValidChannelName(name): // not even stored (a NUL): no query, no entry
		case !ok || now.Sub(e.loadedAt) >= channelTTL:
			missing = append(missing, name)
			expired[name] = e.CachedChannel
		case e.configured:
			out[name] = e.CachedChannel
		}
	}
	c.mu.Unlock()
	if missing == nil {
		return out, nil
	}

	// ponytail: miss concorrente repete a query; singleflight se o benchmark acusar.
	loaded, err := c.channels.ChannelsByName(ctx, project, missing)
	if err != nil {
		return nil, err
	}
	fresh := map[channelKey]cachedChannel{}
	for _, name := range missing {
		fresh[channelKey{project, name}] = cachedChannel{loadedAt: now}
	}
	for _, ch := range loaded {
		if ch.Unreadable { // stays not configured, as when absent
			c.logger.Error("channel credentials unreadable", "project", project, "channel", ch.Name)
			continue
		}
		fresh[channelKey{project, ch.Name}] = cachedChannel{CachedChannel: CachedChannel{Channel: ch}, configured: true, loadedAt: now}
	}
	c.mu.Lock()
	for k, e := range fresh { // before the sweep, which takes the expired entry being reloaded
		if !e.configured {
			continue
		}
		prev, ok := c.entries[k]
		if !ok {
			// ponytail: uma terceira chamada que perdeu a entrada já varrida cria um limiter novo; varredura que poupe o limiter em uso se o benchmark acusar.
			prev.CachedChannel = expired[k.name]
		}
		e.Limiter, e.Slots, e.pace = prev.Limiter, prev.Slots, prev.pace
		switch {
		case e.RateLimit == nil:
			e.Limiter, e.pace = nil, nil
		case e.Limiter == nil:
			// ponytail: bucket por réplica; limitador global se o uso pedir.
			e.Limiter, e.pace = rate.NewLimiter(rate.Limit(*e.RateLimit), 1), &pace{}
		default:
			e.Limiter.SetLimit(rate.Limit(*e.RateLimit))
		}
		if e.Slots == nil {
			e.Slots = make(chan struct{}, channelSlots)
		}
		fresh[k] = e
		out[k.name] = e.CachedChannel
	}
	if now.Sub(c.sweptAt) > channelTTL { // so made-up names do not grow memory without bound
		maps.DeleteFunc(c.entries, func(_ channelKey, e cachedChannel) bool { return now.Sub(e.loadedAt) >= channelTTL })
		c.sweptAt = now
	}
	maps.Copy(c.entries, fresh)
	c.mu.Unlock()
	return out, nil
}
