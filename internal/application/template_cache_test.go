package application

import (
	"testing"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// smsFields is what a Provider declaring only a text declares as content.
var smsFields = []domain.Field{{Name: "text", Kind: domain.KindText, Required: true}}

func TestWorkerSendingAVersionCompilesItOncePerChannelAndProvider(t *testing.T) {
	cache := NewTemplateCache()
	v1 := domain.Template{Project: "acme", Key: "welcome", Version: 1,
		Content: map[string]map[string]string{"email": {"subject": "Oi", "html": "<p>{{.data.name}}</p>"}}}

	if _, errs := cache.Content(v1, "email", "resend", mailFields.Content); errs != nil {
		t.Fatalf("first send: got %v, want it compiled", errs)
	}
	// Only a recompilation would see these fields, which the content does not meet.
	if _, errs := cache.Content(v1, "email", "resend", smsFields); errs != nil {
		t.Errorf("same key: got %v, want the compiled content from the cache", errs)
	}
	// The Channel repointed to another Provider: the declarative check runs again.
	if _, errs := cache.Content(v1, "email", "sms", smsFields); errs == nil {
		t.Errorf("other Provider: got it compiled, want the check against the new fields")
	}
	// A failed check stays in the cache too.
	if _, errs := cache.Content(v1, "email", "sms", mailFields.Content); errs == nil {
		t.Errorf("failed check again: got it compiled, want the cached failure")
	}
	// Another version, Project, key or Channel is another key: compiled anew, it
	// meets the fields given, not the cached content compiled for resend.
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
		if _, errs := cache.Content(k.t, k.channel, "resend", smsFields); errs == nil {
			t.Errorf("%s/%s/%d %s: got the cached content, want it compiled anew", k.t.Project, k.t.Key, k.t.Version, k.channel)
		}
	}
}
