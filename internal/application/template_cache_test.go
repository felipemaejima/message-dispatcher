package application

import (
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// smsNotifier is a Provider declaring only a text as content.
type smsNotifier struct{ *recordingNotifier }

func (smsNotifier) Fields() domain.ProviderFields {
	return domain.ProviderFields{Content: []domain.Field{{Name: "text", Kind: domain.KindText, Required: true}}}
}

func TestWorkerSendingAVersionCompilesItOncePerChannelAndProvider(t *testing.T) {
	mail, sms := &recordingNotifier{}, smsNotifier{&recordingNotifier{}}
	registry := map[string]ports.Notifier{"resend": mail, "sms": sms}
	cache := NewTemplateCache(registry)
	v1 := domain.Template{Project: "acme", Key: "welcome", Version: 1,
		Content: map[string]map[string]string{"email": {"subject": "Oi", "html": "<p>{{.data.name}}</p>"}}}

	if _, errs := cache.Content(v1, "email", "resend"); errs != nil {
		t.Fatalf("first send: got %v, want it compiled", errs)
	}
	// Only a recompilation would see the fields of sms, which the content does not meet.
	registry["resend"] = sms
	if _, errs := cache.Content(v1, "email", "resend"); errs != nil {
		t.Errorf("same key: got %v, want the compiled content from the cache", errs)
	}
	// The Channel repointed to another Provider: the declarative check runs again.
	if _, errs := cache.Content(v1, "email", "sms"); errs == nil {
		t.Errorf("other Provider: got it compiled, want the check against the new fields")
	}
	// A failed check stays in the cache too.
	registry["sms"] = mail
	if _, errs := cache.Content(v1, "email", "sms"); errs == nil {
		t.Errorf("failed check again: got it compiled, want the cached failure")
	}
	// Another version, Project, key or Channel is another key: compiled anew, it
	// meets the fields resend declares now, not the cached content.
	both := map[string]map[string]string{"email": v1.Content["email"], "mail2": v1.Content["email"]}
	for _, k := range []struct {
		t       domain.Template
		channel string
	}{
		{domain.Template{Project: "acme", Key: "welcome", Version: 2, Content: v1.Content}, "email"},
		{domain.Template{Project: "globex", Key: "welcome", Version: 1, Content: v1.Content}, "email"},
		{domain.Template{Project: "acme", Key: "other", Version: 1, Content: v1.Content}, "email"},
		{domain.Template{Project: "acme", Key: "welcome", Version: 1, Content: both}, "mail2"},
	} {
		if _, errs := cache.Content(k.t, k.channel, "resend"); errs == nil {
			t.Errorf("%s/%s/%d %s: got the cached content, want it compiled anew", k.t.Project, k.t.Key, k.t.Version, k.channel)
		}
	}
}

// gateNotifier is a Provider whose Fields, which a compilation reads once,
// counts the call, signals entered on the first and waits for release.
type gateNotifier struct {
	*recordingNotifier
	calls            atomic.Int32
	entered, release chan struct{}
}

func (g *gateNotifier) Fields() domain.ProviderFields {
	if g.calls.Add(1) == 1 {
		close(g.entered)
	}
	<-g.release
	return g.recordingNotifier.Fields()
}

func TestWorkerSendingTwoKeysAtOnceCompilesEachOnceWithoutOneWaitingForTheOther(t *testing.T) {
	gate := &gateNotifier{recordingNotifier: &recordingNotifier{}, entered: make(chan struct{}), release: make(chan struct{})}
	cache := NewTemplateCache(map[string]ports.Notifier{"slow": gate, "resend": &recordingNotifier{}})
	v1 := domain.Template{Project: "acme", Key: "welcome", Version: 1,
		Content: map[string]map[string]string{"email": {"subject": "Oi", "html": "<p>oi</p>"}}}
	var slow sync.WaitGroup
	for range 8 {
		slow.Go(func() { cache.Content(v1, "email", "slow") })
	}
	<-gate.entered

	done := make(chan struct{})
	go func() { cache.Content(v1, "email", "resend"); close(done) }()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("other key: still waiting for the compilation in progress, want it compiled meanwhile")
	}
	close(gate.release)
	slow.Wait()
	if n := gate.calls.Load(); n != 1 {
		t.Errorf("8 concurrent sends of one key: %d compilations, want 1", n)
	}
}

func TestWorkerSendingThroughAProviderOutOfTheRegistrySeesTheChannelUnknown(t *testing.T) {
	cache := NewTemplateCache(map[string]ports.Notifier{})
	v1 := domain.Template{Project: "acme", Key: "welcome", Version: 1,
		Content: map[string]map[string]string{"email": {"subject": "Oi", "html": "<p>oi</p>"}}}

	_, errs := cache.Content(v1, "email", "gone")

	if want := (domain.FieldErrors{{Rule: "unknown"}}); !reflect.DeepEqual(errs, want) {
		t.Errorf("got %v, want %v", errs, want)
	}
}
