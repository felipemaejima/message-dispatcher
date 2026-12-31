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

func (mailNotifier) Send(context.Context, domain.ChannelConfig, domain.OutboundDelivery) (string, error) {
	return "", nil
}
func (mailNotifier) ParseReports(domain.ChannelConfig, http.Header, []byte) ([]domain.DeliveryReport, error) {
	return nil, domain.ErrNoReports
}

// bareNotifier declares nothing, so a Channel on it needs no settings nor credentials.
type bareNotifier struct{}

func (bareNotifier) Fields() domain.ProviderFields             { return domain.ProviderFields{} }
func (bareNotifier) ValidateChannel(_, _ map[string]any) error { return nil }
func (bareNotifier) Send(context.Context, domain.ChannelConfig, domain.OutboundDelivery) (string, error) {
	return "", nil
}
func (bareNotifier) ParseReports(domain.ChannelConfig, http.Header, []byte) ([]domain.DeliveryReport, error) {
	return nil, domain.ErrNoReports
}

// testNotifiers is a registry without the fake Provider.
func testNotifiers() map[string]ports.Notifier {
	return map[string]ports.Notifier{"resend": mailNotifier{}, "bare": bareNotifier{}}
}

// withChannels returns a router whose Channels are the fake store given and
// which also knows globexKey.
func withChannels(channels ports.Channels) *gin.Engine {
	s := testServices()
	keys := s.Keys.(*portstest.Keys)
	keys.Stored = append(keys.Stored, portstest.Key{Key: domain.Key{ID: "00000000-0000-0000-0000-000000000099", Project: "globex",
		Scope: domain.ScopeManage, Prefix: domain.KeyPrefix(globexKey)}, Hash: domain.HashKey(globexKey)})
	s.Channels = application.NewChannels(channels, &portstest.Templates{}, testNotifiers())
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
		`{"name": "E-mail", "provider": "resend", "address_label": "email"}`:                                {"name pattern"},
		`{"name": "", "provider": "resend", "address_label": "email"}`:                                      {"name pattern"},
		`{"name": "` + strings.Repeat("a", 65) + `", "provider": "resend", "address_label": "email"}`:       {"name pattern"},
		`{"name": "email", "provider": "resend", "address_label": "e-mail"}`:                                {"address_label pattern"},
		`{"name": "email", "provider": "resend", "address_label": "1email"}`:                                {"address_label pattern"},
		`{"name": "email", "provider": "resend"}`:                                                           {"address_label pattern"},
		`{"name": "email", "provider": "resend", "address_label": "email", "rate_limit": 0}`:                {"rate_limit gt"},
		`{"name": "email", "provider": "resend", "address_label": "email", "rate_limit": -1}`:               {"rate_limit gt"},
		`{"name": "a/b", "provider": "nope", "address_label": "A", "rate_limit": 0, "settings": {"x": 1}}`:  {"name pattern", "address_label pattern", "rate_limit gt"},
		`{"name": "load", "provider": "bare", "address_label": "email", "settings": {"latency_ms": 1e999}}`: {"<nil> json"},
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
		`{"name": "load", "provider": "fake", "address_label": "email"}`:                                                                                               {"provider unknown"},
		`{"name": "load", "address_label": "email"}`:                                                                                                                   {"provider unknown"},
		`{"name": "email", "provider": "resend", "address_label": "email"}`:                                                                                            {"settings.from required", "credentials.api_key required"},
		`{"name": "email", "provider": "resend", "address_label": "email", "settings": {"from": 1, "reply_to": "x"}, "credentials": {"api_key": ""}}`:                  {"settings.from kind", "settings.reply_to unknown", "credentials.api_key required"},
		`{"name": "email", "provider": "resend", "address_label": "email", "settings": {"from": "no\u0000reply", "x\u0000": 1}, "credentials": {"api_key": "\u0000"}}`: {"settings.from nul", "settings.x\x00 unknown", "credentials.api_key nul"},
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
		patchAs(r, "/v1/channels/email", "Bearer "+publishKey, `{"rate_limit": 1}`),
		deleteAs(r, "/v1/channels/email", "Bearer "+publishKey),
	} {
		if w.Code != http.StatusForbidden || problemBody(t, w)["type"] != problemsURL+"forbidden" {
			t.Errorf("status %d, body %s, want 403 forbidden", w.Code, w.Body.String())
		}
	}
}

func TestOperatorSeesNoCredentialNorSettingInTheLogOfChannelWrites(t *testing.T) {
	var logs bytes.Buffer
	s := testServices()
	s.Channels = application.NewChannels(&portstest.Channels{}, &portstest.Templates{}, testNotifiers())
	r := router(slog.New(slog.NewJSONHandler(&logs, atDebug)), s)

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

func patchAs(r http.Handler, path, authorization, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPatch, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authorization)
	return do(r, req)
}

func TestIntegratedSystemPatchingOnlyTheAddressLabelKeepsSettingsAndCredentialsAndAuditsTheUpdate(t *testing.T) {
	channels := &portstest.Channels{Stored: []domain.Channel{storedChannel("acme", "email")}}
	before := time.Now().Truncate(time.Microsecond)

	w := patchAs(withChannels(channels), "/v1/channels/email", "Bearer "+manageKey, `{"address_label": "work_email"}`)

	if w.Code != http.StatusOK {
		t.Fatalf("status %d, body %s, want 200", w.Code, w.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body["address_label"] != "work_email" || body["settings"].(map[string]any)["from"] != "noreply@acme.com" ||
		body["credentials_updated_at"] != "2026-01-02T03:04:05Z" || body["created_at"] != "2026-01-02T03:04:05Z" {
		t.Errorf("body %v, want the new address_label, the same settings and the same credentials_updated_at", body)
	}
	if at, err := time.Parse(time.RFC3339Nano, body["updated_at"].(string)); err != nil || at.Before(before) {
		t.Errorf("updated_at %v, want the moment of the request", body["updated_at"])
	}
	stored := channels.Stored[0]
	if stored.AddressLabel != "work_email" || stored.Credentials["api_key"] != "re_secret" {
		t.Errorf("stored %+v, want the new address_label and the same credentials", stored)
	}
	if len(channels.Audit) != 1 {
		t.Fatalf("audit %v, want one entry", channels.Audit)
	}
	entry := channels.Audit[0]
	beforeJSON, _ := json.Marshal(entry.Before)
	afterJSON, _ := json.Marshal(entry.After)
	if entry.Action != "update" || entry.ResourceType != "channel" || entry.ResourceID != "email" || entry.Project != "acme" ||
		!strings.Contains(string(beforeJSON), `"address_label":"email"`) || string(afterJSON) != w.Body.String() {
		t.Errorf("audit %+v (before %s, after %s), want update of channel email, before the old read form, after the new one", entry, beforeJSON, afterJSON)
	}
	if strings.Contains(string(beforeJSON)+string(afterJSON), "re_secret") {
		t.Errorf("audit carries the credential")
	}
}

func TestIntegratedSystemPatchingSettingsReplacesThemWholeAndNullRateLimitBringsBackUnlimited(t *testing.T) {
	limited := storedChannel("acme", "email")
	rate := 2.5
	limited.RateLimit = &rate
	limited.Settings = map[string]any{"from": "noreply@acme.com", "reply_to": "x"}
	channels := &portstest.Channels{Stored: []domain.Channel{limited}}
	r := withChannels(channels)

	w := patchAs(r, "/v1/channels/email", "Bearer "+manageKey, `{"rate_limit": null}`)

	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusOK || body["rate_limit"] != nil || channels.Stored[0].RateLimit != nil {
		t.Errorf("status %d, body %s, want 200 with rate_limit null", w.Code, w.Body.String())
	}

	w = patchAs(r, "/v1/channels/email", "Bearer "+manageKey, `{"settings": {"from": "hello@acme.com"}}`)

	if s := channels.Stored[0].Settings; w.Code != http.StatusOK || len(s) != 1 || s["from"] != "hello@acme.com" {
		t.Errorf("status %d, settings %v, want 200 with only the from sent", w.Code, s)
	}
}

func TestIntegratedSystemPatchingAChannelOutOfTheRulesGets400ListingEachFieldAndNothingStored(t *testing.T) {
	for body, want := range map[string][]string{
		`{"name": "other"}`:                                     {"<nil> unknown"},
		`{"provider": "bare"}`:                                  {"settings required", "credentials required"},
		`{"provider": "bare", "settings": {}}`:                  {"credentials required"},
		`{"provider": "bare", "credentials": {"api_key": "x"}}`: {"settings required"},
		`{"address_label": "E-mail", "rate_limit": 0}`:          {"address_label pattern", "rate_limit gt"},
		`{"address_label": null}`:                               {"address_label pattern"},
		`{"address_label": "E-mail", "provider": "bare"}`:       {"address_label pattern"},
		`{"rate_limit": "fast"}`:                                {"<nil> json"},
	} {
		channels := &portstest.Channels{Stored: []domain.Channel{storedChannel("acme", "email")}}

		w := patchAs(withChannels(channels), "/v1/channels/email", "Bearer "+manageKey, body)

		if w.Code != http.StatusBadRequest || problemBody(t, w)["type"] != problemsURL+"validation" {
			t.Errorf("%s: status %d, body %s, want 400 validation", body, w.Code, w.Body.String())
			continue
		}
		if got := fieldErrors(t, w); !slices.Equal(got, want) {
			t.Errorf("%s: errors %q, want %q", body, got, want)
		}
		if len(channels.Audit) != 0 || channels.Stored[0].AddressLabel != "email" {
			t.Errorf("%s: stored %v, want nothing changed", body, channels.Stored)
		}
	}
}

func TestIntegratedSystemResendingItsWholeFormWithTheSameProviderNeedsNoCredentials(t *testing.T) {
	unreadable := storedChannel("acme", "lost")
	unreadable.Credentials, unreadable.Unreadable = nil, true
	gone := storedChannel("acme", "load")
	gone.Provider, gone.Settings, gone.Credentials = "fake", map[string]any{}, map[string]any{}
	channels := &portstest.Channels{Stored: []domain.Channel{storedChannel("acme", "email"), unreadable, gone}}
	r := withChannels(channels)

	for path, body := range map[string]string{
		"/v1/channels/email": `{"provider": "resend", "address_label": "mail", "settings": {"from": "hello@acme.com"}, "rate_limit": 5}`,
		"/v1/channels/lost":  `{"provider": "resend", "address_label": "mail", "rate_limit": 5}`,
		"/v1/channels/load":  `{"provider": "fake", "address_label": "mail", "rate_limit": 5}`,
	} {
		w := patchAs(r, path, "Bearer "+manageKey, body)

		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"address_label":"mail"`) {
			t.Errorf("%s %s: status %d, body %s, want 200 with the new address_label", path, body, w.Code, w.Body.String())
		}
	}
	if stored := channels.Stored[0]; stored.Settings["from"] != "hello@acme.com" || stored.Credentials["api_key"] != "re_secret" {
		t.Errorf("stored %+v, want the new from and the credentials kept", stored)
	}
}

func TestIntegratedSystemSwappingTheProviderOfAChannelThatDoesNotExistGets404(t *testing.T) {
	w := patchAs(withChannels(&portstest.Channels{}), "/v1/channels/email", "Bearer "+manageKey, `{"provider": "bare"}`)

	if w.Code != http.StatusNotFound {
		t.Errorf("status %d, body %s, want 404", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemPatchingWithoutFieldsGetsTheChannelAndNothingIsWritten(t *testing.T) {
	channels := &portstest.Channels{Stored: []domain.Channel{storedChannel("acme", "email")}}

	w := patchAs(withChannels(channels), "/v1/channels/email", "Bearer "+manageKey, `{}`)

	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"updated_at":"2026-01-02T03:04:05Z"`) || len(channels.Audit) != 0 {
		t.Errorf("status %d, body %s, audit %v: want 200 with the Channel as it was and no audit entry", w.Code, w.Body.String(), channels.Audit)
	}
}

func TestIntegratedSystemPatchingAChannelOfAnotherProjectGets404(t *testing.T) {
	channels := &portstest.Channels{Stored: []domain.Channel{storedChannel("globex", "email")}}
	r := withChannels(channels)
	for _, path := range []string{"/v1/channels/email", "/v1/channels/E-mail"} {
		for _, body := range []string{`{}`, `{"rate_limit": 1}`} {
			w := patchAs(r, path, "Bearer "+manageKey, body)

			if w.Code != http.StatusNotFound {
				t.Errorf("%s %s: status %d, body %s, want 404", path, body, w.Code, w.Body.String())
			}
		}
	}
	if len(channels.Audit) != 0 {
		t.Errorf("audit %v, want none", channels.Audit)
	}
}

func TestIntegratedSystemSendingCredentialsMovesCredentialsUpdatedAtEvenWithTheSameValues(t *testing.T) {
	channels := &portstest.Channels{Stored: []domain.Channel{storedChannel("acme", "email")}}

	w := patchAs(withChannels(channels), "/v1/channels/email", "Bearer "+manageKey, `{"credentials": {"api_key": "re_secret"}}`)

	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"credentials_updated_at":"2026-01-02T03:04:05Z"`) ||
		strings.Contains(w.Body.String(), "re_secret") {
		t.Errorf("status %d, body %s, want 200 with a new credentials_updated_at and no credential", w.Code, w.Body.String())
	}
	if stored := channels.Stored[0]; !stored.CredentialsUpdatedAt.Equal(stored.UpdatedAt) {
		t.Errorf("stored %+v, want credentials_updated_at = updated_at, the moment of the request", stored)
	}
}

func TestIntegratedSystemPatchingAChannelWhoseCredentialsNoKeyDecryptsGets422UntilItSendsNewOnes(t *testing.T) {
	unreadable := storedChannel("acme", "email")
	unreadable.Credentials, unreadable.Unreadable = nil, true
	channels := &portstest.Channels{Stored: []domain.Channel{unreadable}}
	r := withChannels(channels)

	w := patchAs(r, "/v1/channels/email", "Bearer "+manageKey, `{"settings": {"from": "hello@acme.com"}}`)

	if w.Code != http.StatusUnprocessableEntity || problemBody(t, w)["type"] != problemsURL+"invalid-configuration" ||
		!slices.Equal(fieldErrors(t, w), []string{"credentials unreadable"}) {
		t.Errorf("settings only: status %d, body %s, want 422 with credentials unreadable", w.Code, w.Body.String())
	}

	if w := patchAs(r, "/v1/channels/email", "Bearer "+manageKey, `{"rate_limit": 3}`); w.Code != http.StatusOK || !channels.Stored[0].Unreadable {
		t.Errorf("rate_limit only: status %d, body %s, want 200 and the credentials still unreadable", w.Code, w.Body.String())
	}

	w = patchAs(r, "/v1/channels/email", "Bearer "+manageKey, `{"settings": {"from": "hello@acme.com"}, "credentials": {"api_key": "re_new"}}`)

	if stored := channels.Stored[0]; w.Code != http.StatusOK || stored.Unreadable || stored.Credentials["api_key"] != "re_new" {
		t.Errorf("new credentials: status %d, stored %+v, want 200 and the new credentials readable", w.Code, stored)
	}
}

func TestIntegratedSystemPatchingIsCheckedByTheProviderOverTheResult(t *testing.T) {
	for body, want := range map[string]string{
		`{"credentials": {}}`:                                                  "credentials.api_key required",
		`{"settings": {"from": "x@y", "cc": 1}}`:                               "settings.cc unknown",
		`{"provider": "bare", "settings": {"from": "x@y"}, "credentials": {}}`: "settings.from unknown",
		`{"provider": "", "settings": {}, "credentials": {}}`:                  "provider unknown",
		`{"settings": {"from": "no\u0000reply"}}`:                              "settings.from nul",
		`{"credentials": {"api_key": "re_\u0000"}}`:                            "credentials.api_key nul",
	} {
		channels := &portstest.Channels{Stored: []domain.Channel{storedChannel("acme", "email")}}

		w := patchAs(withChannels(channels), "/v1/channels/email", "Bearer "+manageKey, body)

		if got := fieldErrors(t, w); w.Code != http.StatusUnprocessableEntity || !slices.Equal(got, []string{want}) {
			t.Errorf("%s: status %d, errors %q, want 422 with %q", body, w.Code, got, want)
		}
		if len(channels.Audit) != 0 {
			t.Errorf("%s: audit %v, want nothing written", body, channels.Audit)
		}
	}

	channels := &portstest.Channels{Stored: []domain.Channel{storedChannel("acme", "email")}}
	r := withChannels(channels)

	w := patchAs(r, "/v1/channels/email", "Bearer "+manageKey, `{"settings": {"from": "noreply"}}`)

	if w.Code != http.StatusUnprocessableEntity || problemBody(t, w)["detail"] != "from is not an e-mail address" {
		t.Errorf("from refused: status %d, body %s, want 422 with the Provider's message", w.Code, w.Body.String())
	}

	w = patchAs(r, "/v1/channels/email", "Bearer "+manageKey, `{"provider": "bare", "settings": null, "credentials": {}}`)

	if stored := channels.Stored[0]; w.Code != http.StatusOK || stored.Provider != "bare" || len(stored.Settings) != 0 || len(stored.Credentials) != 0 {
		t.Errorf("repoint: status %d, body %s, stored %+v, want 200 on bare with empty settings and credentials", w.Code, w.Body.String(), stored)
	}
}

func TestIntegratedSystemWithAChannelOfAProviderOutOfTheRegistryMayOnlyRelabelRelimitOrDeleteIt(t *testing.T) {
	gone := storedChannel("acme", "load")
	gone.Provider, gone.Settings, gone.Credentials = "fake", map[string]any{}, map[string]any{}
	channels := &portstest.Channels{Stored: []domain.Channel{gone, storedChannel("acme", "email")}}
	r := withChannels(channels)

	for path, body := range map[string]string{
		"/v1/channels/load":  `{"settings": {"latency_ms": 5}}`,
		"/v1/channels/load#": `{"credentials": {}}`,
		"/v1/channels/email": `{"provider": "fake", "settings": {}, "credentials": {}}`,
	} {
		w := patchAs(r, strings.TrimSuffix(path, "#"), "Bearer "+manageKey, body)

		if w.Code != http.StatusUnprocessableEntity || !slices.Equal(fieldErrors(t, w), []string{"provider unknown"}) {
			t.Errorf("%s %s: status %d, body %s, want 422 provider unknown", path, body, w.Code, w.Body.String())
		}
	}
	for _, body := range []string{`{"address_label": "phone"}`, `{"rate_limit": 10}`} {
		if w := patchAs(r, "/v1/channels/load", "Bearer "+manageKey, body); w.Code != http.StatusOK {
			t.Errorf("%s: status %d, body %s, want 200", body, w.Code, w.Body.String())
		}
	}
	if w := deleteAs(r, "/v1/channels/load", "Bearer "+manageKey); w.Code != http.StatusNoContent {
		t.Errorf("delete: status %d, body %s, want 204", w.Code, w.Body.String())
	}
}

// racedChannels runs race once, right after the first read of a Channel: another
// request writing between a PATCH's read and its write.
type racedChannels struct {
	*portstest.Channels
	race func()
}

func (c *racedChannels) Channel(ctx context.Context, project, name string) (domain.Channel, error) {
	ch, err := c.Channels.Channel(ctx, project, name)
	if race := c.race; race != nil {
		c.race = nil
		race()
	}
	return ch, err
}

func TestIntegratedSystemPatchingAChannelAnotherPatchChangedMeanwhileIsCheckedAgainstTheNewOne(t *testing.T) {
	channels := &racedChannels{Channels: &portstest.Channels{Stored: []domain.Channel{storedChannel("acme", "email")}}}
	r := withChannels(channels)
	channels.race = func() {
		if w := patchAs(r, "/v1/channels/email", "Bearer "+manageKey, `{"provider": "bare", "settings": {}, "credentials": {}}`); w.Code != http.StatusOK {
			t.Fatalf("competing repoint: status %d, body %s, want 200", w.Code, w.Body.String())
		}
	}

	w := patchAs(r, "/v1/channels/email", "Bearer "+manageKey, `{"settings": {"from": "x@y"}}`)

	if got := fieldErrors(t, w); w.Code != http.StatusUnprocessableEntity || !slices.Equal(got, []string{"settings.from unknown"}) {
		t.Errorf("status %d, body %s, want 422 settings.from unknown, decided on the repointed Channel", w.Code, w.Body.String())
	}
	if stored := channels.Stored[0]; stored.Provider != "bare" || len(stored.Settings) != 0 || len(channels.Audit) != 1 {
		t.Errorf("stored %+v, audit %d entries, want the competing repoint alone", stored, len(channels.Audit))
	}
}

func TestIntegratedSystemPatchingAChannelLastWrittenByAReplicaWithItsClockAheadStillMovesUpdatedAtForward(t *testing.T) {
	ahead := storedChannel("acme", "email")
	ahead.UpdatedAt = time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	channels := &portstest.Channels{Stored: []domain.Channel{ahead}}

	w := patchAs(withChannels(channels), "/v1/channels/email", "Bearer "+manageKey, `{"address_label": "phone"}`)

	if want := ahead.UpdatedAt.Add(time.Microsecond); w.Code != http.StatusOK || !channels.Stored[0].UpdatedAt.Equal(want) {
		t.Errorf("status %d, updated_at %v, want 200 and %v, 1µs past the one read", w.Code, channels.Stored[0].UpdatedAt, want)
	}
}

func TestIntegratedSystemDeletesAChannelFreeingItsNameAtOnceAndAuditsIt(t *testing.T) {
	channels := &portstest.Channels{Stored: []domain.Channel{storedChannel("acme", "email")}}
	r := withChannels(channels)

	w := deleteAs(r, "/v1/channels/email", "Bearer "+adminKey)

	if w.Code != http.StatusNoContent || w.Body.Len() != 0 || len(channels.Stored) != 0 {
		t.Fatalf("status %d, body %s, stored %v, want 204 and the Channel gone", w.Code, w.Body.String(), channels.Stored)
	}
	entry := channels.Audit[0]
	before, _ := json.Marshal(entry.Before)
	if entry.Action != "delete" || entry.ResourceType != "channel" || entry.ResourceID != "email" || entry.Project != "acme" ||
		entry.After != nil || entry.Actor != (domain.Actor{Type: "project_key", ID: keyIDs[adminKey]}) ||
		!strings.Contains(string(before), `"name":"email"`) || strings.Contains(string(before), "re_secret") {
		t.Errorf("audit %+v (before %s), want delete of channel email with the read form before and no after", entry, before)
	}
	if w := get(r, "/v1/channels/email", "Bearer "+manageKey); w.Code != http.StatusNotFound {
		t.Errorf("read after delete: status %d, want 404", w.Code)
	}
	if w := postAs(r, "/v1/channels", "Bearer "+manageKey, emailChannel); w.Code != http.StatusCreated {
		t.Errorf("create again: status %d, body %s, want 201", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemDeletingAChannelOfAnotherProjectOrAnyUnknownNameGets404(t *testing.T) {
	channels := &portstest.Channels{Stored: []domain.Channel{storedChannel("globex", "email")}}
	r := withChannels(channels)
	for _, path := range []string{"/v1/channels/email", "/v1/channels/sms", "/v1/channels/E-mail"} {
		if w := deleteAs(r, path, "Bearer "+manageKey); w.Code != http.StatusNotFound || problemBody(t, w)["type"] != problemsURL+"not-found" {
			t.Errorf("%s: status %d, body %s, want 404 not-found", path, w.Code, w.Body.String())
		}
	}
	if len(channels.Stored) != 1 || len(channels.Audit) != 0 {
		t.Errorf("stored %v, audit %v, want globex's Channel untouched", channels.Stored, channels.Audit)
	}
}
