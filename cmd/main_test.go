package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
	httpapi "github.com/felipemaejima/message-dispatcher/internal/providers/http"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres"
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

func TestOperatorBootingWithBadEnvSeesEveryProblemAtOnce(t *testing.T) {
	for subcommand, wants := range map[string][]string{
		"serve":              {"DATABASE_URL is required", "LOG_LEVEL", "CREDENTIALS_KEY is required"},
		"rotate-credentials": {"DATABASE_URL is required", "LOG_LEVEL", "CREDENTIALS_KEY is required"},
		"work":               {"RABBITMQ_BROKER_URL is required", "LOG_LEVEL"},
		"migrate":            {"DATABASE_URL is required", "LOG_LEVEL"},
	} {
		var stdout, stderr bytes.Buffer

		code := run(context.Background(), []string{subcommand}, env(map[string]string{"LOG_LEVEL": "loud"}), &stdout, &stderr)

		if code != 1 {
			t.Errorf("%s: exit %d, want 1", subcommand, code)
		}
		for _, want := range wants {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("%s: stderr %q does not mention %s", subcommand, stderr.String(), want)
			}
		}
	}
}

func TestOperatorMigratingOrHandlingInstanceKeysNeedsNoCredentialsKey(t *testing.T) {
	for _, args := range [][]string{{"migrate"}, {"instance-key", "list"}} {
		var stdout, stderr bytes.Buffer

		run(context.Background(), args, noEnv, &stdout, &stderr)

		if strings.Contains(stderr.String(), "CREDENTIALS_KEY") {
			t.Errorf("%v: stderr %q asks for the credentials key", args, stderr.String())
		}
	}
}

// devKey is a valid CREDENTIALS_KEY: 32 bytes in standard base64.
const devKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

func TestOperatorBootingServeGetsTheDecodedCredentialsKeysAndAnEmptyPreviousCountsAsAbsent(t *testing.T) {
	cfg, err := loadServeConfig(env(map[string]string{"DATABASE_URL": "postgres://x", "CREDENTIALS_KEY": devKey, "CREDENTIALS_KEY_PREVIOUS": ""}))

	if err != nil || string(cfg.credentialsKey) != "0123456789abcdef0123456789abcdef" || cfg.credentialsKeyPrevious != nil {
		t.Errorf("got key %q previous %q (%v), want the decoded key and no previous", cfg.credentialsKey, cfg.credentialsKeyPrevious, err)
	}

	cfg, err = loadServeConfig(env(map[string]string{"DATABASE_URL": "postgres://x", "CREDENTIALS_KEY": devKey, "CREDENTIALS_KEY_PREVIOUS": devKey}))

	if err != nil || string(cfg.credentialsKeyPrevious) != "0123456789abcdef0123456789abcdef" {
		t.Errorf("got previous %q (%v), want the decoded previous key", cfg.credentialsKeyPrevious, err)
	}
}

func TestOperatorBootingServeWithAMalformedCredentialsKeyIsToldWhichWithoutTheValue(t *testing.T) {
	for _, bad := range []string{"not base64!", "MDEyMzQ1Njc4OWFiY2RlZg==", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY"} {
		for _, name := range []string{"CREDENTIALS_KEY", "CREDENTIALS_KEY_PREVIOUS"} {
			vars := map[string]string{"CREDENTIALS_KEY": devKey}
			vars[name] = bad
			var stdout, stderr bytes.Buffer

			code := run(context.Background(), []string{"serve"}, env(vars), &stdout, &stderr)

			if code != 1 || !strings.Contains(stderr.String(), name+" must be 32 bytes in base64") || !strings.Contains(stderr.String(), "DATABASE_URL is required") {
				t.Errorf("%s=%q: exit %d, stderr %q, want 1 naming %s along with DATABASE_URL", name, bad, code, stderr.String(), name)
			}
			if strings.Contains(stderr.String(), bad) {
				t.Errorf("%s=%q: stderr %q echoes the value", name, bad, stderr.String())
			}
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

// fakeNotifier records what the v1 dispatcher hands to Send.
type fakeNotifier struct {
	err     error
	channel domain.ChannelConfig
	message domain.Message
}

func (f *fakeNotifier) Fields() domain.ProviderFields             { return domain.ProviderFields{} }
func (f *fakeNotifier) ValidateChannel(_, _ map[string]any) error { return nil }
func (f *fakeNotifier) Send(_ context.Context, channel domain.ChannelConfig, message domain.Message) error {
	f.channel, f.message = channel, message
	return f.err
}

const v1Payload = `{"channel":"resend","message":{"to":["alice@example.com"],"subject":"Secret subject","body":"<p>Secret body</p>"}}`

var v1Env = workConfig{resendAPIKey: "re_secret", emailFrom: "noreply@acme.com"}

func handleWith(t *testing.T, notifier *fakeNotifier, body string) (string, error) {
	t.Helper()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	dispatcher := v1Dispatcher(v1Env, map[string]ports.Notifier{"resend": notifier, "fake": notifier})

	err := handleV1(context.Background(), logger, dispatcher)([]byte(body))

	out := logs.String()
	for _, secret := range []string{"alice@example.com", "Secret subject", "Secret body", "re_secret", "noreply@acme.com"} {
		if strings.Contains(out, secret) {
			t.Errorf("log leaks %q: %s", secret, out)
		}
	}
	return out, err
}

func TestSystemPublishingAV1MessageHasItSentByResendWithTheChannelBuiltFromTheEnv(t *testing.T) {
	notifier := &fakeNotifier{}

	if _, err := handleWith(t, notifier, v1Payload); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if notifier.channel.Settings["from"] != "noreply@acme.com" || notifier.channel.Credentials["api_key"] != "re_secret" {
		t.Errorf("Send got channel %+v, want from and api_key from the env", notifier.channel)
	}
	if notifier.message.Subject != "Secret subject" || len(notifier.message.To) != 1 || notifier.message.To[0] != "alice@example.com" {
		t.Errorf("Send got message %+v, want the published one", notifier.message)
	}
}

func TestSystemPublishingAV1MessageToAProviderOtherThanResendHasItRefused(t *testing.T) {
	notifier := &fakeNotifier{}

	_, err := handleWith(t, notifier, `{"channel":"fake","message":{"to":["alice@example.com"]}}`)

	if err == nil {
		t.Fatal("want error so the message is nacked")
	}
	if notifier.message.To != nil {
		t.Errorf("Send was called with %+v, want no send", notifier.message)
	}
}

func TestOperatorSeesDeliveryLoggedWithChannelButNoAddressOrContent(t *testing.T) {
	out, err := handleWith(t, &fakeNotifier{}, v1Payload)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{`"msg":"message received","channel":"resend"`, `"msg":"message delivered","channel":"resend"`} {
		if !strings.Contains(out, want) {
			t.Errorf("log %s lacks %s", out, want)
		}
	}
}

func TestOperatorSeesDeliveryRefusedByProviderLoggedWithChannelAndError(t *testing.T) {
	out, err := handleWith(t, &fakeNotifier{err: errors.New("provider said no")}, v1Payload)

	if err == nil {
		t.Fatal("want error so the message is nacked")
	}
	want := `"msg":"message refused","channel":"resend","error":"provider said no"`
	if !strings.Contains(out, want) {
		t.Errorf("log %s lacks %s", out, want)
	}
}

func TestOperatorSeesMalformedPublicationLoggedAsRefused(t *testing.T) {
	out, err := handleWith(t, &fakeNotifier{}, `{"channel":`)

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

func TestOperatorRotatingCredentialsSeesEachUnreadableChannelAndTheCountsAndExitsByThem(t *testing.T) {
	for _, tc := range []struct {
		unreadable []postgres.ChannelRef
		err        error
		code       int
		wants      []string
	}{
		{nil, nil, 0, []string{`"level":"INFO","msg":"rotate-credentials finished","rotated":3,"unreadable":0`}},
		{[]postgres.ChannelRef{{Project: "acme", Name: "lost"}}, nil, 1, []string{
			`"level":"ERROR","msg":"credentials unreadable","project":"acme","channel":"lost"`,
			`"level":"INFO","msg":"rotate-credentials finished","rotated":3,"unreadable":1`}},
		{nil, errors.New("conn reset"), 1, []string{`"level":"ERROR","msg":"rotate-credentials failed","rotated":3,"error":"conn reset"`}},
	} {
		var stdout bytes.Buffer

		code := reportRotation(newLogger(&stdout, slog.LevelInfo), 3, tc.unreadable, tc.err)

		if code != tc.code {
			t.Errorf("%v %v: exit %d, want %d", tc.unreadable, tc.err, code, tc.code)
		}
		for _, want := range tc.wants {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("%v %v: log %s lacks %s", tc.unreadable, tc.err, stdout.String(), want)
			}
		}
	}
}

func instanceKeyWithFake(t *testing.T, fake *portstest.Keys, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = instanceKeyWith(context.Background(), args, application.NewInstanceKeys(fake), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestOperatorCreatingAnInstanceKeyGetsOnlyTheKeyOnStdoutAndTheWarningOnStderr(t *testing.T) {
	fake := &portstest.Keys{}

	code, stdout, stderr := instanceKeyWithFake(t, fake, "create")

	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if !regexp.MustCompile(`^mdi_[A-Za-z0-9_-]{43}\n$`).MatchString(stdout) {
		t.Fatalf("stdout %q, quer só a chave mdi_ numa linha", stdout)
	}
	key := strings.TrimSuffix(stdout, "\n")
	if !strings.Contains(stderr, "not be shown again") || strings.Contains(stderr, key) {
		t.Errorf("stderr %q, quer o aviso sem a chave", stderr)
	}
	hash := sha256.Sum256([]byte(key))
	if len(fake.Stored) != 1 || fake.Stored[0].Prefix != key[:12] || !bytes.Equal(fake.Stored[0].Hash, hash[:]) {
		t.Errorf("guardou %+v, quer o prefix %q e o SHA-256 da chave", fake.Stored, key[:12])
	}
}

func TestOperatorCreatingTwoInstanceKeysGetsTwoDifferentKeys(t *testing.T) {
	fake := &portstest.Keys{}

	_, first, _ := instanceKeyWithFake(t, fake, "create")
	_, second, _ := instanceKeyWithFake(t, fake, "create")

	if first == second {
		t.Errorf("as duas chaves são %q", first)
	}
}

func TestOperatorListingInstanceKeysSeesActiveAndRevokedOnesTabSeparated(t *testing.T) {
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	revoked := time.Date(2026, 2, 3, 4, 5, 6, 0, time.FixedZone("BRT", -3*3600))
	fake := &portstest.Keys{Stored: []portstest.Key{
		{Key: domain.Key{ID: "id-1", Prefix: "mdi_aaaaaaaa", CreatedAt: created}},
		{Key: domain.Key{ID: "id-2", Prefix: "mdi_bbbbbbbb", CreatedAt: created, RevokedAt: &revoked}},
	}}

	code, stdout, stderr := instanceKeyWithFake(t, fake, "list")

	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	want := "id-1\tmdi_aaaaaaaa\t2026-01-02T03:04:05Z\t\n" +
		"id-2\tmdi_bbbbbbbb\t2026-01-02T03:04:05Z\t2026-02-03T07:05:06Z\n"
	if stdout != want {
		t.Errorf("stdout %q, quer %q", stdout, want)
	}
}

func TestOperatorRevokingAnInstanceKeySeesItListedAsRevokedAndNothingPrinted(t *testing.T) {
	fake := &portstest.Keys{Stored: []portstest.Key{{Key: domain.Key{ID: "id-1", Prefix: "mdi_aaaaaaaa"}}}}

	code, stdout, stderr := instanceKeyWithFake(t, fake, "revoke", "id-1")

	if code != 0 || stdout != "" || stderr != "" {
		t.Errorf("exit %d, stdout %q, stderr %q, quer 0 e nada impresso", code, stdout, stderr)
	}
	if fake.Stored[0].RevokedAt == nil {
		t.Error("a chave segue ativa")
	}
}

func TestOperatorRevokingAnUnknownInstanceKeySeesExitCode1AndWhy(t *testing.T) {
	code, stdout, stderr := instanceKeyWithFake(t, &portstest.Keys{}, "revoke", "nope")

	if code != 1 || stdout != "" || !strings.Contains(stderr, "nope") {
		t.Errorf("exit %d, stdout %q, stderr %q, quer 1 e o id no stderr", code, stdout, stderr)
	}
}

func TestOperatorMisusingInstanceKeySeesUsageAndExitCode2(t *testing.T) {
	for _, args := range [][]string{{}, {"bogus"}, {"create", "x"}, {"list", "x"}, {"revoke"}, {"revoke", "a", "b"}, {"--help"}} {
		var stdout, stderr bytes.Buffer

		code := run(context.Background(), append([]string{"instance-key"}, args...), noEnv, &stdout, &stderr)

		if code != 2 || !strings.Contains(stderr.String(), "usage: dispatcher instance-key") {
			t.Errorf("args %v: exit %d, stderr %q, quer 2 e o uso", args, code, stderr.String())
		}
	}
}

func TestOperatorRunningInstanceKeyWithoutDatabaseURLIsTold(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run(context.Background(), []string{"instance-key", "list"}, noEnv, &stdout, &stderr)

	if code != 1 || !strings.Contains(stderr.String(), "DATABASE_URL is required") {
		t.Errorf("exit %d, stderr %q, quer 1 e DATABASE_URL", code, stderr.String())
	}
}

func TestOperatorCreatingAnInstanceKeyOnAnUnreachableDatabaseGetsNoKeyAndNoPassword(t *testing.T) {
	var stdout, stderr bytes.Buffer

	// Port 1 on loopback refuses at once: no network leaves the host.
	code := run(context.Background(), []string{"instance-key", "create"}, env(map[string]string{"DATABASE_URL": "postgres://app:s3cret@127.0.0.1:1/app"}), &stdout, &stderr)

	if code != 1 || stdout.String() != "" || stderr.String() == "" {
		t.Errorf("exit %d, stdout %q, stderr %q, quer 1, stdout vazio e o erro", code, stdout.String(), stderr.String())
	}
	if strings.Contains(stderr.String(), "s3cret") {
		t.Errorf("stderr vaza a senha: %s", stderr.String())
	}
}

// providerNames is the names GET /v1/providers lists on an API wired with notifiers(getenv).
func providerNames(t *testing.T, getenv func(string) string) []string {
	t.Helper()
	const key = "mdk_manage00000000000000000000000000000000000"
	keys := &portstest.Keys{Stored: []portstest.Key{{Key: domain.Key{ID: "00000000-0000-0000-0000-000000000001",
		Project: "acme", Scope: domain.ScopeManage, Prefix: domain.KeyPrefix(key)}, Hash: domain.HashKey(key)}}}
	req := httptest.NewRequest(http.MethodGet, "/v1/providers", nil)
	req.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()

	httpapi.New(slog.New(slog.NewJSONHandler(io.Discard, nil)), httpapi.Services{Keys: keys, Notifiers: notifiers(getenv)}).ServeHTTP(w, req)

	var page struct {
		Data []struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
		t.Fatalf("status %d, body %s", w.Code, w.Body.String())
	}
	var names []string
	for _, p := range page.Data {
		names = append(names, p.Name)
	}
	return names
}

func TestOperatorWithoutFakeProviderEnabledTrueHasNoFakeProvider(t *testing.T) {
	for _, value := range []string{"", "false", "1", "TRUE", "yes"} {
		got := providerNames(t, env(map[string]string{"FAKE_PROVIDER_ENABLED": value}))

		if !slices.Equal(got, []string{"resend"}) {
			t.Errorf("FAKE_PROVIDER_ENABLED=%q: providers %v, want [resend]", value, got)
		}
	}
}

func TestOperatorWithFakeProviderEnabledTrueHasTheFakeProvider(t *testing.T) {
	got := providerNames(t, env(map[string]string{"FAKE_PROVIDER_ENABLED": "true"}))

	if !slices.Equal(got, []string{"fake", "resend"}) {
		t.Errorf("providers %v, want [fake resend]", got)
	}
}
