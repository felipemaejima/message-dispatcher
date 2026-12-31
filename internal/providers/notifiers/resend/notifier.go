package resend

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// sendTimeout keeps an in-flight send under the 20 s decided and inside the
// worker's 30 s shutdown grace (stop_grace_period in the spec foundation's Compose).
const sendTimeout = 15 * time.Second

var fields = domain.ProviderFields{
	Settings:    []domain.Field{{Name: "from", Kind: domain.KindString, Required: true}},
	Credentials: []domain.Field{{Name: "api_key", Kind: domain.KindString, Required: true}, {Name: "webhook_secret", Kind: domain.KindString}},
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
	now     func() time.Time // the clock the webhook's timestamp is held against
}

func NewNotifier() *Notifier {
	return &Notifier{http: &http.Client{Timeout: sendTimeout}, baseURL: "https://api.resend.com", now: time.Now}
}

func (n *Notifier) Fields() domain.ProviderFields { return fields }

// ValidateChannel refuses a from net/mail cannot parse and a webhook_secret,
// when present, other than whsec_ and a non-empty key in standard base64. Its
// error never carries a value, so no credential leaks into the API's response.
func (n *Notifier) ValidateChannel(settings, credentials map[string]any) error {
	from, _ := settings["from"].(string)
	if _, err := mail.ParseAddress(from); err != nil {
		return errors.New("settings.from is not a valid e-mail address")
	}
	if secret, present := credentials["webhook_secret"]; present {
		s, _ := secret.(string)
		if _, ok := webhookKey(s); !ok {
			return errors.New("credentials.webhook_secret must be whsec_ followed by the key in standard base64")
		}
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

// signatureWindow is how far, both ways, svix-timestamp may be from the clock.
const signatureWindow = 5 * 60 // seconds

// ParseReports checks the Svix signature Resend sends, with the Channel's
// webhook_secret, then translates the event
// (docs/specs/delivery-reports.md#resend). Without webhook_secret, the
// Channel takes no reports.
func (n *Notifier) ParseReports(channel domain.ChannelConfig, header http.Header, body []byte) ([]domain.DeliveryReport, error) {
	secret, _ := channel.Credentials["webhook_secret"].(string)
	key, ok := webhookKey(secret)
	if !ok {
		return nil, domain.ErrNoReports
	}
	id, timestamp, signatures := header.Get("svix-id"), header.Get("svix-timestamp"), header.Get("svix-signature")
	unix, err := strconv.ParseInt(timestamp, 10, 64)
	if id == "" || signatures == "" || err != nil {
		return nil, domain.ErrInvalidSignature
	}
	if d := n.now().Unix() - unix; d > signatureWindow || d < -signatureWindow {
		return nil, domain.ErrInvalidSignature
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + timestamp + "."))
	mac.Write(body)
	want := []byte(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	valid := false
	for _, entry := range strings.Fields(signatures) {
		version, signature, _ := strings.Cut(entry, ",")
		valid = valid || version == "v1" && hmac.Equal([]byte(signature), want)
	}
	if !valid {
		return nil, domain.ErrInvalidSignature
	}
	return translate(body)
}

// webhookKey is the HMAC key of a webhook_secret: whsec_ then a non-empty
// key in standard base64.
func webhookKey(secret string) ([]byte, bool) {
	encoded, ok := strings.CutPrefix(secret, "whsec_")
	key, err := base64.StdEncoding.DecodeString(encoded)
	return key, ok && err == nil && len(key) > 0
}

// reportTypes translates the type of a Resend event; the others carry no report.
var reportTypes = map[string]domain.ReportType{
	"email.delivered":  domain.ReportDelivered,
	"email.bounced":    domain.ReportBounced, // any bounce: its kind is not kept
	"email.complained": domain.ReportComplained,
	"email.failed":     domain.ReportRejected,
	"email.suppressed": domain.ReportRejected,
}

// errUnreadable is a signed body that is not a Resend event; it never quotes the body.
var errUnreadable = errors.New("resend: the webhook body is not an e-mail event")

// translate is the report of a Resend event, {type, created_at, data}, or none
// for a type out of reportTypes: Ref from data.tags.dispatcher_ref, empty
// when absent (data included), ReportedAt from the top-level created_at, the
// event's time, which must be there.
func translate(body []byte) ([]domain.DeliveryReport, error) {
	var event struct {
		Type      string          `json:"type"`
		CreatedAt string          `json:"created_at"`
		Data      json.RawMessage `json:"data"` // read only for an event of reportTypes
	}
	if err := json.Unmarshal(body, &event); err != nil {
		return nil, errUnreadable
	}
	typ, ok := reportTypes[event.Type]
	if !ok {
		return nil, nil
	}
	reportedAt, err := time.Parse(time.RFC3339Nano, event.CreatedAt)
	reportedAt = reportedAt.UTC()
	if reportedAt.Year() < 0 { // an offset pushed 0000 back a year: RFC 3339 cannot write it on the queue
		err = errUnreadable
	}
	var data struct {
		Tags map[string]any `json:"tags"`
	}
	if err != nil || len(event.Data) > 0 && json.Unmarshal(event.Data, &data) != nil { // data absent or null: no tags
		return nil, errUnreadable
	}
	ref, _ := data.Tags["dispatcher_ref"].(string)
	return []domain.DeliveryReport{{Ref: ref, Type: typ, ReportedAt: reportedAt}}, nil
}
