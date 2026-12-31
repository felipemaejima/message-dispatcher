package http

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
	"github.com/felipemaejima/message-dispatcher/internal/providers/notifiers/fake"
	"github.com/gin-gonic/gin"
)

// withTemplates returns a router whose Templates are the fake store given, over
// acme's Channels email (fake Provider) and gone (a Provider out of the
// registry) and globex's email, and which also knows globexKey.
func withTemplates(templates *portstest.Templates) *gin.Engine {
	s := testServices()
	keys := s.Keys.(*portstest.Keys)
	keys.Stored = append(keys.Stored, portstest.Key{Key: domain.Key{ID: "00000000-0000-0000-0000-000000000099", Project: "globex",
		Scope: domain.ScopeManage, Prefix: domain.KeyPrefix(globexKey)}, Hash: domain.HashKey(globexKey)})
	s.Templates = withTemplatesServices(templates)
	return router(newTestLogger(), s)
}

// withTemplatesServices is the Templates service over the fake store given and
// withTemplates's Channels.
func withTemplatesServices(templates *portstest.Templates) *application.Templates {
	channels := &portstest.Channels{Stored: []domain.Channel{
		{Project: "acme", Name: "email", Provider: "fake"},
		{Project: "acme", Name: "gone", Provider: "sendgrid"},
		{Project: "globex", Name: "email", Provider: "fake"},
	}}
	return application.NewTemplates(templates, channels, map[string]ports.Notifier{"fake": fake.NewNotifier()})
}

func putAs(r http.Handler, path, authorization, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authorization)
	return do(r, req)
}

const welcome = `{"key": "welcome", "content": {"email": {"subject": "Oi {{.data.name}}", "html": "<p>Oi</p>"}}}`

// version decodes a read of a Template version.
func version(t *testing.T, w *httptest.ResponseRecorder) domain.Template {
	t.Helper()
	var v domain.Template
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("body %s: %v", w.Body.String(), err)
	}
	return v
}

// versionsListed is the version of each item of a listing.
func versionsListed(t *testing.T, w *httptest.ResponseRecorder) []int {
	t.Helper()
	var p struct{ Data []map[string]any }
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatalf("body %s: %v", w.Body.String(), err)
	}
	var out []int
	for _, item := range p.Data {
		out = append(out, int(item["version"].(float64)))
	}
	return out
}

func TestIntegratedSystemEditingATemplateGetsNumberedVersionsAndARepeatedPutChangesNothing(t *testing.T) {
	templates := &portstest.Templates{}
	r := withTemplates(templates)

	created := postAs(r, "/v1/templates", "Bearer "+manageKey, welcome)
	edited := putAs(r, "/v1/templates/welcome", "Bearer "+manageKey, `{"content": {"email": {"subject": "Oi", "html": "<p>Olá</p>"}}}`)
	listed := get(r, "/v1/templates/welcome/versions", "Bearer "+manageKey)
	repeated := putAs(r, "/v1/templates/welcome", "Bearer "+manageKey, `{"content": {"email": {"subject": "Oi", "html": "<p>Olá</p>"}}}`)

	if created.Code != http.StatusCreated || created.Header().Get("Location") != "/v1/templates/welcome" || version(t, created).Version != 1 {
		t.Fatalf("POST: status %d, Location %q, body %s, want 201 at /v1/templates/welcome with version 1",
			created.Code, created.Header().Get("Location"), created.Body.String())
	}
	if v := version(t, edited); edited.Code != http.StatusOK || v.Version != 2 || v.Content["email"]["html"] != "<p>Olá</p>" {
		t.Errorf("PUT: status %d, body %s, want 200 with version 2", edited.Code, edited.Body.String())
	}
	if got := versionsListed(t, listed); listed.Code != http.StatusOK || !slices.Equal(got, []int{1, 2}) {
		t.Errorf("versions: status %d, listed %v, want 1 and 2", listed.Code, got)
	}
	if repeated.Code != http.StatusOK || version(t, repeated).Version != 2 || len(templates.Versions) != 2 {
		t.Errorf("repeated PUT: status %d, body %s, %d versions stored, want 200 with version 2 and nothing new",
			repeated.Code, repeated.Body.String(), len(templates.Versions))
	}
	var actions []string
	for _, e := range templates.Audit {
		actions = append(actions, e.Action)
	}
	if !slices.Equal(actions, []string{"create", "update"}) {
		t.Errorf("audit %v, want create and update, none for the repeated PUT", actions)
	}
}

func TestIntegratedSystemRecreatingADeletedTemplateCarriesOnTheNumberingAndKeepsTheOldVersionsReadable(t *testing.T) {
	r := withTemplates(&portstest.Templates{})
	postAs(r, "/v1/templates", "Bearer "+manageKey, welcome)
	putAs(r, "/v1/templates/welcome", "Bearer "+manageKey, `{"content": {"email": {"subject": "Oi", "html": "<p>v2</p>"}}}`)

	deleted := deleteAs(r, "/v1/templates/welcome", "Bearer "+manageKey)
	gone := get(r, "/v1/templates/welcome", "Bearer "+manageKey)
	old := get(r, "/v1/templates/welcome/versions/2", "Bearer "+manageKey)
	recreated := postAs(r, "/v1/templates", "Bearer "+manageKey, welcome)
	listed := get(r, "/v1/templates/welcome/versions", "Bearer "+manageKey)

	if deleted.Code != http.StatusNoContent || gone.Code != http.StatusNotFound {
		t.Errorf("DELETE %d then GET %d, want 204 then 404", deleted.Code, gone.Code)
	}
	if v := version(t, old); old.Code != http.StatusOK || v.Version != 2 || v.Content["email"]["html"] != "<p>v2</p>" {
		t.Errorf("version 2: status %d, body %s, want it still readable", old.Code, old.Body.String())
	}
	if recreated.Code != http.StatusCreated || version(t, recreated).Version != 3 {
		t.Errorf("POST again: status %d, body %s, want 201 with version 3", recreated.Code, recreated.Body.String())
	}
	if got := versionsListed(t, listed); !slices.Equal(got, []int{3}) {
		t.Errorf("versions listed %v, want only 3", got)
	}
}

func TestIntegratedSystemReadsATemplateAsItWasSentAndListsItsProjectsByKeyWithoutContent(t *testing.T) {
	r := withTemplates(&portstest.Templates{})
	html := `<!--[if mso]><v:roundrect href=\"{{.data.link}}\">Pagar</v:roundrect><![endif]--><!-- nota -->`
	for _, key := range []string{"zeta", "a-b", "a0"} {
		postAs(r, "/v1/templates", "Bearer "+manageKey, `{"key": "`+key+`", "required": ["data.link"], "content": {"email": {"subject": "s", "html": "`+html+`"}}}`)
	}
	postAs(r, "/v1/templates", "Bearer "+globexKey, `{"key": "b", "content": {"email": {"subject": "s", "html": "h"}}}`)

	read := get(r, "/v1/templates/a0", "Bearer "+manageKey)
	listed := get(r, "/v1/templates?limit=2", "Bearer "+manageKey)

	var body map[string]any
	_ = json.Unmarshal(read.Body.Bytes(), &body)
	if read.Code != http.StatusOK || len(body) != 5 || body["key"] != "a0" || body["version"] != 1.0 ||
		body["content"].(map[string]any)["email"].(map[string]any)["html"] != strings.ReplaceAll(html, `\"`, `"`) {
		t.Errorf("GET: status %d, body %s, want {key, version, required, content, created_at} with the source as sent", read.Code, read.Body.String())
	}
	var page struct {
		Data       []map[string]any `json:"data"`
		NextCursor *string          `json:"next_cursor"`
	}
	_ = json.Unmarshal(listed.Body.Bytes(), &page)
	if listed.Code != http.StatusOK || len(page.Data) != 2 || page.Data[0]["key"] != "a-b" || page.Data[1]["key"] != "a0" ||
		len(page.Data[0]) != 3 || page.Data[0]["created_at"] == nil || page.NextCursor == nil {
		t.Fatalf("list: status %d, body %s, want a-b and a0 as {key, version, created_at}, and a cursor", listed.Code, listed.Body.String())
	}
	next := get(r, "/v1/templates?limit=2&cursor="+*page.NextCursor, "Bearer "+manageKey)
	if !strings.Contains(next.Body.String(), `"key":"zeta"`) || strings.Contains(next.Body.String(), `"key":"b"`) {
		t.Errorf("next page %s, want only zeta", next.Body.String())
	}
}

func TestIntegratedSystemWithAPublishKeyCannotReachTheTemplates(t *testing.T) {
	r := withTemplates(&portstest.Templates{})
	for _, w := range []*httptest.ResponseRecorder{
		postAs(r, "/v1/templates", "Bearer "+publishKey, welcome),
		get(r, "/v1/templates", "Bearer "+publishKey),
		get(r, "/v1/templates/welcome/versions/1", "Bearer "+publishKey),
		putAs(r, "/v1/templates/welcome", "Bearer "+publishKey, `{"content": {}}`),
		deleteAs(r, "/v1/templates/welcome", "Bearer "+publishKey),
	} {
		if w.Code != http.StatusForbidden || problemBody(t, w)["type"] != problemsURL+"forbidden" {
			t.Errorf("status %d, body %s, want 403 forbidden", w.Code, w.Body.String())
		}
	}
}

func TestIntegratedSystemSendingATemplateOutOfShapeGets400ListingEachFieldAndNothingStored(t *testing.T) {
	for body, want := range map[string][]string{
		`{"key": "Welcome", "content": {"email": {"subject": "s", "html": "h"}}}`:        {"key pattern"},
		`{"key": "welcome", "content": {}}`:                                              {"content min"},
		`{"key": "welcome"}`:                                                             {"content min"},
		`{"key": "welcome", "content": {"E-mail": {"subject": "s"}}}`:                    {"content.E-mail pattern"},
		`{"key": "welcome", "content": {"email": {"subject": "s", "html": "a\u0000b"}}}`: {"content.email.html control"},
		`{"key": "welcome", "content": {"email": {"subject": 1}}}`:                       {"<nil> json"},
		`{"key": "welcome", "content": ["email"]}`:                                       {"<nil> json"},
		`{"key": "welcome", "content": {"email": null}}`:                                 {"content.email type"},
		`{"key": "welcome", "content": {"email": {"subject": null, "html": "h", "text": null}}}`: {
			"content.email.subject type", "content.email.text type"},
		`{"key": "welcome", "content": {"email": {"subject": "s", "html": "h"}}, "extra": 1}`: {"<nil> unknown"},
		`{"key": "welcome", "content": {"email": {"subject": "s", "html": "h"}}, "required": ["order_id", "data.", "recipient.addresses.E-mail", "data.a", "data.a"]}`: {
			"required[0] pattern", "required[1] pattern", "required[2] pattern", "required[4] unique"},
	} {
		templates := &portstest.Templates{}

		w := postAs(withTemplates(templates), "/v1/templates", "Bearer "+manageKey, body)

		if w.Code != http.StatusBadRequest || problemBody(t, w)["type"] != problemsURL+"validation" {
			t.Errorf("%s: status %d, body %s, want 400 validation", body, w.Code, w.Body.String())
			continue
		}
		if got := fieldErrors(t, w); !slices.Equal(got, want) {
			t.Errorf("%s: errors %q, want %q", body, got, want)
		}
		if len(templates.Versions) != 0 || len(templates.Audit) != 0 {
			t.Errorf("%s: stored %v, want nothing", body, templates.Versions)
		}
	}
}

func TestIntegratedSystemSendingTheKeyInAPutGets400AsAnUnknownField(t *testing.T) {
	r := withTemplates(&portstest.Templates{})
	postAs(r, "/v1/templates", "Bearer "+manageKey, welcome)

	w := putAs(r, "/v1/templates/welcome", "Bearer "+manageKey, welcome)

	if got := fieldErrors(t, w); w.Code != http.StatusBadRequest || !slices.Equal(got, []string{"<nil> unknown"}) {
		t.Errorf("status %d, errors %q, want 400 with an unknown field", w.Code, got)
	}
}

func TestIntegratedSystemSendingContentTheConfigurationRefusesGets422WithEachFieldAndRule(t *testing.T) {
	email := func(fields string) string { return `{"key": "welcome", "content": {"email": {` + fields + `}}}` }
	html := func(source string) string { return email(`"subject": "s", "html": "` + source + `"`) }
	for body, want := range map[string][]string{
		`{"key": "welcome", "content": {"sms": {"text": "t"}}}`:  {"content.sms unknown"},
		`{"key": "welcome", "content": {"gone": {"text": "t"}}}`: {"content.gone unknown"},
		email(`"subject": "s", "html": "h", "body": "b"`):        {"content.email.body unknown"},
		email(`"subject": "s", "html": "h", "": "x"`):            {"content.email. unknown"},
		email(`"html": "h"`):                                                    {"content.email.subject required"},
		html(strings.Repeat("a", 64<<10+1)):                                     {"content.email.html too_large"},
		html(`{{define \"x\"}}x{{end}}`):                                        {"content.email.html forbidden"},
		html(`{{block \"x\" .}}x{{end}}`):                                       {"content.email.html forbidden"},
		html(`{{template \"x\"}}`):                                              {"content.email.html forbidden"},
		html(`{{call .data.f}}`):                                                {"content.email.html forbidden"},
		html(`{{range 10}}x{{end}}`):                                            {"content.email.html forbidden"},
		html(`{{$n := 5}}{{range $n}}x{{end}}`):                                 {"content.email.html forbidden"},
		html(`{{range .data.a}}{{range .b}}{{range .c}}x{{end}}{{end}}{{end}}`): {"content.email.html forbidden"},
		html(strings.Repeat(`{{range .data.a}}{{range .b}}x{{end}}{{end}}`, 3)): {"content.email.html forbidden"},
		html(`{{lower .data.name}}`):                                            {"content.email.html syntax"},
		html(`<a href=\"{{.data.u}}`):                                           {"content.email.html escape"},
	} {
		templates := &portstest.Templates{}

		w := postAs(withTemplates(templates), "/v1/templates", "Bearer "+manageKey, body)

		if w.Code != http.StatusUnprocessableEntity || problemBody(t, w)["type"] != problemsURL+"invalid-configuration" {
			t.Errorf("%.80s: status %d, body %.300s, want 422 invalid-configuration", body, w.Code, w.Body.String())
			continue
		}
		if got := fieldErrors(t, w); !slices.Equal(got, want) {
			t.Errorf("%.80s: errors %q, want %q", body, got, want)
		}
		if len(templates.Versions) != 0 || len(templates.Audit) != 0 {
			t.Errorf("%.80s: stored %v, want nothing", body, templates.Versions)
		}
	}
}

func TestIntegratedSystemSendingASyntaxAndAnEscapeErrorReadsTheCompilersMessagesInTheDetail(t *testing.T) {
	w := postAs(withTemplates(&portstest.Templates{}), "/v1/templates", "Bearer "+manageKey,
		`{"key": "welcome", "content": {"email": {"subject": "{{.data.x", "html": "<a href=\"{{.data.u}}"}}}`)

	lines := strings.Split(problemBody(t, w)["detail"].(string), "\n")
	if w.Code != http.StatusUnprocessableEntity || len(lines) != 2 ||
		!strings.HasPrefix(lines[0], "content.email.subject: ") || !strings.Contains(lines[0], "subject:1") ||
		!strings.HasPrefix(lines[1], "content.email.html: ") || !strings.Contains(lines[1], "html") {
		t.Errorf("status %d, detail lines %q, want one per field, each with its path and the compiler's message", w.Code, lines)
	}
}

func TestIntegratedSystemRegisteringNestedRangesAndAnOptionalValueGetsThemAccepted(t *testing.T) {
	r := withTemplates(&portstest.Templates{})
	for key, source := range map[string]string{
		"nested":   `{{range .data.items}}{{range .tags}}{{.}}{{end}}{{end}}`,
		"optional": `{{with index .data \"x\"}}{{.}}{{end}}`,
	} {
		if w := postAs(r, "/v1/templates", "Bearer "+manageKey, `{"key": "`+key+`", "content": {"email": {"subject": "s", "html": "`+source+`"}}}`); w.Code != http.StatusCreated {
			t.Errorf("%s: status %d, body %s, want 201", key, w.Code, w.Body.String())
		}
	}
}

func TestIntegratedSystemCreatingAKeyTakenInItsProjectGets409ButAnotherProjectMayUseIt(t *testing.T) {
	r := withTemplates(&portstest.Templates{})
	postAs(r, "/v1/templates", "Bearer "+manageKey, welcome)

	again := postAs(r, "/v1/templates", "Bearer "+adminKey, welcome)
	elsewhere := postAs(r, "/v1/templates", "Bearer "+globexKey, welcome)

	if again.Code != http.StatusConflict || problemBody(t, again)["type"] != problemsURL+"already-exists" {
		t.Errorf("same Project: status %d, body %s, want 409 already-exists", again.Code, again.Body.String())
	}
	if elsewhere.Code != http.StatusCreated {
		t.Errorf("other Project: status %d, body %s, want 201", elsewhere.Code, elsewhere.Body.String())
	}
}

func TestIntegratedSystemReachingATemplateOfAnotherProjectOrThatNeverExistedGets404(t *testing.T) {
	r := withTemplates(&portstest.Templates{})
	postAs(r, "/v1/templates", "Bearer "+globexKey, welcome)
	edit := `{"content": {"email": {"subject": "s", "html": "h"}}}`

	for _, w := range []*httptest.ResponseRecorder{
		get(r, "/v1/templates/welcome", "Bearer "+manageKey),
		get(r, "/v1/templates/welcome/versions", "Bearer "+manageKey),
		get(r, "/v1/templates/welcome/versions/1", "Bearer "+manageKey),
		putAs(r, "/v1/templates/welcome", "Bearer "+manageKey, edit),
		deleteAs(r, "/v1/templates/welcome", "Bearer "+manageKey),
		get(r, "/v1/templates/Welcome", "Bearer "+manageKey),
		putAs(r, "/v1/templates/a%00b", "Bearer "+manageKey, edit),
		get(r, "/v1/templates/welcome/versions/2", "Bearer "+globexKey),
		get(r, "/v1/templates/welcome/versions/0", "Bearer "+globexKey),
		get(r, "/v1/templates/welcome/versions/-1", "Bearer "+globexKey),
		get(r, "/v1/templates/welcome/versions/x", "Bearer "+globexKey),
		get(r, "/v1/templates/welcome/versions/4294967297", "Bearer "+globexKey),
	} {
		if w.Code != http.StatusNotFound || problemBody(t, w)["type"] != problemsURL+"not-found" {
			t.Errorf("status %d, body %s, want 404 not-found", w.Code, w.Body.String())
		}
	}
}

func TestIntegratedSystemWritingTemplatesLeavesAnAuditEntryPerWriteWithOnlyTheVersion(t *testing.T) {
	templates := &portstest.Templates{}
	r := withTemplates(templates)

	postAs(r, "/v1/templates", "Bearer "+manageKey, welcome)
	putAs(r, "/v1/templates/welcome", "Bearer "+adminKey, `{"content": {"email": {"subject": "s", "html": "h"}}}`)
	deleteAs(r, "/v1/templates/welcome", "Bearer "+manageKey)

	type row struct {
		actor, action string
		before, after any
	}
	want := []row{
		{keyIDs[manageKey], "create", nil, domain.TemplateRef{Key: "welcome", Version: 1}},
		{keyIDs[adminKey], "update", domain.TemplateRef{Key: "welcome", Version: 1}, domain.TemplateRef{Key: "welcome", Version: 2}},
		{keyIDs[manageKey], "delete", domain.TemplateRef{Key: "welcome", Version: 2}, nil},
	}
	if len(templates.Audit) != len(want) {
		t.Fatalf("audit %+v, want %d entries", templates.Audit, len(want))
	}
	for i, e := range templates.Audit {
		got := row{e.Actor.ID, e.Action, e.Before, e.After}
		if got != want[i] || e.Project != "acme" || e.ResourceType != "template" || e.ResourceID != "welcome" || e.OccurredAt.IsZero() {
			t.Errorf("entry %d: %+v, want %+v on template welcome of acme", i, e, want[i])
		}
	}
}

func TestOperatorReadingTheRequestLogNeverSeesATemplatesSource(t *testing.T) {
	s := testServices()
	s.Templates = withTemplatesServices(&portstest.Templates{})
	var logs strings.Builder
	r := router(slog.New(slog.NewJSONHandler(&logs, atDebug)), s)

	postAs(r, "/v1/templates", "Bearer "+manageKey, `{"key": "ok", "content": {"email": {"subject": "s", "html": "segredo-do-autor"}}}`)
	postAs(r, "/v1/templates", "Bearer "+manageKey, `{"key": "bad", "content": {"email": {"subject": "s", "html": "segredo-do-autor {{.x"}}}`)

	if strings.Contains(logs.String(), "segredo-do-autor") || !strings.Contains(logs.String(), "/v1/templates") {
		t.Errorf("log %s: want the request lines without the source", logs.String())
	}
}

// mirrorNotifier declares the fake Provider's content and nothing else, so a
// Template of a fake Channel passes on it.
type mirrorNotifier struct{ bareNotifier }

func (mirrorNotifier) Fields() domain.ProviderFields {
	return domain.ProviderFields{Content: fake.NewNotifier().Fields().Content}
}

// leanNotifier declares the fake Provider's content without text.
type leanNotifier struct{ bareNotifier }

func (leanNotifier) Fields() domain.ProviderFields {
	return domain.ProviderFields{Content: fake.NewNotifier().Fields().Content[:2]}
}

// withChannelsInUse returns a router whose Channels and Templates share the
// fake stores returned, over acme's Channels email and sms (fake Provider), and
// the registry of fake, bare (declares no content), mirror and lean.
func withChannelsInUse() (*gin.Engine, *portstest.Channels, *portstest.Templates) {
	channels := &portstest.Channels{Stored: []domain.Channel{
		{Project: "acme", Name: "email", Provider: "fake", Settings: map[string]any{}, Credentials: map[string]any{}},
		{Project: "acme", Name: "sms", Provider: "fake", Settings: map[string]any{}, Credentials: map[string]any{}},
	}}
	templates := &portstest.Templates{}
	registry := map[string]ports.Notifier{"fake": fake.NewNotifier(), "bare": bareNotifier{}, "mirror": mirrorNotifier{}, "lean": leanNotifier{}}
	s := testServices()
	s.Channels = application.NewChannels(channels, templates, registry)
	s.Templates = application.NewTemplates(templates, channels, registry)
	return router(newTestLogger(), s), channels, templates
}

// inUse decodes the templates extension of a 409 in-use.
func inUse(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	var p struct {
		Type      string
		Templates []string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatalf("body %s: %v", w.Body.String(), err)
	}
	if w.Code != http.StatusConflict || !strings.HasSuffix(p.Type, "#in-use") {
		t.Fatalf("status %d, body %s, want 409 in-use", w.Code, w.Body.String())
	}
	return p.Templates
}

func TestIntegratedSystemDeletingAChannelATemplateDeclaresGets409UntilTheTemplateIsDeleted(t *testing.T) {
	r, channels, _ := withChannelsInUse()
	for _, key := range []string{"zeta", "alpha"} {
		if w := postAs(r, "/v1/templates", "Bearer "+manageKey, `{"key": "`+key+`", "content": {"email": {"subject": "s", "html": "h"}}}`); w.Code != http.StatusCreated {
			t.Fatalf("POST %s: status %d, body %s", key, w.Code, w.Body.String())
		}
	}

	if got := inUse(t, deleteAs(r, "/v1/channels/email", "Bearer "+manageKey)); !slices.Equal(got, []string{"alpha", "zeta"}) {
		t.Errorf("templates %v, want alpha and zeta", got)
	}
	if len(channels.Stored) != 2 || len(channels.Audit) != 0 {
		t.Fatalf("stored %v, audit %v: want nothing written", channels.Stored, channels.Audit)
	}

	deleteAs(r, "/v1/templates/alpha", "Bearer "+manageKey)
	deleteAs(r, "/v1/templates/zeta", "Bearer "+manageKey)
	if w := deleteAs(r, "/v1/channels/email", "Bearer "+manageKey); w.Code != http.StatusNoContent {
		t.Errorf("status %d, body %s, want 204 once no Template declares it", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemRepointingAChannelGets409OnlyWhenTheCurrentVersionOfATemplateFailsTheNewProvider(t *testing.T) {
	r, channels, _ := withChannelsInUse()
	postAs(r, "/v1/templates", "Bearer "+manageKey, welcome)
	postAs(r, "/v1/templates", "Bearer "+manageKey, `{"key": "other", "content": {"sms": {"subject": "s", "html": "h"}}}`)

	if got := inUse(t, patchAs(r, "/v1/channels/email", "Bearer "+manageKey, `{"provider": "bare", "settings": {}, "credentials": {}}`)); !slices.Equal(got, []string{"welcome"}) {
		t.Errorf("templates %v, want only welcome, which declares email", got)
	}
	if channels.Stored[0].Provider != "fake" || len(channels.Audit) != 0 {
		t.Fatalf("stored %v, audit %v: want nothing written", channels.Stored, channels.Audit)
	}

	if w := patchAs(r, "/v1/channels/email", "Bearer "+manageKey, `{"provider": "mirror", "settings": {}, "credentials": {}}`); w.Code != http.StatusOK || channels.Stored[0].Provider != "mirror" {
		t.Errorf("status %d, body %s, want 200 on a Provider whose fields the version meets", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemDeletingAChannelOnlyAnOldVersionOfATemplateDeclaredGets204(t *testing.T) {
	r, _, _ := withChannelsInUse()
	postAs(r, "/v1/templates", "Bearer "+manageKey, `{"key": "welcome", "content": {"email": {"subject": "s", "html": "h"}, "sms": {"subject": "s", "html": "h"}}}`)
	putAs(r, "/v1/templates/welcome", "Bearer "+manageKey, `{"content": {"email": {"subject": "s", "html": "h"}}}`)

	if w := deleteAs(r, "/v1/channels/sms", "Bearer "+manageKey); w.Code != http.StatusNoContent {
		t.Errorf("status %d, body %s, want 204: only version 1 declares sms", w.Code, w.Body.String())
	}
}

func TestIntegratedSystemRepointingAChannelGets409ListingOnlyTheTemplatesTheNewProviderRefuses(t *testing.T) {
	r, _, _ := withChannelsInUse()
	postAs(r, "/v1/templates", "Bearer "+manageKey, welcome)
	postAs(r, "/v1/templates", "Bearer "+manageKey, `{"key": "plain", "content": {"email": {"subject": "s", "html": "h", "text": "t"}}}`)

	if got := inUse(t, patchAs(r, "/v1/channels/email", "Bearer "+manageKey, `{"provider": "lean", "settings": {}, "credentials": {}}`)); !slices.Equal(got, []string{"plain"}) {
		t.Errorf("templates %v, want only plain, whose text lean does not declare", got)
	}
}
