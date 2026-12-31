package resend

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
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
