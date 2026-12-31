// Package discord is a Provider that posts to a Discord channel through the
// channel's webhook (docs/specs/discord.md).
package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// sendTimeout is the Resend adapter's, inside the worker's 30 s shutdown grace.
const sendTimeout = 15 * time.Second

// fields: the webhook carries the channel it posts to, so there is nothing
// non-secret to configure, and the Recipient's Address only decides the mention.
var fields = domain.ProviderFields{
	Credentials:     []domain.Field{{Name: "webhook_url", Kind: domain.KindString, Required: true}},
	Content:         []domain.Field{{Name: "content", Kind: domain.KindText, Required: true}},
	AddressOptional: true,
}

// webhookHosts is where a webhook_url may point. The URL comes from a Project
// key, and the worker runs on the network of Postgres, the broker and Redis, so
// without the allowlist a Project could send bytes of its choosing to an
// internal service (ADR 0001).
var webhookHosts = map[string]bool{"discord.com": true, "discordapp.com": true, "canary.discord.com": true, "ptb.discord.com": true}

// webhookPath is the Execute Webhook route: the webhook's id, all digits, and
// its token, which carries no slash.
var webhookPath = regexp.MustCompile(`^/api/webhooks/[0-9]+/[^/]+$`)

// snowflake is a Discord id: 17 to 20 digits. ValidateChannel never sees an
// Address, so the Address is held against it on Send.
var snowflake = regexp.MustCompile(`^[0-9]{17,20}$`)

// maxContent is what Discord takes in content, in characters.
const maxContent = 2000

// mentions is allowed_mentions. An empty parse is what Discord documents as
// "completely suppress all mentions", so an @everyone, @here or role mention a
// Template variable wrote notifies nobody; users then names the only id the
// message may mention, the Recipient's. The doc calls parse "mutually
// exclusive with the other fields", but its one invalid example is parse
// naming the same type as the explicit list (parse: ["users"] with users), and
// discord.py sends exactly this shape for "only this user", always with parse.
type mentions map[string][]string

// allowNone allows no mention at all; allowOnly, only the id it carries.
var allowNone = mentions{"parse": {}}

func allowOnly(id string) mentions { return mentions{"parse": {}, "users": {id}} }

// message is the Execute Webhook body.
type message struct {
	AllowedMentions mentions `json:"allowed_mentions"`
	Content         string   `json:"content"`
}

// Notifier posts through the webhook of the Channel it is given.
type Notifier struct {
	http *http.Client
}

func NewNotifier() *Notifier {
	// No redirect is followed: the allowlist would otherwise end at the first
	// hop, and Discord's Execute Webhook never redirects.
	return &Notifier{http: &http.Client{Timeout: sendTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (n *Notifier) Fields() domain.ProviderFields { return fields }

// ValidateChannel refuses a webhook_url that is not an Execute Webhook route of
// Discord over https. Its error never carries the URL, which holds the token.
func (n *Notifier) ValidateChannel(_, credentials map[string]any) error {
	raw, _ := credentials["webhook_url"].(string)
	u, err := url.Parse(raw)
	// No "?" or "#" at all: Send appends its own ?wait=true, which a query would
	// duplicate and a fragment would swallow, wait included. User is credentials
	// that belong nowhere near a webhook.
	if err != nil || u.Scheme != "https" || !webhookHosts[lowerASCII(u.Host)] ||
		!webhookPath.MatchString(u.Path) || strings.ContainsAny(raw, "?#") || u.User != nil {
		return errors.New("credentials.webhook_url must be https://<discord.com, discordapp.com, canary.discord.com or ptb.discord.com>/api/webhooks/<id>/<token>, with no query or fragment")
	}
	return nil
}

// Send posts the content to the Channel's webhook, with the Recipient
// mentioned when it has an Address: a mention only resolves if the id is in
// allowed_mentions.users too, which a Template cannot reach, so the adapter
// builds it. wait=true makes Discord answer 200 with the message it saved,
// whose id becomes the Attempt's provider_message_id; without it the answer is
// 204 and a message that was not saved gives no error. An Address that is no
// snowflake and content over maxContent are permanent before the network: the
// request would be refused, and 4xx counts against Discord's invalid-request ban.
func (n *Notifier) Send(ctx context.Context, channel domain.ChannelConfig, delivery domain.OutboundDelivery) (string, error) {
	m := message{AllowedMentions: allowNone, Content: delivery.Content["content"]}
	if delivery.Address != "" {
		if !snowflake.MatchString(delivery.Address) {
			return "", &domain.ProviderError{Class: domain.ClassPermanent, Message: "the Address is not a Discord user id"}
		}
		m.AllowedMentions = allowOnly(delivery.Address)
		m.Content = "<@" + delivery.Address + "> " + m.Content
	}
	if utf8.RuneCountInString(m.Content) > maxContent {
		return "", &domain.ProviderError{Class: domain.ClassPermanent, Message: "the content, with the mention, is over 2000 characters"}
	}
	body, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	webhookURL, _ := channel.Credentials["webhook_url"].(string)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL+"?wait=true", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.http.Do(req)
	if err != nil { // *url.Error carries the URL, token included, so only its message goes on
		return "", &domain.ProviderError{Class: domain.ClassTransient, Message: "discord: the request did not complete"}
	}
	defer resp.Body.Close()
	var answer struct {
		ID         string  `json:"id"`
		Message    string  `json:"message"`
		Code       *int    `json:"code"`
		RetryAfter float64 `json:"retry_after"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&answer)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return answer.ID, nil // taken: an unreadable answer leaves the id empty (NULL in the Attempt)
	}
	// 5xx is transient; 429 is the rate limit; everything else is permanent:
	// repeating the same body gives the same 4xx, a 404 retried gets the IP
	// restricted ("you should not attempt to use it again"), and a 3xx is a
	// redirect Discord does not send and this adapter does not follow.
	class := domain.ClassPermanent
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		class = domain.ClassRateLimited
	case resp.StatusCode >= 500:
		class = domain.ClassTransient
	}
	detail := answer.Message
	if detail == "" {
		detail = resp.Status
	}
	code := ""
	if answer.Code != nil { // 0 is a code of its own ("General error"), absent is not
		code = strconv.Itoa(*answer.Code)
	}
	if class == domain.ClassRateLimited && answer.RetryAfter > 0 {
		// The retry_after only goes in the message: an Attempt cannot ask for a
		// delay, and the linear backoff already waits minutes, not seconds.
		detail += " retry_after " + strconv.FormatFloat(answer.RetryAfter, 'f', -1, 64) + "s"
	}
	return "", &domain.ProviderError{Class: class, HTTPStatus: resp.StatusCode, Code: code, Message: detail}
}

// lowerASCII is host lowercased, or "" when it is not all ASCII, which no
// allowlisted host is. Unicode folding would make it one: strings.ToLower maps
// U+0130 to "i", so "dİscord.com" would pass the allowlist while net/http dials
// xn--discord-7he.com, a domain someone else can register.
func lowerASCII(host string) string {
	var b strings.Builder
	for i := range len(host) {
		c := host[i]
		if c >= utf8.RuneSelf {
			return ""
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// ParseReports is always domain.ErrNoReports: Discord says nothing after it
// takes the message.
func (n *Notifier) ParseReports(domain.ChannelConfig, http.Header, []byte) ([]domain.DeliveryReport, error) {
	return nil, domain.ErrNoReports
}
