package http

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
	"github.com/gin-gonic/gin"
)

// mailNotifier declares what Resend declares and refuses a from without @.
type mailNotifier struct{}

func (mailNotifier) Fields() domain.ProviderFields {
	return domain.ProviderFields{
		Settings:    []domain.Field{{Name: "from", Kind: domain.KindString, Required: true}},
		Credentials: []domain.Field{{Name: "api_key", Kind: domain.KindString, Required: true}},
	}
}

func (mailNotifier) ValidateChannel(settings, _ map[string]any) error {
	if from, _ := settings["from"].(string); !strings.Contains(from, "@") {
		return errors.New("from is not an e-mail address")
	}
	return nil
}

func (mailNotifier) Send(context.Context, domain.ChannelConfig, domain.Message) error { return nil }

// bareNotifier declares nothing, so a Channel on it needs no settings nor credentials.
type bareNotifier struct{}

func (bareNotifier) Fields() domain.ProviderFields                                    { return domain.ProviderFields{} }
func (bareNotifier) ValidateChannel(_, _ map[string]any) error                        { return nil }
func (bareNotifier) Send(context.Context, domain.ChannelConfig, domain.Message) error { return nil }

// testNotifiers is a registry without the fake Provider.
func testNotifiers() map[string]ports.Notifier {
	return map[string]ports.Notifier{"resend": mailNotifier{}, "bare": bareNotifier{}}
}

// withChannels returns a router whose Channels are the fake store given and
// which also knows globexKey.
func withChannels(channels *portstest.Channels) *gin.Engine {
	s := testServices()
	keys := s.Keys.(*portstest.Keys)
	keys.Stored = append(keys.Stored, portstest.Key{Key: domain.Key{ID: "00000000-0000-0000-0000-000000000099", Project: "globex",
		Scope: domain.ScopeManage, Prefix: domain.KeyPrefix(globexKey)}, Hash: domain.HashKey(globexKey)})
	s.Channels = application.NewChannels(channels, testNotifiers())
	return router(newTestLogger(), s)
}

const emailChannel = `{"name": "email", "provider": "resend", "address_label": "email",
	"settings": {"from": "noreply@acme.com"}, "credentials": {"api_key": "re_secret"}, "rate_limit": 2.5}`

func TestIntegratedSystemCreatesAChannelAndGetsItBackWithoutTheCredentials(t *testing.T) {
	before := time.Now().Truncate(time.Microsecond)

	w := postAs(withChannels(&portstest.Channels{}), "/v1/channels", "Bearer "+manageKey, emailChannel)

	if w.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s, want 201", w.Code, w.Body.String())
	}
	if loc := w.Header().Get("Location"); loc != "/v1/channels/email" {
		t.Errorf("Location %q, want /v1/channels/email", loc)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %s: %v", w.Body.String(), err)
	}
	if len(body) != 8 || body["name"] != "email" || body["provider"] != "resend" || body["address_label"] != "email" ||
		body["settings"].(map[string]any)["from"] != "noreply@acme.com" || body["rate_limit"] != 2.5 {
		t.Errorf("body %v, want the read form of the Channel", body)
	}
	for _, field := range []string{"credentials_updated_at", "created_at", "updated_at"} {
		at, err := time.Parse(time.RFC3339Nano, body[field].(string))
		if err != nil || at.Before(before) || at.After(time.Now()) {
			t.Errorf("%s %v (%v), want the moment of the request", field, body[field], err)
		}
	}
	if strings.Contains(w.Body.String(), "re_secret") {
		t.Errorf("body %s carries the credential", w.Body.String())
	}
}

func TestIntegratedSystemCreatingAChannelLeavesItsAuditEntryWithoutTheCredentials(t *testing.T) {
	channels := &portstest.Channels{}

	w := postAs(withChannels(channels), "/v1/channels", "Bearer "+adminKey, emailChannel)

	if w.Code != http.StatusCreated || len(channels.Stored) != 1 || len(channels.Audit) != 1 {
		t.Fatalf("status %d, stored %v, audit %v: want the Channel with one entry", w.Code, channels.Stored, channels.Audit)
	}
	stored := channels.Stored[0]
	if stored.Project != "acme" || stored.Credentials["api_key"] != "re_secret" {
		t.Errorf("stored %+v, want it in acme with the credentials in clear for the store to encrypt", stored)
	}
	entry := channels.Audit[0]
	after, err := json.Marshal(entry.After)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Project != "acme" || entry.Actor != (domain.Actor{Type: "project_key", ID: keyIDs[adminKey]}) || entry.Action != "create" ||
		entry.ResourceType != "channel" || entry.ResourceID != "email" || entry.Before != nil || !entry.OccurredAt.Equal(stored.CreatedAt) {
		t.Errorf("audit entry %+v, want create of channel email by the admin key at the creation instant", entry)
	}
	if string(after) != w.Body.String() {
		t.Errorf("audit after %s, want the read form the client got, %s", after, w.Body.String())
	}
}

func TestIntegratedSystemOmittingSettingsCredentialsAndRateLimitReadsEmptyObjectsAndUnlimited(t *testing.T) {
	channels := &portstest.Channels{}

	w := postAs(withChannels(channels), "/v1/channels", "Bearer "+manageKey, `{"name": "push", "provider": "bare", "address_label": "device"}`)

	if w.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s, want 201", w.Code, w.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if s, ok := body["settings"].(map[string]any); !ok || len(s) != 0 || body["rate_limit"] != nil {
		t.Errorf("settings %v and rate_limit %v, want {} and null", body["settings"], body["rate_limit"])
	}
	if c := channels.Stored[0].Credentials; c == nil || len(c) != 0 {
		t.Errorf("stored credentials %v, want {} for the store to encrypt", c)
	}
}

// fieldErrors is the errors[] of a problem as "field rule" strings.
func fieldErrors(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	var out []string
	errs, _ := problemBody(t, w)["errors"].([]any)
	for _, e := range errs {
		m := e.(map[string]any)
		out = append(out, fmt.Sprint(m["field"], " ", m["rule"]))
	}
	return out
}

func TestIntegratedSystemCreatingAChannelOutOfTheRulesGets400ListingEachFieldAndNothingStored(t *testing.T) {
	for body, want := range map[string][]string{
		`{"name": "E-mail", "provider": "resend", "address_label": "email"}`:                               {"name pattern"},
		`{"name": "", "provider": "resend", "address_label": "email"}`:                                     {"name pattern"},
		`{"name": "` + strings.Repeat("a", 65) + `", "provider": "resend", "address_label": "email"}`:      {"name pattern"},
		`{"name": "email", "provider": "resend", "address_label": "e-mail"}`:                               {"address_label pattern"},
		`{"name": "email", "provider": "resend", "address_label": "1email"}`:                               {"address_label pattern"},
		`{"name": "email", "provider": "resend"}`:                                                          {"address_label pattern"},
		`{"name": "email", "provider": "resend", "address_label": "email", "rate_limit": 0}`:               {"rate_limit gt"},
		`{"name": "email", "provider": "resend", "address_label": "email", "rate_limit": -1}`:              {"rate_limit gt"},
		`{"name": "a/b", "provider": "nope", "address_label": "A", "rate_limit": 0, "settings": {"x": 1}}`: {"name pattern", "address_label pattern", "rate_limit gt"},
	} {
		channels := &portstest.Channels{}

		w := postAs(withChannels(channels), "/v1/channels", "Bearer "+manageKey, body)

		if w.Code != http.StatusBadRequest || problemBody(t, w)["type"] != problemsURL+"validation" {
			t.Errorf("%s: status %d, body %s, want 400 validation", body, w.Code, w.Body.String())
			continue
		}
		if got := fieldErrors(t, w); !slices.Equal(got, want) {
			t.Errorf("%s: errors %q, want %q", body, got, want)
		}
		if len(channels.Stored) != 0 || len(channels.Audit) != 0 {
			t.Errorf("%s: stored %v, want nothing", body, channels.Stored)
		}
	}
}

func TestIntegratedSystemCreatingAChannelTheProviderRefusesGets422ListingEachFieldAndNothingStored(t *testing.T) {
	for body, want := range map[string][]string{
		`{"name": "load", "provider": "fake", "address_label": "email"}`:                                                                              {"provider unknown"},
		`{"name": "load", "address_label": "email"}`:                                                                                                  {"provider unknown"},
		`{"name": "email", "provider": "resend", "address_label": "email"}`:                                                                           {"settings.from required", "credentials.api_key required"},
		`{"name": "email", "provider": "resend", "address_label": "email", "settings": {"from": 1, "reply_to": "x"}, "credentials": {"api_key": ""}}`: {"settings.from kind", "settings.reply_to unknown", "credentials.api_key required"},
	} {
		channels := &portstest.Channels{}

		w := postAs(withChannels(channels), "/v1/channels", "Bearer "+manageKey, body)

		if w.Code != http.StatusUnprocessableEntity || problemBody(t, w)["type"] != problemsURL+"invalid-configuration" {
			t.Errorf("%s: status %d, body %s, want 422 invalid-configuration", body, w.Code, w.Body.String())
			continue
		}
		if got := fieldErrors(t, w); !slices.Equal(got, want) {
			t.Errorf("%s: errors %q, want %q", body, got, want)
		}
		if len(channels.Stored) != 0 || len(channels.Audit) != 0 {
			t.Errorf("%s: stored %v, want nothing", body, channels.Stored)
		}
	}
}

func TestIntegratedSystemCreatingAChannelWhoseProviderValidationFailsGets422WithItsMessage(t *testing.T) {
	channels := &portstest.Channels{}

	w := postAs(withChannels(channels), "/v1/channels", "Bearer "+manageKey, `{"name": "email", "provider": "resend", "address_label": "email",
		"settings": {"from": "noreply"}, "credentials": {"api_key": "re_secret"}}`)

	body := problemBody(t, w)
	if w.Code != http.StatusUnprocessableEntity || body["type"] != problemsURL+"invalid-configuration" ||
		body["detail"] != "from is not an e-mail address" || body["errors"] != nil {
		t.Errorf("status %d, body %v, want 422 invalid-configuration with the Provider's message as detail and no errors", w.Code, body)
	}
	if len(channels.Stored) != 0 {
		t.Errorf("stored %v, want nothing", channels.Stored)
	}
}

func TestIntegratedSystemCreatingANameTakenInItsProjectGets409ButAnotherProjectMayUseIt(t *testing.T) {
	channels := &portstest.Channels{}
	r := withChannels(channels)
	if w := postAs(r, "/v1/channels", "Bearer "+manageKey, emailChannel); w.Code != http.StatusCreated {
		t.Fatalf("first create: status %d, body %s", w.Code, w.Body.String())
	}

	again := postAs(r, "/v1/channels", "Bearer "+adminKey, emailChannel)
	elsewhere := postAs(r, "/v1/channels", "Bearer "+globexKey, emailChannel)

	if again.Code != http.StatusConflict || problemBody(t, again)["type"] != problemsURL+"already-exists" {
		t.Errorf("same Project: status %d, body %s, want 409 already-exists", again.Code, again.Body.String())
	}
	if elsewhere.Code != http.StatusCreated {
		t.Errorf("other Project: status %d, body %s, want 201", elsewhere.Code, elsewhere.Body.String())
	}
	if len(channels.Stored) != 2 || len(channels.Audit) != 2 || channels.Stored[1].Project != "globex" {
		t.Errorf("stored %v, audit %d entries, want acme's and globex's email, one entry each", channels.Stored, len(channels.Audit))
	}
}

// storedChannel is a Channel of project as the store keeps it, credentials in clear.
func storedChannel(project, name string) domain.Channel {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return domain.Channel{Project: project, Name: name, Provider: "resend", AddressLabel: "email",
		Settings: map[string]any{"from": "noreply@acme.com"}, Credentials: map[string]any{"api_key": "re_secret"},
		CredentialsUpdatedAt: at, CreatedAt: at, UpdatedAt: at}
}

func TestIntegratedSystemReadsAChannelOfItsProjectWithoutTheCredentials(t *testing.T) {
	r := withChannels(&portstest.Channels{Stored: []domain.Channel{storedChannel("acme", "email")}})

	w := get(r, "/v1/channels/email", "Bearer "+manageKey)

	want := `{"name":"email","provider":"resend","address_label":"email","settings":{"from":"noreply@acme.com"},"rate_limit":null,` +
		`"credentials_updated_at":"2026-01-02T03:04:05Z","created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z"}`
	if w.Code != http.StatusOK || w.Body.String() != want {
		t.Errorf("status %d, body %s\nwant 200, %s", w.Code, w.Body.String(), want)
	}
}

func TestIntegratedSystemReadingAChannelOfAnotherProjectOrAnyUnknownNameGets404(t *testing.T) {
	r := withChannels(&portstest.Channels{Stored: []domain.Channel{storedChannel("globex", "email")}})
	for _, path := range []string{"/v1/channels/email", "/v1/channels/sms", "/v1/channels/E-mail", "/v1/channels/a%00b"} {
		w := get(r, path, "Bearer "+manageKey)

		if w.Code != http.StatusNotFound || problemBody(t, w)["type"] != problemsURL+"not-found" {
			t.Errorf("%s: status %d, body %s, want 404 not-found", path, w.Code, w.Body.String())
		}
	}
}

func TestIntegratedSystemListsTheChannelsOfItsProjectByNamePageAfterPage(t *testing.T) {
	r := withChannels(&portstest.Channels{Stored: []domain.Channel{storedChannel("acme", "sms"), storedChannel("globex", "b"),
		storedChannel("acme", "e-mail"), storedChannel("acme", "email"), storedChannel("acme", "e0")}})
	var names []string
	path := "/v1/channels?limit=2"
	for range 3 {
		w := get(r, path, "Bearer "+manageKey)
		var p struct {
			Data       []map[string]any `json:"data"`
			NextCursor *string          `json:"next_cursor"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &p); w.Code != http.StatusOK || err != nil {
			t.Fatalf("%s: status %d, body %s", path, w.Code, w.Body.String())
		}
		for _, ch := range p.Data {
			names = append(names, ch["name"].(string))
			if _, ok := ch["credentials"]; ok {
				t.Errorf("listed %v with credentials", ch)
			}
		}
		if p.NextCursor == nil {
			break
		}
		path = "/v1/channels?limit=2&cursor=" + *p.NextCursor
	}
	if want := []string{"e-mail", "e0", "email", "sms"}; !slices.Equal(names, want) {
		t.Errorf("listed %v, want %v: acme's only, by name in byte order", names, want)
	}
}

func TestIntegratedSystemListingChannelsWithAForgedCursorGets400(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/v1/channels", nil)
	forged, _ := json.Marshal(cursor{Filters: filters(&gin.Context{Request: req}), Key: json.RawMessage(`"not a name\u0000"`)})

	w := get(withChannels(&portstest.Channels{}), "/v1/channels?cursor="+base64.RawURLEncoding.EncodeToString(forged), "Bearer "+manageKey)

	if w.Code != http.StatusBadRequest || problemBody(t, w)["detail"] != "cursor does not decode" {
		t.Errorf("status %d, body %s, want 400 cursor does not decode", w.Code, w.Body.String())
	}
}

func TestPublishKeyReachesNoChannelRoute(t *testing.T) {
	r := withChannels(&portstest.Channels{Stored: []domain.Channel{storedChannel("acme", "email")}})
	for _, w := range []*httptest.ResponseRecorder{
		get(r, "/v1/channels", "Bearer "+publishKey),
		get(r, "/v1/channels/email", "Bearer "+publishKey),
		postAs(r, "/v1/channels", "Bearer "+publishKey, `{"name": "sms", "provider": "bare", "address_label": "phone"}`),
	} {
		if w.Code != http.StatusForbidden || problemBody(t, w)["type"] != problemsURL+"forbidden" {
			t.Errorf("status %d, body %s, want 403 forbidden", w.Code, w.Body.String())
		}
	}
}

func TestOperatorSeesNoCredentialNorSettingInTheLogOfChannelWrites(t *testing.T) {
	var logs bytes.Buffer
	s := testServices()
	s.Channels = application.NewChannels(&portstest.Channels{}, testNotifiers())
	r := router(slog.New(slog.NewJSONHandler(&logs, nil)), s)

	for _, body := range []string{
		emailChannel, // 201
		emailChannel, // 409
		`{"name": "other", "provider": "resend", "address_label": "email", "settings": {"from": "noreply@acme.com"}, "credentials": {"api_key": "re_secret", "x": "re_secret"}}`, // 422
	} {
		postAs(r, "/v1/channels", "Bearer "+manageKey, body)
	}
	get(r, "/v1/channels/email", "Bearer "+manageKey)

	if out := logs.String(); strings.Count(out, `"route":"/v1/channels`) != 4 || strings.Contains(out, "re_secret") || strings.Contains(out, "noreply@acme.com") {
		t.Errorf("log %s, want the four requests without the credential nor the from", out)
	}
}
