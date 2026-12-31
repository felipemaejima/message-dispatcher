package resend

import (
	"context"
	"os"
	"testing"
	"time"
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
	id := uuid.New()
	delivery := domain.OutboundDelivery{ID: id, Ref: domain.EncodeDeliveryRef(id, time.Now()), Address: os.Getenv("RESEND_TEST_TO"),
		Content: map[string]string{"subject": "Integration Test", "html": "<h1>Teste de integração</h1>"}}

	messageID, err := NewNotifier().Send(context.Background(), channel, delivery)

	if err != nil || messageID == "" {
		t.Fatalf("got %q, %v, want Resend's message id", messageID, err)
	}
}
