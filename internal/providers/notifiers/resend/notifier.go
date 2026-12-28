package resend

import (
	"net/http"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/resend/resend-go/v3"
)

// sendTimeout keeps an in-flight send inside the worker's 30 s shutdown grace
// (stop_grace_period in the spec foundation's Compose).
const sendTimeout = 20 * time.Second

type Notifier struct {
	client *resend.Client
	from   string
}

func NewNotifier(apiKey, from string) *Notifier {
	return &Notifier{
		client: resend.NewCustomClient(&http.Client{Timeout: sendTimeout}, apiKey),
		from:   from,
	}
}

func (n *Notifier) Send(
	message domain.Message,
) error {

	params := &resend.SendEmailRequest{
		From:    n.from,
		To:      message.To,
		Subject: message.Subject,
		Html:    message.Body,
	}

	_, err := n.client.Emails.Send(params)

	return err
}
