package fake

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

func channel(settings map[string]any) domain.ChannelConfig {
	return domain.ChannelConfig{Settings: settings, Credentials: map[string]any{}}
}

func TestSystemSendingThroughAFakeChannelWithErrorRate1AlwaysGetsAnError(t *testing.T) {
	for range 100 {
		if err := NewNotifier().Send(context.Background(), channel(map[string]any{"error_rate": 1.0}), domain.Message{}); err == nil {
			t.Fatal("got nil, want an error on every send")
		}
	}
}

func TestSystemSendingThroughAFakeChannelWithErrorRate0NeverGetsAnError(t *testing.T) {
	for _, settings := range []map[string]any{{"error_rate": 0.0}, {}} {
		for range 100 {
			if err := NewNotifier().Send(context.Background(), channel(settings), domain.Message{}); err != nil {
				t.Fatalf("settings %v: got %v, want no error", settings, err)
			}
		}
	}
}

func TestSystemStoppingWhileAFakeSendWaitsHasTheWaitInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, cancel)
	start := time.Now()

	err := NewNotifier().Send(ctx, channel(map[string]any{"latency_ms": 60000.0}), domain.Message{})

	if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Errorf("got %v after %v, want context.Canceled right after the cancel", err, time.Since(start))
	}
}

func TestSystemSendingThroughAFakeChannelWithLatencyWaitsAtLeastIt(t *testing.T) {
	start := time.Now()

	err := NewNotifier().Send(context.Background(), channel(map[string]any{"latency_ms": 50.0}), domain.Message{})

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
