package application

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
)

// countedChannels is the in-memory port, recording the names of each query.
type countedChannels struct {
	*portstest.Channels
	queries [][]string
	fail    error  // the next query fails with it
	during  func() // runs once inside the next query
}

func (c *countedChannels) ChannelsByName(ctx context.Context, project string, names []string) ([]domain.Channel, error) {
	c.queries = append(c.queries, slices.Sorted(slices.Values(names)))
	if during := c.during; during != nil {
		c.during = nil
		during()
	}
	if err := c.fail; err != nil {
		c.fail = nil
		return nil, err
	}
	return c.Channels.ChannelsByName(ctx, project, names)
}

// acmeChannels stores the Channels email and sms of acme, and sms of globex.
func acmeChannels() *countedChannels {
	return &countedChannels{Channels: &portstest.Channels{Stored: []domain.Channel{
		{Project: "acme", Name: "email", Provider: "resend", Credentials: map[string]any{"api_key": "re_acme"}},
		{Project: "acme", Name: "sms", Provider: "fake", Credentials: map[string]any{}},
		{Project: "globex", Name: "sms", Provider: "fake", Credentials: map[string]any{}},
	}}}
}

func discardLogger() *slog.Logger { return slog.New(slog.NewJSONHandler(io.Discard, nil)) }

// resolve has the worker resolve names of project, failing the test on error,
// and returns the configured names.
func resolve(t *testing.T, cache *ChannelCache, project string, names ...string) []string {
	t.Helper()
	got, err := cache.Channels(context.Background(), project, names)
	if err != nil {
		t.Fatalf("resolving %v: %v", names, err)
	}
	return slices.Sorted(maps.Keys(got))
}

func TestWorkerResolvesEveryChannelOfAPublicationInOneQuery(t *testing.T) {
	store := acmeChannels()
	cache := NewChannelCache(store, discardLogger())

	got, err := cache.Channels(context.Background(), "acme", []string{"sms", "email", "missing", "sms"})

	if err != nil || len(got) != 2 || got["email"].Credentials["api_key"] != "re_acme" || got["sms"].Provider != "fake" {
		t.Errorf("resolved %+v (%v), want email and sms of acme", got, err)
	}
	if want := [][]string{{"email", "missing", "sms"}}; !slices.EqualFunc(store.queries, want, slices.Equal) {
		t.Errorf("queries %v, want %v", store.queries, want)
	}
}

func TestWorkerResolvesTheSameChannelsAgainWithin30sWithoutQuerying(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := acmeChannels()
		cache := NewChannelCache(store, discardLogger())
		resolve(t, cache, "acme", "email", "missing")

		time.Sleep(29 * time.Second)
		got := resolve(t, cache, "acme", "missing", "email")

		if want := []string{"email"}; !slices.Equal(got, want) {
			t.Errorf("resolved %v, want %v", got, want)
		}
		if len(store.queries) != 1 {
			t.Errorf("queries %v, want only the first: the missing name is kept too", store.queries)
		}
	})
}

func TestWorkerReloadsOnlyTheChannelsLoadedMoreThan30sAgo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := acmeChannels()
		cache := NewChannelCache(store, discardLogger())
		resolve(t, cache, "acme", "email")
		time.Sleep(20 * time.Second)
		resolve(t, cache, "acme", "email", "sms")
		store.Stored = store.Stored[1:] // the Project deletes email, and sms with it
		store.Stored[0].Provider = "resend"

		time.Sleep(11 * time.Second)
		got, err := cache.Channels(context.Background(), "acme", []string{"email", "sms"})

		if err != nil || len(got) != 1 || got["sms"].Provider != "fake" {
			t.Errorf("resolved %+v (%v), want sms still from the cache and email already deleted", got, err)
		}
		if want := [][]string{{"email"}, {"sms"}, {"email"}}; !slices.EqualFunc(store.queries, want, slices.Equal) {
			t.Errorf("queries %v, want %v", store.queries, want)
		}
	})
}

func TestWorkerTreatsAChannelWithUnreadableCredentialsAsNotConfiguredAndLogsEachLoad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := acmeChannels()
		store.Stored[0].Credentials, store.Stored[0].Unreadable = nil, true
		var logs bytes.Buffer
		cache := NewChannelCache(store, slog.New(slog.NewJSONHandler(&logs, nil)))

		got := resolve(t, cache, "acme", "email", "sms")
		resolve(t, cache, "acme", "email")
		time.Sleep(31 * time.Second)
		resolve(t, cache, "acme", "email")

		if want := []string{"sms"}; !slices.Equal(got, want) {
			t.Errorf("resolved %v, want %v: an unreadable email is not configured", got, want)
		}
		if len(store.queries) != 2 {
			t.Errorf("queries %v, want two: the unreadable one is kept too", store.queries)
		}
		lines := bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n"))
		if len(lines) != 2 {
			t.Fatalf("logs %q, want one per load", logs.String())
		}
		for _, line := range lines {
			var entry map[string]any
			if err := json.Unmarshal(line, &entry); err != nil || entry["level"] != "ERROR" || entry["project"] != "acme" || entry["channel"] != "email" {
				t.Errorf("log %s (%v), want error with project and channel", line, err)
			}
		}
	})
}

func TestWorkersCacheKeepsOnlyTheNamesAskedForInTheLast30s(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := NewChannelCache(acmeChannels(), discardLogger())
		resolve(t, cache, "acme", "email", "made-up-1")
		resolve(t, cache, "globex", "sms", "made-up-2")

		time.Sleep(31 * time.Second)
		resolve(t, cache, "acme", "sms")

		if got, want := slices.Collect(maps.Keys(cache.entries)), []channelKey{{"acme", "sms"}}; !slices.Equal(got, want) {
			t.Errorf("cache holds %v, want only %v: expired entries leave on a miss", got, want)
		}
	})
}

func TestWorkerTreatsANameOutOfTheRuleAsNotConfiguredWithoutAskingTheDatabase(t *testing.T) {
	store := acmeChannels()
	cache := NewChannelCache(store, discardLogger())

	got := resolve(t, cache, "acme", "email", "e\x00mail", "Email")
	resolve(t, cache, "acme", "e\x00mail")

	if want := []string{"email"}; !slices.Equal(got, want) {
		t.Errorf("resolved %v, want %v", got, want)
	}
	if want := [][]string{{"email"}}; !slices.EqualFunc(store.queries, want, slices.Equal) {
		t.Errorf("queries %v, want %v: the database does not even store a NUL", store.queries, want)
	}
}

func TestWorkerRetriesTheQueryAfterTheDatabaseFails(t *testing.T) {
	store := acmeChannels()
	store.fail = errors.New("connection refused")
	cache := NewChannelCache(store, discardLogger())

	if _, err := cache.Channels(context.Background(), "acme", []string{"email"}); err == nil {
		t.Fatal("resolved without error with the database down")
	}
	got := resolve(t, cache, "acme", "email")

	if want := []string{"email"}; !slices.Equal(got, want) || len(store.queries) != 2 {
		t.Errorf("resolved %v with queries %v, want %v in a second query: the failure is not kept", got, store.queries, want)
	}
}

func TestWorkerReloadingAChannelAppliesItsNewRateToTheBucketItAlreadyHas(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := acmeChannels()
		slow, slower := 0.01, 0.02 // a token every 100 s, then every 50 s
		store.Stored[0].RateLimit = &slow
		cache := NewChannelCache(store, discardLogger())
		before, _ := cache.Channels(context.Background(), "acme", []string{"email", "sms"})
		before["email"].Limiter.Reserve() // a send spends the only token
		store.Stored[0].RateLimit = &slower

		time.Sleep(31 * time.Second)
		after, _ := cache.Channels(context.Background(), "acme", []string{"email", "sms"})

		if l := after["email"].Limiter; l != before["email"].Limiter || l.Limit() != 0.02 || l.Burst() != 1 || l.Tokens() >= 1 {
			t.Errorf("email's limiter %p (limit %v, burst %d, tokens %v), want the same %p at 0.02 with burst 1, still short of a token",
				l, l.Limit(), l.Burst(), l.Tokens(), before["email"].Limiter)
		}
		if after["sms"].Limiter != nil {
			t.Errorf("sms has a limiter, want none: its rate_limit is null")
		}
		if len(store.queries) != 2 {
			t.Errorf("queries %v, want the reload to have queried", store.queries)
		}
	})
}

func TestWorkerReloadingAChannelWhileAnotherLookupSweepsItKeepsTheBucketItHad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := acmeChannels()
		slow := 0.01
		store.Stored[0].RateLimit = &slow
		cache := NewChannelCache(store, discardLogger())
		before, _ := cache.Channels(context.Background(), "acme", []string{"email"})
		before["email"].Limiter.Reserve() // a send spends the only token

		time.Sleep(31 * time.Second)
		store.during = func() { resolve(t, cache, "acme", "sms") } // its miss sweeps the expired email
		after, _ := cache.Channels(context.Background(), "acme", []string{"email"})

		if l := after["email"].Limiter; l != before["email"].Limiter || after["email"].Slots != before["email"].Slots {
			t.Errorf("email's limiter %p and slots %p, want the same %p and %p: a fresh bucket would allow an extra send",
				l, after["email"].Slots, before["email"].Limiter, before["email"].Slots)
		}
	})
}
