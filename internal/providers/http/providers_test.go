package http

import (
	"context"
	"net/http"
	"testing"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/gin-gonic/gin"
)

// declaring is a Notifier that only declares its fields.
type declaring domain.ProviderFields

func (d declaring) Fields() domain.ProviderFields           { return domain.ProviderFields(d) }
func (declaring) ValidateChannel(_, _ map[string]any) error { return nil }
func (declaring) Send(context.Context, domain.ChannelConfig, domain.OutboundDelivery) (string, error) {
	return "", nil
}
func (declaring) ParseReports(domain.ChannelConfig, http.Header, []byte) ([]domain.DeliveryReport, error) {
	return nil, domain.ErrNoReports
}

// withNotifiers returns a router whose Provider registry is notifiers.
func withNotifiers(notifiers map[string]ports.Notifier) *gin.Engine {
	s := testServices()
	s.Notifiers = notifiers
	return router(newTestLogger(), s)
}

func TestIntegratedSystemReadsWhatEachRegisteredProviderDeclaresByName(t *testing.T) {
	r := withNotifiers(map[string]ports.Notifier{
		"zeta": declaring{
			Settings:    []domain.Field{{Name: "from", Kind: domain.KindString, Required: true}, {Name: "a", Kind: domain.KindBoolean}},
			Content:     []domain.Field{{Name: "html", Kind: domain.KindHTML, Required: true}},
			MaxAttempts: 3, // never listed
		},
		"alpha": declaring{AddressOptional: true}, // a Provider that reaches the Recipient without an Address
	})
	for _, key := range []string{manageKey, adminKey} {
		w := get(r, "/v1/providers?limit=0&cursor=garbage", "Bearer "+key)

		want := `{"data":[` +
			`{"name":"alpha","settings":[],"credentials":[],"content":[],"address_optional":true},` +
			`{"name":"zeta","settings":[{"name":"from","kind":"string","required":true},{"name":"a","kind":"boolean","required":false}],` +
			`"credentials":[],"content":[{"name":"html","kind":"html","required":true}],"address_optional":false}` +
			`],"next_cursor":null}`
		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Errorf("%s: status %d, body %s\nwant 200, %s", key[:12], w.Code, w.Body.String(), want)
		}
	}
}

func TestIntegratedSystemWithAPublishKeyCannotReadTheProviders(t *testing.T) {
	r := withNotifiers(map[string]ports.Notifier{"alpha": declaring{}})
	for _, key := range []string{publishKey, instanceKey} {
		w := get(r, "/v1/providers", "Bearer "+key)

		if w.Code != http.StatusForbidden || problemBody(t, w)["type"] != problemsURL+"forbidden" {
			t.Errorf("%s: status %d, body %s, want 403 forbidden", key[:12], w.Code, w.Body.String())
		}
	}
}
