package resend

import (
	"os"
	"testing"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

func TestSendEmail(t *testing.T) {
	if testing.Short() {
		t.Skip("integracao: exige RESEND_API_KEY e envia e-mail real")
	}

	if os.Getenv("RESEND_API_KEY") == "" {
		t.Skip("integracao: sem RESEND_API_KEY no ambiente")
	}

	notifier := NewNotifier(os.Getenv("RESEND_API_KEY"), os.Getenv("EMAIL_FROM"))

	message := domain.Message{
		To: []string{
			"felipemaejima@gmail.com",
		},
		Subject: "Integration Test",
		Body:    "<h1>Teste de integração</h1>",
	}

	err := notifier.Send(message)

	if err != nil {
		t.Fatalf("erro ao enviar email: %v", err)
	}
}
