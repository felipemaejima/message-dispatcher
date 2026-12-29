package resend

import (
	"context"
	"os"
	"testing"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// TestRecipientGetsARealEmailThroughResend sends a real e-mail, only with
// RESEND_API_KEY, from RESEND_TEST_FROM to RESEND_TEST_TO; the CI never has it.
func TestRecipientGetsARealEmailThroughResend(t *testing.T) {
	if testing.Short() {
		t.Skip("integracao: exige RESEND_API_KEY e envia e-mail real")
	}
	if os.Getenv("RESEND_API_KEY") == "" {
		t.Skip("integracao: sem RESEND_API_KEY no ambiente")
	}
	channel := domain.ChannelConfig{
		Settings:    map[string]any{"from": os.Getenv("RESEND_TEST_FROM")},
		Credentials: map[string]any{"api_key": os.Getenv("RESEND_API_KEY")},
	}
	delivery := domain.OutboundDelivery{ID: uuid.New(), Address: os.Getenv("RESEND_TEST_TO"),
		Content: map[string]string{"subject": "Integration Test", "html": "<h1>Teste de integração</h1>"}}

	id, err := NewNotifier().Send(context.Background(), channel, delivery)

	if err != nil || id == "" {
		t.Fatalf("got %q, %v, want Resend's message id", id, err)
	}
}
