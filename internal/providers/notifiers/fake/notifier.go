// Package fake is a Provider that sends without the network, for dev and benchmark.
package fake

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// fields has no credentials, and the content of Resend, so one Template serves both.
var fields = domain.ProviderFields{
	Settings: []domain.Field{
		{Name: "latency_ms", Kind: domain.KindNumber},
		{Name: "jitter_ms", Kind: domain.KindNumber},
		{Name: "error_rate", Kind: domain.KindNumber},
	},
	Content: []domain.Field{
		{Name: "subject", Kind: domain.KindLine, Required: true},
		{Name: "html", Kind: domain.KindHTML, Required: true},
		{Name: "text", Kind: domain.KindText},
	},
}

// maxWaitMs caps latency_ms and jitter_ms at a minute, which keeps Send's wait
// within a time.Duration.
const maxWaitMs = 60000

// Notifier waits and fails as its Channel's settings say, all of them 0 when omitted.
type Notifier struct{}

func NewNotifier() *Notifier { return &Notifier{} }

func (n *Notifier) Fields() domain.ProviderFields { return fields }

// ValidateChannel takes settings already held by fields.Check, so every one
// present is a float64, and gives every broken one in a single-line message.
func (n *Notifier) ValidateChannel(settings, _ map[string]any) error {
	var broken []string
	for _, name := range []string{"latency_ms", "jitter_ms"} {
		if v, _ := settings[name].(float64); v < 0 || v > maxWaitMs || v != math.Trunc(v) {
			broken = append(broken, "settings."+name+" must be an integer from 0 to 60000")
		}
	}
	if v, _ := settings["error_rate"].(float64); v < 0 || v > 1 {
		broken = append(broken, "settings.error_rate must be from 0 to 1")
	}
	if len(broken) > 0 {
		return errors.New(strings.Join(broken, "; "))
	}
	return nil
}

// Send waits latency_ms ± a uniform jitter_ms, never below 0, unless ctx ends
// first; then it fails, transient, with probability error_rate: rand.Float64 is
// in [0, 1), so 1 always fails and 0 never. A send returns a fresh UUID as the
// Provider's message id.
func (n *Notifier) Send(ctx context.Context, channel domain.ChannelConfig, _ domain.OutboundDelivery) (string, error) {
	latency, _ := channel.Settings["latency_ms"].(float64)
	jitter, _ := channel.Settings["jitter_ms"].(float64)
	errorRate, _ := channel.Settings["error_rate"].(float64)
	wait := time.NewTimer(time.Duration(max(0, latency+(2*rand.Float64()-1)*jitter) * float64(time.Millisecond)))
	defer wait.Stop()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-wait.C:
	}
	if rand.Float64() < errorRate {
		return "", &domain.ProviderError{Class: domain.ClassTransient, Message: "fake provider: simulated failure"}
	}
	return uuid.New().String(), nil
}

// ParseReports is always domain.ErrNoReports: the fake emits no reports.
func (n *Notifier) ParseReports(domain.ChannelConfig, http.Header, []byte) ([]domain.DeliveryReport, error) {
	return nil, domain.ErrNoReports
}
