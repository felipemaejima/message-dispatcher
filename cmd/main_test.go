package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

func noEnv(string) string { return "" }

func TestOperatorWithoutKnownSubcommandSeesUsageAndExitCode2(t *testing.T) {
	for _, args := range [][]string{nil, {"bogus"}} {
		var stdout, stderr bytes.Buffer

		code := run(context.Background(), args, noEnv, &stdout, &stderr)

		if code != 2 {
			t.Errorf("args %v: exit %d, want 2", args, code)
		}
		if !strings.Contains(stderr.String(), "usage: dispatcher work") {
			t.Errorf("args %v: stderr %q has no usage", args, stderr.String())
		}
	}
}

func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

func TestOperatorBootingWorkWithBadEnvSeesEveryProblemAtOnce(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), []string{"work"}, env(map[string]string{"LOG_LEVEL": "loud"}), &stdout, &stderr)

	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	for _, want := range []string{"RABBITMQ_BROKER_URL", "LOG_LEVEL"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr %q does not mention %s", stderr.String(), want)
		}
	}
}

func TestOperatorBootingWorkWithoutResendOrOptionalsGetsDefaults(t *testing.T) {
	cfg, err := loadWorkConfig(env(map[string]string{"RABBITMQ_BROKER_URL": "amqp://x"}))

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.queue != "messages" || cfg.logLevel != slog.LevelInfo {
		t.Errorf("got queue %q level %v, want messages info", cfg.queue, cfg.logLevel)
	}
}

func TestOperatorBootingWorkGetsWhatTheEnvSays(t *testing.T) {
	cfg, err := loadWorkConfig(env(map[string]string{
		"RABBITMQ_BROKER_URL": "amqp://x",
		"MESSAGES_QUEUE":      "q",
		"LOG_LEVEL":           "debug",
		"RESEND_API_KEY":      "key",
		"EMAIL_FROM":          "from@x",
	}))

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := workConfig{brokerURL: "amqp://x", queue: "q", logLevel: slog.LevelDebug, resendAPIKey: "key", emailFrom: "from@x"}
	if cfg != want {
		t.Errorf("got %+v, want %+v", cfg, want)
	}
}

type fakeNotifier struct{ err error }

func (f fakeNotifier) Send(domain.Message) error { return f.err }

const v1Payload = `{"channel":"fake","message":{"to":["alice@example.com"],"subject":"Secret subject","body":"<p>Secret body</p>"}}`

func handleWith(t *testing.T, notifierErr error, body string) (string, error) {
	t.Helper()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	dispatcher := application.NewDispatcher(map[string]ports.Notifier{"fake": fakeNotifier{notifierErr}})

	err := handleV1(logger, dispatcher)([]byte(body))

	out := logs.String()
	for _, secret := range []string{"alice@example.com", "Secret subject", "Secret body"} {
		if strings.Contains(out, secret) {
			t.Errorf("log leaks %q: %s", secret, out)
		}
	}
	return out, err
}

func TestOperatorSeesDeliveryLoggedWithChannelButNoAddressOrContent(t *testing.T) {
	out, err := handleWith(t, nil, v1Payload)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{`"msg":"message received","channel":"fake"`, `"msg":"message delivered","channel":"fake"`} {
		if !strings.Contains(out, want) {
			t.Errorf("log %s lacks %s", out, want)
		}
	}
}

func TestOperatorSeesDeliveryRefusedByProviderLoggedWithChannelAndError(t *testing.T) {
	out, err := handleWith(t, errors.New("provider said no"), v1Payload)

	if err == nil {
		t.Fatal("want error so the message is nacked")
	}
	want := `"msg":"message refused","channel":"fake","error":"provider said no"`
	if !strings.Contains(out, want) {
		t.Errorf("log %s lacks %s", out, want)
	}
}

func TestOperatorSeesMalformedPublicationLoggedAsRefused(t *testing.T) {
	out, err := handleWith(t, nil, `{"channel":`)

	if err == nil {
		t.Fatal("want error so the message is nacked")
	}
	if !strings.Contains(out, `"msg":"message refused"`) || !strings.Contains(out, `"error":`) {
		t.Errorf("log %s lacks a refused line with error", out)
	}
}

func TestOperatorBootingWorkWithLogLevelOutsideTheFourNamesIsRefused(t *testing.T) {
	for _, lvl := range []string{"info+2", "WARN-4", "INFO"} {
		_, err := loadWorkConfig(env(map[string]string{"RABBITMQ_BROKER_URL": "amqp://x", "LOG_LEVEL": lvl}))

		if err == nil {
			t.Errorf("LOG_LEVEL=%s accepted, want boot failure", lvl)
		}
	}
}

func TestOperatorMigratingWithBadEnvSeesEveryProblemAtOnce(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), []string{"migrate"}, env(map[string]string{"LOG_LEVEL": "loud"}), &stdout, &stderr)

	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	for _, want := range []string{"DATABASE_URL is required", "LOG_LEVEL"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr %q does not mention %s", stderr.String(), want)
		}
	}
}

func TestOperatorMigratingAnUnreachableDatabaseSeesTheFailureWithoutThePassword(t *testing.T) {
	var stdout, stderr bytes.Buffer

	// Port 1 on loopback refuses at once: no network leaves the host.
	code := run(context.Background(), []string{"migrate"}, env(map[string]string{"DATABASE_URL": "postgres://app:s3cret@127.0.0.1:1/app"}), &stdout, &stderr)

	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if !strings.Contains(stdout.String(), `"msg":"migrate failed"`) {
		t.Errorf("log %s lacks the failure", stdout.String())
	}
	if strings.Contains(stdout.String()+stderr.String(), "s3cret") {
		t.Errorf("output leaks the password: %s %s", stdout.String(), stderr.String())
	}
}

func TestOperatorBootingServeWithBadLogLevelSeesTheProblem(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), []string{"serve"}, env(map[string]string{"LOG_LEVEL": "loud"}), &stdout, &stderr)

	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "LOG_LEVEL") {
		t.Errorf("stderr %q does not mention LOG_LEVEL", stderr.String())
	}
}
