package discord

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

func TestProjectConfiguringADiscordChannelMustGiveTheWebhookURL(t *testing.T) {
	got := NewNotifier().Fields().Check(nil, nil)

	want := domain.FieldErrors{{Field: "credentials.webhook_url", Rule: "required"}}
	if len(got) != 1 || got[0] != want[0] {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestProjectConfiguringADiscordChannelNeedsNoAddressOnItsRecipients(t *testing.T) {
	if !NewNotifier().Fields().AddressOptional {
		t.Error("the Provider requires an Address, but the message goes to a channel")
	}
}

func TestProjectConfiguringADiscordChannelWithAWebhookURLOfDiscordIsAccepted(t *testing.T) {
	for _, url := range []string{
		"https://discord.com/api/webhooks/123456789012345678/tok-EN_x.y",
		"https://discordapp.com/api/webhooks/1/t",
		"https://canary.discord.com/api/webhooks/1/t",
		"https://ptb.discord.com/api/webhooks/1/t",
	} {
		if err := NewNotifier().ValidateChannel(nil, map[string]any{"webhook_url": url}); err != nil {
			t.Errorf("%q refused: %v", url, err)
		}
	}
}

func TestProjectConfiguringADiscordChannelWithAWebhookURLElsewhereIsRefused(t *testing.T) {
	for name, url := range map[string]string{
		"an internal host":        "https://postgres:5432/api/webhooks/1/t",
		"a host that only ends in discord.com": "https://evil-discord.com/api/webhooks/1/t",
		"a host that only starts with it":      "https://discord.com.evil.net/api/webhooks/1/t",
		// U+0130 lowercases to "i" under Unicode folding, but net/http dials
		// xn--discord-7he.com, a registrable domain of someone else's.
		"a host that folds onto it":            "https://d\u0130scord.com/api/webhooks/1/t",
		"the same host percent-encoded":        "https://d%C4%B0scord.com/api/webhooks/1/t",
		"plain http":                           "http://discord.com/api/webhooks/1/t",
		"another path":                         "https://discord.com/api/channels/1/messages",
		"an id that is not digits":             "https://discord.com/api/webhooks/abc/t",
		"an empty token":                       "https://discord.com/api/webhooks/1/",
		"a token with a path after it":         "https://discord.com/api/webhooks/1/t/messages/2",
		"a query string":                       "https://discord.com/api/webhooks/1/t?wait=false",
		"a bare ?, which would eat the wait":   "https://discord.com/api/webhooks/1/t?",
		"a bare #, which would eat it too":     "https://discord.com/api/webhooks/1/t#",
		"a fragment":                           "https://discord.com/api/webhooks/1/t#x",
		"credentials in the URL":               "https://user:pass@discord.com/api/webhooks/1/t",
		"not a URL":                            "://",
		"empty":                                "",
	} {
		err := NewNotifier().ValidateChannel(nil, map[string]any{"webhook_url": url})

		if err == nil {
			t.Errorf("%s: %q accepted", name, url)
		}
	}
}

func TestProjectWithARefusedWebhookURLNeverSeesItsTokenEchoed(t *testing.T) {
	err := NewNotifier().ValidateChannel(nil, map[string]any{"webhook_url": "https://evil.net/api/webhooks/1/s3cr3t-token"})

	if err == nil {
		t.Fatal("accepted")
	}
	if strings.Contains(err.Error(), "s3cr3t-token") || strings.Contains(err.Error(), "evil.net") {
		t.Errorf("the error carries the URL, which holds the token: %v", err)
	}
}

// channel is a Channel whose webhook points at the test server.
func channel(base string) domain.ChannelConfig {
	return domain.ChannelConfig{Credentials: map[string]any{"webhook_url": base + "/api/webhooks/1/tok"}}
}

// serving is a Notifier whose sends land on handler, and the requests it got.
func serving(t *testing.T, handler http.HandlerFunc) (*Notifier, domain.ChannelConfig, *[]*http.Request, *[][]byte) {
	t.Helper()
	var got []*http.Request
	var bodies [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got, bodies = append(got, r), append(bodies, body)
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	n := NewNotifier()
	return n, channel(server.URL), &got, &bodies
}

// accepted answers as Discord does to ?wait=true: 200 with the message.
func accepted(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"id":"998877665544332211","channel_id":"5"}`))
}

func TestRecipientWithADiscordAddressIsMentionedInTheChannelsMessage(t *testing.T) {
	n, ch, got, bodies := serving(t, accepted)

	id, err := n.Send(context.Background(), ch, domain.OutboundDelivery{ID: uuid.New(), Address: "111222333444555666",
		Content: map[string]string{"content": "o servidor caiu"}})

	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	if id != "998877665544332211" {
		t.Errorf("provider message id %q, want the id of the message Discord saved", id)
	}
	if len(*got) != 1 {
		t.Fatalf("%d requests, want 1", len(*got))
	}
	r := (*got)[0]
	if r.Method != http.MethodPost || r.URL.Path != "/api/webhooks/1/tok" || r.URL.Query().Get("wait") != "true" {
		t.Errorf("%s %s, want POST on the webhook with wait=true", r.Method, r.URL)
	}
	want := `{"allowed_mentions":{"users":["111222333444555666"]},"content":"\u003c@111222333444555666\u003e o servidor caiu"}`
	if body := string((*bodies)[0]); body != want {
		t.Errorf("body\n%s\nwant\n%s", body, want)
	}
}

func TestRecipientWithoutADiscordAddressGetsTheMessageWithoutAMention(t *testing.T) {
	n, ch, _, bodies := serving(t, accepted)

	if _, err := n.Send(context.Background(), ch, domain.OutboundDelivery{ID: uuid.New(),
		Content: map[string]string{"content": "o servidor caiu"}}); err != nil {
		t.Fatalf("refused: %v", err)
	}

	want := `{"allowed_mentions":{"parse":[]},"content":"o servidor caiu"}`
	if body := string((*bodies)[0]); body != want {
		t.Errorf("body\n%s\nwant\n%s", body, want)
	}
}

func TestEveryoneWrittenByATemplateVariableNeverNotifiesTheWholeServer(t *testing.T) {
	// Discord documents two shapes, for parse "is mutually exclusive with the
	// other fields": users alone allows only that id, an empty parse allows none.
	for name, c := range map[string]struct {
		address string
		want    string
	}{
		"with a Recipient to mention": {"111222333444555666", `"allowed_mentions":{"users":["111222333444555666"]}`},
		"without one":                 {"", `"allowed_mentions":{"parse":[]}`},
	} {
		n, ch, _, bodies := serving(t, accepted)

		if _, err := n.Send(context.Background(), ch, domain.OutboundDelivery{ID: uuid.New(), Address: c.address,
			Content: map[string]string{"content": "@everyone @here <@&1> caiu"}}); err != nil {
			t.Fatalf("%s: refused: %v", name, err)
		}

		if body := string((*bodies)[0]); !strings.Contains(body, c.want) {
			t.Errorf("%s: body %s, want %s", name, body, c.want)
		}
	}
}

func TestRecipientWhoseAddressIsNotADiscordUserIdCostsNoRequest(t *testing.T) {
	for name, address := range map[string]string{
		"too short":   "1234567890123456",
		"too long":    "123456789012345678901",
		"not digits":  "11122233344455566a",
		"a mention":   "<@111222333444555666>",
		"with spaces": " 111222333444555666",
	} {
		n, ch, got, _ := serving(t, accepted)

		_, err := n.Send(context.Background(), ch, domain.OutboundDelivery{ID: uuid.New(), Address: address,
			Content: map[string]string{"content": "x"}})

		var pe *domain.ProviderError
		if !errors.As(err, &pe) || pe.Class != domain.ClassPermanent {
			t.Errorf("%s: error %v, want permanent", name, err)
		}
		if len(*got) != 0 {
			t.Errorf("%s: %d requests, want none", name, len(*got))
		}
	}
}

func TestContentOver2000CharactersCostsNoRequestAndIsNeverTruncated(t *testing.T) {
	n, ch, got, _ := serving(t, accepted)
	mention := "<@111222333444555666> " // 22 characters, which count against the 2000

	_, err := n.Send(context.Background(), ch, domain.OutboundDelivery{ID: uuid.New(), Address: "111222333444555666",
		Content: map[string]string{"content": strings.Repeat("a", 2001-len(mention))}})

	var pe *domain.ProviderError
	if !errors.As(err, &pe) || pe.Class != domain.ClassPermanent {
		t.Errorf("error %v, want permanent", err)
	}
	if len(*got) != 0 {
		t.Errorf("%d requests, want none: Discord would answer 400", len(*got))
	}
}

func TestContentOf2000CharactersWithTheMentionIsSent(t *testing.T) {
	n, ch, got, _ := serving(t, accepted)
	mention := "<@111222333444555666> "

	if _, err := n.Send(context.Background(), ch, domain.OutboundDelivery{ID: uuid.New(), Address: "111222333444555666",
		Content: map[string]string{"content": strings.Repeat("á", 2000-len(mention))}}); err != nil {
		t.Fatalf("refused: %v", err)
	}

	if len(*got) != 1 {
		t.Errorf("%d requests, want 1: the limit is in characters, not bytes", len(*got))
	}
}

func TestDiscordRefusingTheSendClassifiesEachAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		class  domain.ErrorClass
		code   string
	}{
		"a deleted webhook, which must never be retried": {http.StatusNotFound, `{"message":"Unknown Webhook","code":10015}`, domain.ClassPermanent, "10015"},
		"an invalid token":                               {http.StatusUnauthorized, `{"message":"401: Unauthorized","code":0}`, domain.ClassPermanent, "0"},
		"a forbidden webhook":                            {http.StatusForbidden, `{"message":"Invalid Webhook Token","code":50027}`, domain.ClassPermanent, "50027"},
		"a body Discord refuses":                         {http.StatusBadRequest, `{"message":"Cannot send an empty message","code":50006}`, domain.ClassPermanent, "50006"},
		"the rate limit":                                 {http.StatusTooManyRequests, `{"message":"You are being rate limited.","retry_after":0.75,"global":false}`, domain.ClassRateLimited, ""},
		"Discord failing":                                {http.StatusBadGateway, `<html>502</html>`, domain.ClassTransient, ""},
		"an answer with no body":                         {http.StatusServiceUnavailable, ``, domain.ClassTransient, ""},
	} {
		n, ch, _, _ := serving(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.status)
			w.Write([]byte(c.body))
		})

		_, err := n.Send(context.Background(), ch, domain.OutboundDelivery{ID: uuid.New(), Content: map[string]string{"content": "x"}})

		var pe *domain.ProviderError
		if !errors.As(err, &pe) {
			t.Errorf("%s: error %v, want a *domain.ProviderError", name, err)
			continue
		}
		if pe.Class != c.class || pe.HTTPStatus != c.status || pe.Code != c.code {
			t.Errorf("%s: %s %d %q, want %s %d %q", name, pe.Class, pe.HTTPStatus, pe.Code, c.class, c.status, c.code)
		}
		if pe.Message == "" {
			t.Errorf("%s: the error carries no message", name)
		}
	}
}

func TestDiscordRateLimitingTheSendKeepsItsRetryAfterInTheMessage(t *testing.T) {
	n, ch, _, _ := serving(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"message":"You are being rate limited.","retry_after":0.75,"global":false}`))
	})

	_, err := n.Send(context.Background(), ch, domain.OutboundDelivery{ID: uuid.New(), Content: map[string]string{"content": "x"}})

	var pe *domain.ProviderError
	if !errors.As(err, &pe) || !strings.Contains(pe.Message, "0.75") {
		t.Errorf("error %v, want the retry_after Discord asked for in the message", err)
	}
}

func TestDiscordTakingTheMessageWithoutAnIdIsStillASend(t *testing.T) {
	n, ch, _, _ := serving(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

	id, err := n.Send(context.Background(), ch, domain.OutboundDelivery{ID: uuid.New(), Content: map[string]string{"content": "x"}})

	if err != nil || id != "" {
		t.Errorf("got %q, %v; want no id and no error", id, err)
	}
}

func TestTheWebhookRouteTakesNoReportForADiscordChannel(t *testing.T) {
	_, err := NewNotifier().ParseReports(domain.ChannelConfig{}, http.Header{}, []byte(`{}`))

	if !errors.Is(err, domain.ErrNoReports) {
		t.Errorf("error %v, want domain.ErrNoReports", err)
	}
}

func TestTheSendThatNeverReachesDiscordIsRetriedWithoutLeakingTheToken(t *testing.T) {
	n := NewNotifier()
	ch := domain.ChannelConfig{Credentials: map[string]any{"webhook_url": "https://127.0.0.1:1/api/webhooks/1/s3cr3t-token"}}

	_, err := n.Send(context.Background(), ch, domain.OutboundDelivery{ID: uuid.New(), Content: map[string]string{"content": "x"}})

	var pe *domain.ProviderError
	if !errors.As(err, &pe) || pe.Class != domain.ClassTransient {
		t.Fatalf("error %v, want transient", err)
	}
	if strings.Contains(pe.Message, "s3cr3t-token") {
		t.Errorf("the error carries the token: %v", pe.Message)
	}
}

func TestDiscordTakingTheMessageWithABodyWeCannotReadIsStillASend(t *testing.T) {
	n, ch, _, _ := serving(t, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`<html>ok</html>`)) })

	id, err := n.Send(context.Background(), ch, domain.OutboundDelivery{ID: uuid.New(), Content: map[string]string{"content": "x"}})

	if err != nil || id != "" {
		t.Errorf("got %q, %v; want no id and no error", id, err)
	}
}

func TestDiscordRateLimitingWithABodyWeCannotReadNeverInventsARetryAfter(t *testing.T) {
	n, ch, _, _ := serving(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`<html>429</html>`))
	})

	_, err := n.Send(context.Background(), ch, domain.OutboundDelivery{ID: uuid.New(), Content: map[string]string{"content": "x"}})

	var pe *domain.ProviderError
	if !errors.As(err, &pe) || strings.Contains(pe.Message, "retry_after") {
		t.Errorf("error %v, want no retry_after Discord never sent", err)
	}
}

func TestProjectConfiguringADiscordChannelWithTheHostInAnyCaseIsAccepted(t *testing.T) {
	if err := NewNotifier().ValidateChannel(nil, map[string]any{"webhook_url": "https://Discord.COM/api/webhooks/1/t"}); err != nil {
		t.Errorf("refused: %v", err)
	}
}

func TestTheWebhookRedirectingElsewhereIsNeverFollowed(t *testing.T) {
	var reached bool
	internal := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	t.Cleanup(internal.Close)
	n, ch, _, _ := serving(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Redirect(w, &http.Request{}, internal.URL+"/", http.StatusFound)
	})

	_, err := n.Send(context.Background(), ch, domain.OutboundDelivery{ID: uuid.New(), Content: map[string]string{"content": "x"}})

	if reached {
		t.Error("the redirect was followed, which would reach past the allowlist")
	}
	var pe *domain.ProviderError
	if !errors.As(err, &pe) || pe.Class != domain.ClassPermanent {
		t.Errorf("error %v, want permanent: a 302 is a 3xx Discord never sends", err)
	}
}
