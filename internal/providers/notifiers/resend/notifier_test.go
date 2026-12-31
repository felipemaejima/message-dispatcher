package resend

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

func TestProjectConfiguringAResendChannelMustGiveFromAndApiKey(t *testing.T) {
	got := NewNotifier().Fields().Check(nil, nil)

	want := domain.FieldErrors{{Field: "settings.from", Rule: "required"}, {Field: "credentials.api_key", Rule: "required"}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestProjectConfiguringAResendChannelWithAValidFromIsAccepted(t *testing.T) {
	for _, from := range []string{"a@x.com", "Acme <noreply@acme.com>"} {
		if err := NewNotifier().ValidateChannel(map[string]any{"from": from}, map[string]any{"api_key": "re_secret"}); err != nil {
			t.Errorf("from %q refused: %v", from, err)
		}
	}
}

func TestProjectConfiguringAResendChannelWithAnInvalidFromIsRefusedWithoutTheApiKeyEchoed(t *testing.T) {
	for _, from := range []any{"not an address", "a@", 42} {
		err := NewNotifier().ValidateChannel(map[string]any{"from": from}, map[string]any{"api_key": "re_secret"})

		if err == nil {
			t.Errorf("from %v accepted, want refused", from)
			continue
		}
		if strings.Contains(err.Error(), "re_secret") {
			t.Errorf("error echoes the api_key: %v", err)
		}
	}
}

// resendAnswering is a Notifier whose Resend answers status and body, and
// records the request it got.
func resendAnswering(t *testing.T, status int, body string) (*Notifier, *http.Request, *[]byte) {
	t.Helper()
	got := &http.Request{}
	var sent []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got = *r.Clone(r.Context())
		sent, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	n := NewNotifier()
	n.baseURL = srv.URL
	return n, got, &sent
}

var (
	resendChannel = domain.ChannelConfig{Settings: map[string]any{"from": "Acme <noreply@acme.com>"}, Credentials: map[string]any{"api_key": "re_secret"}}
	delivery      = domain.OutboundDelivery{ID: uuid.MustParse("0f8e2a4c-1b3d-5e5f-8a9b-0c1d2e3f4a5b"), Ref: "AAYbF2xJvQC1n3Dt0m2yQ1a9K8w7e6Rt", Address: "a@b.com",
		Content: map[string]string{"subject": "Oi", "html": "<p>x</p>", "text": "x"}}
)

func TestRecipientOfAResendDeliveryGetsTheEmailSentOnceByTheDeliveryID(t *testing.T) {
	n, req, sent := resendAnswering(t, http.StatusOK, `{"id":"49a3999c-0ce1-4ea6-ab68-afcd6dc2e794"}`)

	id, err := n.Send(context.Background(), resendChannel, delivery)

	if err != nil || id != "49a3999c-0ce1-4ea6-ab68-afcd6dc2e794" {
		t.Fatalf("got %q, %v, want Resend's id", id, err)
	}
	if req.Method != http.MethodPost || req.URL.Path != "/emails" || req.Header.Get("Authorization") != "Bearer re_secret" ||
		req.Header.Get("Idempotency-Key") != delivery.ID.String() {
		t.Errorf("request %s %s %v, want POST /emails with the api_key and the Delivery id as Idempotency-Key", req.Method, req.URL, req.Header)
	}
	var email map[string]any
	if err := json.Unmarshal(*sent, &email); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"from": "Acme <noreply@acme.com>", "to": []any{"a@b.com"}, "subject": "Oi", "html": "<p>x</p>", "text": "x",
		"tags": []any{map[string]any{"name": "dispatcher_ref", "value": delivery.Ref}}}
	if !reflect.DeepEqual(email, want) {
		t.Errorf("sent %v, want %v", email, want)
	}
}

func TestSystemSendingThroughResendGetsTheRefusalClassified(t *testing.T) {
	for _, tc := range []struct {
		status int
		class  domain.ErrorClass
	}{
		{http.StatusTooManyRequests, domain.ClassRateLimited},
		{http.StatusConflict, domain.ClassTransient}, // the same Idempotency-Key in flight: it may still succeed
		{http.StatusUnprocessableEntity, domain.ClassPermanent},
		{http.StatusUnauthorized, domain.ClassPermanent},
		{http.StatusForbidden, domain.ClassPermanent},
		{http.StatusInternalServerError, domain.ClassTransient},
		{http.StatusServiceUnavailable, domain.ClassTransient},
	} {
		n, _, _ := resendAnswering(t, tc.status, `{"statusCode":0,"name":"some_error","message":"what went wrong"}`)

		id, err := n.Send(context.Background(), resendChannel, delivery)

		var perr *domain.ProviderError
		if !errors.As(err, &perr) || id != "" {
			t.Fatalf("%d: got %q, %v, want a *domain.ProviderError", tc.status, id, err)
		}
		want := domain.ProviderError{Class: tc.class, HTTPStatus: tc.status, Code: "some_error", Message: "what went wrong"}
		if *perr != want {
			t.Errorf("%d: got %+v, want %+v", tc.status, *perr, want)
		}
	}
}

func TestSystemSendingWhileResendIsUnreachableGetsATransientError(t *testing.T) {
	n := NewNotifier()
	n.baseURL = "http://127.0.0.1:1" // port 1 on loopback refuses at once

	_, err := n.Send(context.Background(), resendChannel, delivery)

	var perr *domain.ProviderError
	if !errors.As(err, &perr) || perr.Class != domain.ClassTransient || perr.HTTPStatus != 0 {
		t.Errorf("got %v, want a transient error without status", err)
	}
	if strings.Contains(err.Error(), "re_secret") {
		t.Errorf("error echoes the api_key: %v", err)
	}
}

func TestSystemWhoseEmailResendAcceptedWithoutAnIDGetsASuccessWithoutProviderID(t *testing.T) {
	for _, body := range []string{`{}`, `not json`} {
		n, _, _ := resendAnswering(t, http.StatusOK, body)

		id, err := n.Send(context.Background(), resendChannel, delivery)

		if err != nil || id != "" {
			t.Errorf("%s: got %q, %v, want a success without id", body, id, err)
		}
	}
}

// roundTripFunc is an http.RoundTripper that is a function: the request never leaves the process.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProviderGetsTheDeliveryReferenceAsTheDispatcherRefTagBesideTheIdempotencyKey(t *testing.T) {
	var key string
	var email struct {
		Tags []struct{ Name, Value string } `json:"tags"`
	}
	n := NewNotifier()
	n.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		key = r.Header.Get("Idempotency-Key")
		if err := json.NewDecoder(r.Body).Decode(&email); err != nil {
			t.Error(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"id":"re-1"}`)), Request: r}, nil
	})

	if _, err := n.Send(context.Background(), resendChannel, delivery); err != nil {
		t.Fatal(err)
	}

	if key != delivery.ID.String() || len(email.Tags) != 1 || email.Tags[0].Name != "dispatcher_ref" || email.Tags[0].Value != delivery.Ref {
		t.Errorf("Idempotency-Key %q, tags %+v, want the Delivery id and one dispatcher_ref tag with the reference", key, email.Tags)
	}
}

// The webhook secret of the Channel and its key, as Svix documents them.
const (
	webhookSecret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
	signedAt      = 1767225600 // 2026-01-01T00:00:00Z
)

var webhookChannel = domain.ChannelConfig{Settings: resendChannel.Settings,
	Credentials: map[string]any{"api_key": "re_secret", "webhook_secret": webhookSecret}}

// at is a Notifier whose clock reads unix seconds.
func at(unix int64) *Notifier {
	n := NewNotifier()
	n.now = func() time.Time { return time.Unix(unix, 0) }
	return n
}

// sign is the svix-signature entry v1 of body, sent as id at timestamp, with secret.
func sign(secret, id string, timestamp int64, body string) string {
	key, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "%s.%d.%s", id, timestamp, body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// signed is the headers Resend sends with body, signed with the Channel's secret at signedAt.
func signed(body string) http.Header {
	return http.Header{"Svix-Id": {"msg_1"}, "Svix-Timestamp": {strconv.Itoa(signedAt)}, "Svix-Signature": {sign(webhookSecret, "msg_1", signedAt, body)}}
}

const deliveredEvent = `{"type": "email.delivered", "created_at": "2026-12-27T14:03:05.123Z",
	"data": {"created_at": "2026-12-27T14:02:00Z", "to": ["a@b.com"], "tags": {"dispatcher_ref": "AAYbF2xJvQC1n3Dt0m2yQ1a9K8w7e6Rt"}}}`

func TestResendCallingTheWebhookWithItsSignatureHasItsReportRead(t *testing.T) {
	for name, header := range map[string]http.Header{
		"one v1": signed(deliveredEvent),
		"a right v1 among others": {"Svix-Id": {"msg_1"}, "Svix-Timestamp": {strconv.Itoa(signedAt)},
			"Svix-Signature": {"v1,d3Jvbmc= v2,abc " + sign(webhookSecret, "msg_1", signedAt, deliveredEvent) + " v1a,xyz"}},
	} {
		reports, err := at(signedAt).ParseReports(webhookChannel, header, []byte(deliveredEvent))

		want := domain.DeliveryReport{Ref: "AAYbF2xJvQC1n3Dt0m2yQ1a9K8w7e6Rt", Type: domain.ReportDelivered, ReportedAt: time.Date(2026, 12, 27, 14, 3, 5, 123000000, time.UTC)}
		if err != nil || len(reports) != 1 || reports[0].Ref != want.Ref || reports[0].Type != want.Type || !reports[0].ReportedAt.Equal(want.ReportedAt) {
			t.Errorf("%s: got %+v, %v, want only %+v", name, reports, err, want)
		}
	}
}

func TestSomeoneCallingTheWebhookWithoutTheRightSignatureIsRefused(t *testing.T) {
	without := func(name string) http.Header {
		h := signed(deliveredEvent)
		h.Del(name)
		return h
	}
	for name, header := range map[string]http.Header{
		"another secret": {"Svix-Id": {"msg_1"}, "Svix-Timestamp": {strconv.Itoa(signedAt)},
			"Svix-Signature": {sign("whsec_c2VjcmV0IGRlIG91dHJhIGNvbnRh", "msg_1", signedAt, deliveredEvent)}},
		"another body":           signed(`{"type": "email.bounced"}`),
		"another id":             {"Svix-Id": {"msg_2"}, "Svix-Timestamp": {strconv.Itoa(signedAt)}, "Svix-Signature": {sign(webhookSecret, "msg_1", signedAt, deliveredEvent)}},
		"the right one as v2":    {"Svix-Id": {"msg_1"}, "Svix-Timestamp": {strconv.Itoa(signedAt)}, "Svix-Signature": {"v2," + strings.TrimPrefix(sign(webhookSecret, "msg_1", signedAt, deliveredEvent), "v1,")}},
		"without svix-id":        without("Svix-Id"),
		"without svix-timestamp": without("Svix-Timestamp"),
		"without svix-signature": without("Svix-Signature"),
		"timestamp not a number": {"Svix-Id": {"msg_1"}, "Svix-Timestamp": {"soon"}, "Svix-Signature": {sign(webhookSecret, "msg_1", signedAt, deliveredEvent)}},
	} {
		if reports, err := at(signedAt).ParseReports(webhookChannel, header, []byte(deliveredEvent)); !errors.Is(err, domain.ErrInvalidSignature) {
			t.Errorf("%s: got %+v, %v, want ErrInvalidSignature", name, reports, err)
		}
	}
}

func TestResendCallingTheWebhookIsReadOnlyWithin5MinutesOfTheClockBothWays(t *testing.T) {
	for clock, accepted := range map[int64]bool{
		signedAt + 300: true, signedAt - 300: true,
		signedAt + 301: false, signedAt - 301: false,
	} {
		_, err := at(clock).ParseReports(webhookChannel, signed(deliveredEvent), []byte(deliveredEvent))

		if accepted && err != nil || !accepted && !errors.Is(err, domain.ErrInvalidSignature) {
			t.Errorf("clock %+d s from the signature: got %v, want accepted %v", clock-signedAt, err, accepted)
		}
	}
}

func TestResendCallingTheWebhookOfAChannelWithoutWebhookSecretFindsNoReports(t *testing.T) {
	reports, err := at(signedAt).ParseReports(resendChannel, signed(deliveredEvent), []byte(deliveredEvent))

	if !errors.Is(err, domain.ErrNoReports) || reports != nil {
		t.Errorf("got %+v, %v, want ErrNoReports", reports, err)
	}
}

// event is a signed Resend event of type typ with the Delivery's tag.
func event(typ string) string {
	return `{"type": "` + typ + `", "created_at": "2026-12-27T14:03:05.123Z",
		"data": {"created_at": "2026-12-27T14:02:00Z", "tags": {"dispatcher_ref": "AAYbF2xJvQC1n3Dt0m2yQ1a9K8w7e6Rt", "other": "x"}}}`
}

func TestResendReportingAnEmailEventHasItTranslatedByTheTableWithTheEventsTime(t *testing.T) {
	for typ, want := range map[string]domain.ReportType{
		"email.delivered": domain.ReportDelivered, "email.bounced": domain.ReportBounced, "email.complained": domain.ReportComplained,
		"email.failed": domain.ReportRejected, "email.suppressed": domain.ReportRejected,
		"email.sent": "", "email.delivery_delayed": "", "email.opened": "", "email.clicked": "", "email.scheduled": "", "email.received": "",
		"contact.created": "", "domain.updated": "",
	} {
		body := event(typ)
		reports, err := at(signedAt).ParseReports(webhookChannel, signed(body), []byte(body))

		switch {
		case err != nil:
			t.Errorf("%s: %v", typ, err)
		case want == "" && len(reports) != 0:
			t.Errorf("%s: got %+v, want no report", typ, reports)
		case want != "" && (len(reports) != 1 || reports[0].Type != want || reports[0].Ref != "AAYbF2xJvQC1n3Dt0m2yQ1a9K8w7e6Rt" ||
			!reports[0].ReportedAt.Equal(time.Date(2026, 12, 27, 14, 3, 5, 123000000, time.UTC))):
			t.Errorf("%s: got %+v, want one %s at the top-level created_at", typ, reports, want)
		}
	}
}

func TestResendReportingAnEmailSentOutsideTheServiceHasAnEmptyRef(t *testing.T) {
	for _, data := range []string{`, "data": {}`, `, "data": {"tags": {"other": "x"}}`, `, "data": {"tags": null}`, `, "data": null`, ``} {
		body := `{"type": "email.bounced", "created_at": "2026-12-27T14:03:05Z"` + data + `}`
		reports, err := at(signedAt).ParseReports(webhookChannel, signed(body), []byte(body))

		if err != nil || len(reports) != 1 || reports[0].Ref != "" {
			t.Errorf("body %s: got %+v, %v, want one report with an empty Ref", body, reports, err)
		}
	}
}

func TestResendSendingASignedBodyItsAdapterDoesNotUnderstandGetsAnErrorThatQuotesNothing(t *testing.T) {
	for _, body := range []string{
		`not json a@b.com`,
		`{"type": "email.delivered", "data": {"tags": {}}}`,
		`{"type": "email.delivered", "created_at": "yesterday a@b.com", "data": {}}`,
		`{"type": "email.delivered", "created_at": "2026-12-27T14:03:05Z", "data": "a@b.com"}`,
		`{"type": "email.delivered", "created_at": "0000-01-01T00:00:00+01:00", "data": {}}`, // year -1 in UTC: no RFC 3339 for the queue
	} {
		reports, err := at(signedAt).ParseReports(webhookChannel, signed(body), []byte(body))

		if err == nil || errors.Is(err, domain.ErrInvalidSignature) || errors.Is(err, domain.ErrNoReports) || reports != nil {
			t.Errorf("body %s: got %+v, %v, want another error", body, reports, err)
		} else if strings.Contains(err.Error(), "a@b.com") {
			t.Errorf("body %s: error quotes the body: %v", body, err)
		}
	}
}

func TestProjectConfiguringAResendChannelMayGiveAWebhookSecretOnlyAsWhsecAndBase64(t *testing.T) {
	if f := NewNotifier().Fields().Credentials; !reflect.DeepEqual(f, []domain.Field{{Name: "api_key", Kind: domain.KindString, Required: true},
		{Name: "webhook_secret", Kind: domain.KindString}}) {
		t.Errorf("credentials declared %+v, want api_key and the optional webhook_secret", f)
	}
	for secret, accepted := range map[string]bool{
		webhookSecret: true, "whsec_c2VjcmV0": true,
		"MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw": false, "whsec_": false, "whsec_not base64!": false, "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaS": false, "": false,
	} {
		err := NewNotifier().ValidateChannel(resendChannel.Settings, map[string]any{"api_key": "re_secret", "webhook_secret": secret})

		if accepted != (err == nil) {
			t.Errorf("webhook_secret %q: got %v, want accepted %v", secret, err, accepted)
		}
		if err != nil && len(secret) > len("whsec_") && strings.Contains(err.Error(), secret) {
			t.Errorf("error echoes the webhook_secret: %v", err)
		}
	}
}
