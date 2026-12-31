package http

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
	"github.com/felipemaejima/message-dispatcher/internal/providers/notifiers/fake"
)

// reportingNotifier is a Provider whose ParseReports answers reports and err,
// and keeps the header and body it got.
type reportingNotifier struct {
	bareNotifier
	reports []domain.DeliveryReport
	err     error
	header  http.Header
	body    []byte
}

func (n *reportingNotifier) ParseReports(_ domain.ChannelConfig, header http.Header, body []byte) ([]domain.DeliveryReport, error) {
	n.header, n.body = header, body
	return n.reports, n.err
}

// countingChannels is a Channels store that counts the reads of one Channel and
// fails them with err when set.
type countingChannels struct {
	*portstest.Channels
	reads int
	err   error
}

func (c *countingChannels) Channel(ctx context.Context, project, name string) (domain.Channel, error) {
	c.reads++
	if c.err != nil {
		return domain.Channel{}, c.err
	}
	return c.Channels.Channel(ctx, project, name)
}

// webhooks is a router over acme's Channels email (on the reporting Provider),
// legacy (on a Provider out of the registry), broken (credentials unreadable)
// and sandbox (fake), with its JSON log at debug.
type webhooks struct {
	router    http.Handler
	channels  *countingChannels
	notifier  *reportingNotifier
	publisher *portstest.Publisher
	logs      *bytes.Buffer
}

func newWebhooks() *webhooks {
	w := &webhooks{notifier: &reportingNotifier{}, publisher: &portstest.Publisher{}, logs: &bytes.Buffer{}}
	w.channels = &countingChannels{Channels: &portstest.Channels{Stored: []domain.Channel{
		{Project: "acme", Name: "email", Provider: "resend", Settings: map[string]any{}, Credentials: map[string]any{"webhook_secret": "whsec_c2VjcmV0"}},
		{Project: "acme", Name: "legacy", Provider: "gone", Settings: map[string]any{}, Credentials: map[string]any{}},
		{Project: "acme", Name: "broken", Provider: "resend", Settings: map[string]any{}, Unreadable: true},
		{Project: "acme", Name: "sandbox", Provider: "fake", Settings: map[string]any{}, Credentials: map[string]any{}},
	}}}
	registry := map[string]ports.Notifier{"resend": w.notifier, "fake": fake.NewNotifier()}
	s := testServices()
	s.Channels = application.NewChannels(w.channels, &portstest.Templates{}, registry)
	s.Notifiers, s.Publisher = registry, w.publisher
	w.router = router(slog.New(slog.NewJSONHandler(w.logs, atDebug)), s)
	return w
}

// call posts body to the webhook of path, signed as the Provider signs.
func (w *webhooks) call(path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/"+path, strings.NewReader(body))
	req.Header.Set("Svix-Signature", "v1,c2lnbmVk")
	return do(w.router, req)
}

const webhookBody = `{"type": "email.delivered", "data": {"to": ["alice@example.com"]}}`

var reportedAt = time.Date(2026, 12, 27, 14, 3, 5, 123000000, time.UTC)

// refOf is the reference of a Delivery published at the given microsecond.
func refOf(id uuid.UUID, micros int64) string {
	return domain.EncodeDeliveryRef(id, time.UnixMicro(micros))
}

func TestProviderCallingAWebhookURLOutOfTheRulesGets404WithoutAQuery(t *testing.T) {
	for _, path := range []string{"Acme/email", "acme/E-mail", "acme/e%00mail", "ac_me/email", "acme/" + strings.Repeat("e", 65)} {
		w := newWebhooks()

		got := w.call(path, webhookBody)

		if got.Code != http.StatusNotFound || problemBody(t, got)["type"] != problemsURL+"not-found" || w.channels.reads != 0 {
			t.Errorf("%s: status %d, %d reads, want 404 not-found without a query", path, got.Code, w.channels.reads)
		}
		if line := requestLine(t, w.logs); line["project"] != nil || line["channel"] != nil {
			t.Errorf("%s: request line %v names what the URL said", path, line)
		}
	}
}

func TestProviderCallingTheWebhookOfAChannelThatTakesNoReportsGets404AndNothingIsPublished(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		err        error
	}{
		{"unknown Project", "globex/email", nil},
		{"unknown Channel", "acme/sms", nil},
		{"Provider out of the registry", "acme/legacy", nil},
		{"credentials unreadable", "acme/broken", nil},
		{"fake", "acme/sandbox", nil},
		{"no webhook secret", "acme/email", domain.ErrNoReports},
	} {
		w := newWebhooks()
		w.notifier.err = tc.err

		got := w.call(tc.path, webhookBody)

		if got.Code != http.StatusNotFound || problemBody(t, got)["type"] != problemsURL+"not-found" || len(w.publisher.Published) != 0 {
			t.Errorf("%s: status %d, published %d, want 404 not-found and nothing published", tc.name, got.Code, len(w.publisher.Published))
		}
		if line := requestLine(t, w.logs); tc.path == "globex/email" || tc.path == "acme/sms" {
			if line["project"] != nil || line["channel"] != nil {
				t.Errorf("%s: request line %v names what the URL said", tc.name, line)
			}
		}
	}
}

func TestOperatorSeesTheUnreadableCredentialsOfAChannelItsWebhookIsCalledFor(t *testing.T) {
	w := newWebhooks()

	w.call("acme/broken", webhookBody)

	if !strings.Contains(w.logs.String(), `"level":"ERROR","msg":"channel credentials unreadable","project":"acme","channel":"broken"`) {
		t.Errorf("log %s, want the error of channels with project and channel", w.logs)
	}
}

func TestSomeoneCallingTheWebhookWithoutTheRightSignatureGets401WithoutAskingForABearer(t *testing.T) {
	w := newWebhooks()
	w.notifier.err = domain.ErrInvalidSignature

	got := w.call("acme/email", webhookBody)

	if got.Code != http.StatusUnauthorized || problemBody(t, got)["type"] != problemsURL+"unauthorized" {
		t.Errorf("status %d, body %s, want 401 unauthorized", got.Code, got.Body)
	}
	if h := got.Header().Values("WWW-Authenticate"); len(h) != 0 {
		t.Errorf("WWW-Authenticate %q, want none: the route takes no Bearer", h)
	}
	if len(w.publisher.Published) != 0 {
		t.Errorf("published %d, want nothing", len(w.publisher.Published))
	}
}

func TestProviderCallingTheWebhookNeedsNoBearerAndHasItsRequestHandedOverRaw(t *testing.T) {
	for _, authorization := range []string{"", "Bearer " + publishKey, "Bearer nope"} {
		w := newWebhooks()
		req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/acme/email", strings.NewReader(webhookBody+` {"unknown": 1}`))
		req.Header.Set("Svix-Signature", "v1,c2lnbmVk")
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}

		got := do(w.router, req)

		if got.Code != http.StatusNoContent || got.Body.Len() != 0 {
			t.Errorf("Authorization %q: status %d, body %s, want 204 without body", authorization, got.Code, got.Body)
		}
		if string(w.notifier.body) != webhookBody+` {"unknown": 1}` || w.notifier.header.Get("Svix-Signature") != "v1,c2lnbmVk" {
			t.Errorf("Authorization %q: the Provider got %q and %v, want the body and headers as sent", authorization, w.notifier.body, w.notifier.header)
		}
	}
}

func TestProviderSendingAWebhookBodyOver1MiBGets413(t *testing.T) {
	w := newWebhooks()

	got := w.call("acme/email", `{"pad": "`+strings.Repeat("x", 1<<20)+`"}`)

	if got.Code != http.StatusRequestEntityTooLarge || problemBody(t, got)["type"] != problemsURL+"payload-too-large" || len(w.publisher.Published) != 0 {
		t.Errorf("status %d, published %d, want 413 and nothing published", got.Code, len(w.publisher.Published))
	}
}

func TestProviderReportingWhatWillNeverBeAcceptedGets204AndNothingIsPublished(t *testing.T) {
	maxMicros := time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC).UnixMicro()
	for _, tc := range []struct {
		name    string
		reports []domain.DeliveryReport
		err     error
	}{
		{"an event out of the enum", []domain.DeliveryReport{}, nil},
		{"an empty Ref", []domain.DeliveryReport{{Type: domain.ReportDelivered, ReportedAt: reportedAt}}, nil},
		{"a Ref that does not decode", []domain.DeliveryReport{{Ref: "forged", Type: domain.ReportDelivered, ReportedAt: reportedAt}}, nil},
		{"a Ref with occurred_at after 9999", []domain.DeliveryReport{{Ref: refOf(publicationID, maxMicros+1), Type: domain.ReportBounced, ReportedAt: reportedAt}}, nil},
		{"a signed body that is no JSON", nil, errors.New("resend: the webhook body is not an e-mail event")},
	} {
		w := newWebhooks()
		w.notifier.reports, w.notifier.err = tc.reports, tc.err

		got := w.call("acme/email", webhookBody)

		if got.Code != http.StatusNoContent || len(w.publisher.Published) != 0 {
			t.Errorf("%s: status %d, published %d, want 204 and nothing published", tc.name, got.Code, len(w.publisher.Published))
		}
	}
}

func TestOperatorSeesTheDiscardedReportAtDebugAndTheBodyNotUnderstoodAtWarnWithoutTheBody(t *testing.T) {
	for _, tc := range []struct {
		name, msg, level string
		reports          []domain.DeliveryReport
		err              error
	}{
		{"discarded", "delivery report discarded", "DEBUG", []domain.DeliveryReport{{Ref: "forged", Type: domain.ReportDelivered, ReportedAt: reportedAt}}, nil},
		{"not understood", "webhook body not understood", "WARN", nil, errors.New("resend: the webhook body is not an e-mail event")},
	} {
		w := newWebhooks()
		w.notifier.reports, w.notifier.err = tc.reports, tc.err

		w.call("acme/email", webhookBody)

		want := `"level":"` + tc.level + `","msg":"` + tc.msg + `","project":"acme","channel":"email","provider":"resend"`
		if !strings.Contains(w.logs.String(), want) {
			t.Errorf("%s: log %s, want %s", tc.name, w.logs, want)
		}
		for _, secret := range []string{"alice@example.com", "c2lnbmVk", "whsec_", "forged"} {
			if strings.Contains(w.logs.String(), secret) {
				t.Errorf("%s: log carries %q: %s", tc.name, secret, w.logs)
			}
		}
		if line := requestLine(t, w.logs); line["project"] != "acme" || line["channel"] != "email" {
			t.Errorf("%s: request line %v, want project and channel of the Channel found", tc.name, line)
		}
	}
}

func TestProviderReportingDeliveriesHasOneDeliveryReportPerReportPublishedToTheBulkQueue(t *testing.T) {
	w := newWebhooks()
	other := uuid.MustParse("0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b")
	w.notifier.reports = []domain.DeliveryReport{
		{Ref: refOf(publicationID, 1798380000123456), Type: domain.ReportDelivered, ReportedAt: reportedAt},
		{Ref: "forged", Type: domain.ReportDelivered, ReportedAt: reportedAt},
		{Ref: refOf(other, 1798380000000001), Type: domain.ReportBounced, ReportedAt: reportedAt.Add(time.Second)},
	}

	got := w.call("acme/email", webhookBody)

	if got.Code != http.StatusNoContent {
		t.Fatalf("status %d, body %s, want 204", got.Code, got.Body)
	}
	want := []domain.ReportRecord{
		{Project: "acme", Channel: "email", Provider: "resend", DeliveryID: publicationID,
			OccurredAt: time.UnixMicro(1798380000123456).UTC(), Type: domain.ReportDelivered, ReportedAt: reportedAt},
		{Project: "acme", Channel: "email", Provider: "resend", DeliveryID: other,
			OccurredAt: time.UnixMicro(1798380000000001).UTC(), Type: domain.ReportBounced, ReportedAt: reportedAt.Add(time.Second)},
	}
	if len(w.publisher.Published) != len(want) {
		t.Fatalf("published %d, want %d", len(w.publisher.Published), len(want))
	}
	for i, body := range w.publisher.Published {
		read, err := domain.ParsePublication(body) // what the worker reads
		if r, _ := read.(domain.ReportRecord); err != nil || r != want[i] || w.publisher.Queues[i] != domain.QueueBulk {
			t.Errorf("message %d: %s on %s reads %+v, %v; want %+v on bulk", i, body, w.publisher.Queues[i], read, err, want[i])
		}
	}
}

func TestProviderCallingTheWebhookWhileTheBrokerIsDownGets503AndTheOperatorTheCause(t *testing.T) {
	w := newWebhooks()
	w.notifier.reports = []domain.DeliveryReport{{Ref: refOf(publicationID, 1798380000123456), Type: domain.ReportDelivered, ReportedAt: reportedAt}}
	w.publisher.Err = errors.New("broker: no route to messages.bulk")

	got := w.call("acme/email", webhookBody)

	if got.Code != http.StatusServiceUnavailable || problemBody(t, got)["type"] != problemsURL+"unavailable" {
		t.Errorf("status %d, body %s, want 503 unavailable", got.Code, got.Body)
	}
	if line := requestLine(t, w.logs); line["level"] != "ERROR" || !strings.Contains(w.logs.String(), "no route to messages.bulk") {
		t.Errorf("log %s, want the request at error with the cause", w.logs)
	}
}

func TestProviderCallingTheWebhookWhilePostgresFailsGets500(t *testing.T) {
	w := newWebhooks()
	w.channels.err = errors.New("dial postgres")

	got := w.call("acme/email", webhookBody)

	if got.Code != http.StatusInternalServerError || problemBody(t, got)["type"] != problemsURL+"internal" {
		t.Errorf("status %d, body %s, want 500 internal", got.Code, got.Body)
	}
}
