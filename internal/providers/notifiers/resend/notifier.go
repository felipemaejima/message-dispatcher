package resend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// sendTimeout keeps an in-flight send under the 20 s decided and inside the
// worker's 30 s shutdown grace (stop_grace_period in the spec foundation's Compose).
const sendTimeout = 15 * time.Second

var fields = domain.ProviderFields{
	Settings:    []domain.Field{{Name: "from", Kind: domain.KindString, Required: true}},
	Credentials: []domain.Field{{Name: "api_key", Kind: domain.KindString, Required: true}},
	Content: []domain.Field{
		{Name: "subject", Kind: domain.KindLine, Required: true},
		{Name: "html", Kind: domain.KindHTML, Required: true},
		{Name: "text", Kind: domain.KindText},
	},
}

// Notifier sends through Resend's HTTP API with the configuration of the
// Channel it is given.
type Notifier struct {
	http    *http.Client
	baseURL string
}

func NewNotifier() *Notifier {
	return &Notifier{http: &http.Client{Timeout: sendTimeout}, baseURL: "https://api.resend.com"}
}

func (n *Notifier) Fields() domain.ProviderFields { return fields }

// ValidateChannel refuses a from net/mail cannot parse. Its error never
// carries a value, so no credential leaks into the API's response.
func (n *Notifier) ValidateChannel(settings, _ map[string]any) error {
	from, _ := settings["from"].(string)
	if _, err := mail.ParseAddress(from); err != nil {
		return errors.New("settings.from is not a valid e-mail address")
	}
	return nil
}

// Send posts the e-mail with the Delivery id as Idempotency-Key, so a
// redelivery within Resend's window sends it once, and the Delivery's
// reference as the tag dispatcher_ref, which Resend echoes in its webhooks. A 2xx is a success, with
// Resend's id when it gave one. A 429 is rate_limited, a 409 (another call with
// the same Idempotency-Key in flight, which may still succeed) transient,
// another 4xx permanent (a wrong api_key included), and a 5xx, a network error
// or the timeout transient.
func (n *Notifier) Send(ctx context.Context, channel domain.ChannelConfig, delivery domain.OutboundDelivery) (string, error) {
	from, _ := channel.Settings["from"].(string)
	apiKey, _ := channel.Credentials["api_key"].(string)
	email := map[string]any{"from": from, "to": []string{delivery.Address}, "subject": delivery.Content["subject"], "html": delivery.Content["html"],
		"tags": []map[string]string{{"name": "dispatcher_ref", "value": delivery.Ref}}}
	if text := delivery.Content["text"]; text != "" { // optional
		email["text"] = text
	}
	body, err := json.Marshal(email)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.baseURL+"/emails", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", delivery.ID.String())
	resp, err := n.http.Do(req)
	if err != nil { // *url.Error carries the URL, never the header
		return "", &domain.ProviderError{Class: domain.ClassTransient, Message: err.Error()}
	}
	defer resp.Body.Close()
	var answer struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Message string `json:"message"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&answer)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return answer.ID, nil // accepted: without an id in the answer, "" (NULL in the Attempt)
	}
	class := domain.ClassTransient
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		class = domain.ClassRateLimited
	case resp.StatusCode == http.StatusConflict: // the same Idempotency-Key in flight: transient
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		class = domain.ClassPermanent
	}
	if answer.Message == "" {
		answer.Message = resp.Status
	}
	return "", &domain.ProviderError{Class: class, HTTPStatus: resp.StatusCode, Code: answer.Name, Message: answer.Message}
}
