package application

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// channelTTL is how long a loaded Channel serves, from its load: the most a
// change of Channel takes to reach the worker.
const channelTTL = 30 * time.Second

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

// cachedChannel is a load of one name: configured false for a name the Project
// does not have.
type cachedChannel struct {
	channel    domain.Channel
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
func (c *ChannelCache) Channels(ctx context.Context, project string, names []string) (map[string]domain.Channel, error) {
	out := map[string]domain.Channel{}
	var missing []string
	c.mu.Lock()
	now := time.Now()
	for _, name := range slices.Compact(slices.Sorted(slices.Values(names))) {
		e, ok := c.entries[channelKey{project, name}]
		switch {
		case !domain.ValidChannelName(name): // not even stored (a NUL): no query, no entry
		case !ok || now.Sub(e.loadedAt) >= channelTTL:
			missing = append(missing, name)
		case e.configured:
			out[name] = e.channel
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
			c.logger.Error("Channel credentials unreadable by any credentials key", "project", project, "channel", ch.Name)
			continue
		}
		fresh[channelKey{project, ch.Name}] = cachedChannel{channel: ch, configured: true, loadedAt: now}
		out[ch.Name] = ch
	}
	c.mu.Lock()
	if now.Sub(c.sweptAt) > channelTTL { // so made-up names do not grow memory without bound
		maps.DeleteFunc(c.entries, func(_ channelKey, e cachedChannel) bool { return now.Sub(e.loadedAt) >= channelTTL })
		c.sweptAt = now
	}
	maps.Copy(c.entries, fresh)
	c.mu.Unlock()
	return out, nil
}
