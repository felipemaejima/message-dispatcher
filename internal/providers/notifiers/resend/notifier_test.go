package resend

import (
	"strings"
	"testing"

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
