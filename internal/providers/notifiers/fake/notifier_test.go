package fake

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

func channel(settings map[string]any) domain.ChannelConfig {
	return domain.ChannelConfig{Settings: settings, Credentials: map[string]any{}}
}

func TestSystemSendingThroughAFakeChannelWithErrorRate1AlwaysGetsATransientError(t *testing.T) {
	for range 100 {
		id, err := NewNotifier().Send(context.Background(), channel(map[string]any{"error_rate": 1.0}), domain.OutboundDelivery{})
		var perr *domain.ProviderError
		if !errors.As(err, &perr) || perr.Class != domain.ClassTransient || id != "" {
			t.Fatalf("got %q, %v, want a transient error on every send", id, err)
		}
	}
}

func TestSystemSendingThroughAFakeChannelWithErrorRate0NeverGetsAnErrorAndGetsAFreshID(t *testing.T) {
	seen := map[string]bool{}
	for _, settings := range []map[string]any{{"error_rate": 0.0}, {}} {
		for range 100 {
			id, err := NewNotifier().Send(context.Background(), channel(settings), domain.OutboundDelivery{})
			if _, perr := uuid.Parse(id); err != nil || perr != nil || seen[id] {
				t.Fatalf("settings %v: got %q, %v, want a fresh UUID and no error", settings, id, err)
			}
			seen[id] = true
		}
	}
}

func TestSystemStoppingWhileAFakeSendWaitsHasTheWaitInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, cancel)
	start := time.Now()

	_, err := NewNotifier().Send(ctx, channel(map[string]any{"latency_ms": 60000.0}), domain.OutboundDelivery{})

	if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Errorf("got %v after %v, want context.Canceled right after the cancel", err, time.Since(start))
	}
}

func TestSystemSendingThroughAFakeChannelWithLatencyWaitsAtLeastIt(t *testing.T) {
	start := time.Now()

	_, err := NewNotifier().Send(context.Background(), channel(map[string]any{"latency_ms": 50.0}), domain.OutboundDelivery{})

	if err != nil || time.Since(start) < 50*time.Millisecond {
		t.Errorf("got %v after %v, want nil after at least 50ms", err, time.Since(start))
	}
}

func TestIntegratedSystemConfiguringAFakeChannelHasLatencyJitterAndErrorRateChecked(t *testing.T) {
	for _, settings := range []map[string]any{
		{},
		{"latency_ms": 0.0, "jitter_ms": 0.0, "error_rate": 0.0},
		{"latency_ms": 120.0, "jitter_ms": 30.0, "error_rate": 1.0},
		{"error_rate": 0.25},
		{"latency_ms": 60000.0, "jitter_ms": 60000.0},
	} {
		if err := NewNotifier().ValidateChannel(settings, map[string]any{}); err != nil {
			t.Errorf("settings %v: got %v, want accepted", settings, err)
		}
	}
	for _, settings := range []map[string]any{
		{"latency_ms": 1.5},
		{"latency_ms": -1.0},
		{"jitter_ms": 0.5},
		{"jitter_ms": -10.0},
		{"latency_ms": 60001.0},
		{"jitter_ms": 1e300}, // would overflow time.Duration in Send
		{"error_rate": 1.01},
		{"error_rate": -0.1},
	} {
		if err := NewNotifier().ValidateChannel(settings, map[string]any{}); err == nil {
			t.Errorf("settings %v: got nil, want refused", settings)
		}
	}
}

func TestIntegratedSystemReadsWhatTheFakeDeclares(t *testing.T) {
	want := domain.ProviderFields{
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

	if got := NewNotifier().Fields(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestProviderCallingTheWebhookOfAFakeChannelFindsNoReports(t *testing.T) {
	reports, err := NewNotifier().ParseReports(channel(nil), http.Header{"Svix-Id": {"msg_1"}}, []byte(`{"type": "email.delivered"}`))

	if !errors.Is(err, domain.ErrNoReports) || reports != nil {
		t.Errorf("got %v, %v, want ErrNoReports", reports, err)
	}
}
