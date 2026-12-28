package resend

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/resend/resend-go/v3"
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

// Notifier sends through Resend with the configuration of the Channel it is given.
type Notifier struct {
	http *http.Client
}

func NewNotifier() *Notifier {
	return &Notifier{http: &http.Client{Timeout: sendTimeout}}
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

func (n *Notifier) Send(ctx context.Context, channel domain.ChannelConfig, message domain.Message) error {
	from, _ := channel.Settings["from"].(string)
	apiKey, _ := channel.Credentials["api_key"].(string)
	_, err := resend.NewCustomClient(n.http, apiKey).Emails.SendWithContext(ctx, &resend.SendEmailRequest{
		From:    from,
		To:      message.To,
		Subject: message.Subject,
		Html:    message.Body,
	})
	return err
}
