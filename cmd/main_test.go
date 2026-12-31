package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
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

// bareLogger is a JSON logger at info without the fixed fields, for tests of a line's own fields.
func bareLogger(w io.Writer) *slog.Logger { return slog.New(slog.NewJSONHandler(w, nil)) }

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
		"serve":              {"DATABASE_URL is required", "LOG_LEVEL", "CREDENTIALS_KEY is required", "RABBITMQ_BROKER_URL is required"},
		"rotate-credentials": {"DATABASE_URL is required", "LOG_LEVEL", "CREDENTIALS_KEY is required"},
		"work":               {"DATABASE_URL is required", "LOG_LEVEL", "CREDENTIALS_KEY is required", "RABBITMQ_BROKER_URL is required", "HISTORY_RETENTION_DAYS"},
		"migrate":            {"DATABASE_URL is required", "LOG_LEVEL"},
	} {
		var stdout, stderr bytes.Buffer

		code := run(context.Background(), []string{subcommand}, env(map[string]string{"LOG_LEVEL": "loud", "HISTORY_RETENTION_DAYS": "0"}), &stdout, &stderr)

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

func TestOperatorChoosingABrokerIsAskedOnlyForThatBrokersURL(t *testing.T) {
	for broker, want := range map[string]struct{ asked, notAsked string }{
		"":         {"RABBITMQ_BROKER_URL is required", "REDIS_URL"},
		"rabbitmq": {"RABBITMQ_BROKER_URL is required", "REDIS_URL"},
		"redis":    {"REDIS_URL is required", "RABBITMQ_BROKER_URL"},
	} {
		var stdout, stderr bytes.Buffer

		code := run(context.Background(), []string{"serve"}, env(map[string]string{"BROKER": broker}), &stdout, &stderr)

		if code != 1 || !strings.Contains(stderr.String(), want.asked) || strings.Contains(stderr.String(), want.notAsked) {
			t.Errorf("BROKER=%q: exit %d, stderr %q, want %s and no %s", broker, code, stderr.String(), want.asked, want.notAsked)
		}
	}
}

func TestOperatorChoosingAnUnknownBrokerSeesServeAndWorkNotStart(t *testing.T) {
	vars := maps.Clone(workEnv)
	vars["BROKER"] = "kafka"
	for _, cmd := range []string{"serve", "work"} {
		var stdout, stderr bytes.Buffer

		code := run(context.Background(), []string{cmd}, env(vars), &stdout, &stderr)

		if code != 1 || !strings.Contains(stderr.String(), `BROKER "kafka" must be rabbitmq or redis`) {
			t.Errorf("%s: exit %d, stderr %q, want the BROKER refused", cmd, code, stderr.String())
		}
	}
}

func TestOperatorBootingServeOnRedisGetsTheRedisURL(t *testing.T) {
	cfg, err := loadServeConfig(env(map[string]string{"BROKER": "redis", "REDIS_URL": "redis://x", "DATABASE_URL": "postgres://x", "CREDENTIALS_KEY": devKey}))

	if err != nil || cfg.broker != "redis" || cfg.brokerURL != "redis://x" {
		t.Errorf("got %+v (%v), want broker redis on redis://x", cfg, err)
	}
}

func TestOperatorBootingWorkOnRedisGetsTheRedisURL(t *testing.T) {
	cfg, err := loadWorkConfig(env(map[string]string{"BROKER": "redis", "REDIS_URL": "redis://x", "DATABASE_URL": "postgres://x", "CREDENTIALS_KEY": devKey}))

	if err != nil || cfg.broker != "redis" || cfg.brokerURL != "redis://x" {
		t.Errorf("got %+v (%v), want work on redis://x", cfg, err)
	}
}

func TestOperatorRotatingCredentialsNeedsNoBroker(t *testing.T) {
	var stdout, stderr bytes.Buffer

	run(context.Background(), []string{"rotate-credentials"}, noEnv, &stdout, &stderr)

	if strings.Contains(stderr.String(), "RABBITMQ_BROKER_URL") {
		t.Errorf("stderr %q asks for the broker", stderr.String())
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
	cfg, err := loadCredentialsConfig(env(map[string]string{"DATABASE_URL": "postgres://x", "CREDENTIALS_KEY": devKey, "CREDENTIALS_KEY_PREVIOUS": ""}))

	if err != nil || string(cfg.credentialsKey) != "0123456789abcdef0123456789abcdef" || cfg.credentialsKeyPrevious != nil {
		t.Errorf("got key %q previous %q (%v), want the decoded key and no previous", cfg.credentialsKey, cfg.credentialsKeyPrevious, err)
	}

	cfg, err = loadCredentialsConfig(env(map[string]string{"DATABASE_URL": "postgres://x", "CREDENTIALS_KEY": devKey, "CREDENTIALS_KEY_PREVIOUS": devKey}))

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

// workEnv is the least work boots with.
var workEnv = map[string]string{"RABBITMQ_BROKER_URL": "amqp://x", "DATABASE_URL": "postgres://x", "CREDENTIALS_KEY": devKey}

func TestOperatorBootingWorkWithoutOptionalsGetsDefaults(t *testing.T) {
	cfg, err := loadWorkConfig(env(workEnv))

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.queue != "messages" || cfg.logLevel != slog.LevelInfo || cfg.retentionDays != 30 || cfg.credentialsKeyPrevious != nil {
		t.Errorf("got queue %q level %v retention %d, want messages info 30", cfg.queue, cfg.logLevel, cfg.retentionDays)
	}
}

func TestOperatorBootingWorkGetsWhatTheEnvSays(t *testing.T) {
	vars := maps.Clone(workEnv)
	maps.Copy(vars, map[string]string{"MESSAGES_QUEUE": "q", "LOG_LEVEL": "debug", "HISTORY_RETENTION_DAYS": "90", "CREDENTIALS_KEY_PREVIOUS": devKey})

	cfg, err := loadWorkConfig(env(vars))

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.brokerURL != "amqp://x" || cfg.databaseURL != "postgres://x" || cfg.queue != "q" || cfg.logLevel != slog.LevelDebug ||
		cfg.retentionDays != 90 || string(cfg.credentialsKey) != "0123456789abcdef0123456789abcdef" || cfg.credentialsKeyPrevious == nil {
		t.Errorf("got %+v", cfg)
	}
}

func TestOperatorBootingWorkWithARetentionThatIsNotAPositiveIntegerIsRefused(t *testing.T) {
	for _, days := range []string{"0", "-1", "1.5", "30d", " 30"} {
		vars := maps.Clone(workEnv)
		vars["HISTORY_RETENTION_DAYS"] = days

		if _, err := loadWorkConfig(env(vars)); err == nil || !strings.Contains(err.Error(), "HISTORY_RETENTION_DAYS") {
			t.Errorf("HISTORY_RETENTION_DAYS=%q: got %v, want boot failure naming it", days, err)
		}
	}
}

func TestOperatorBootingServeReadsTheBrokerAndQueue(t *testing.T) {
	cfg, err := loadServeConfig(env(map[string]string{"RABBITMQ_BROKER_URL": "amqp://x", "DATABASE_URL": "postgres://x", "CREDENTIALS_KEY": devKey}))

	if err != nil || cfg.brokerURL != "amqp://x" || cfg.queue != "messages" {
		t.Errorf("got %+v (%v), want the broker and the queue messages", cfg, err)
	}
}

func TestOperatorBootingWorkWithLogLevelOutsideTheFourNamesIsRefused(t *testing.T) {
	for _, lvl := range []string{"info+2", "WARN-4", "INFO"} {
		vars := maps.Clone(workEnv)
		vars["LOG_LEVEL"] = lvl
		_, err := loadWorkConfig(env(vars))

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

func TestOperatorReadingTheLogOfAnySubcommandSeesWhichSubcommandAndVersionWroteEachLine(t *testing.T) {
	vars := map[string]string{"DATABASE_URL": "postgres://app:s3cret@127.0.0.1:1/app", "RABBITMQ_BROKER_URL": "amqp://127.0.0.1:1",
		"CREDENTIALS_KEY": devKey, "LOG_LEVEL": "debug"}
	for _, cmd := range []string{"serve", "work", "migrate", "rotate-credentials"} {
		var stdout, stderr bytes.Buffer

		run(context.Background(), []string{cmd}, env(vars), &stdout, &stderr)

		lines := bytes.Split(bytes.TrimSpace(stdout.Bytes()), []byte("\n"))
		if len(stdout.Bytes()) == 0 {
			t.Errorf("%s: no log line", cmd)
		}
		for _, line := range lines {
			if bytes.Count(line, []byte(`"version":`)) != 1 || !bytes.Contains(line, []byte(`"cmd":"`+cmd+`","version":"dev"`)) {
				t.Errorf("%s: line %s, want cmd %s and version dev once", cmd, line, cmd)
			}
		}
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

		code := reportRotation(bareLogger(&stdout), 3, tc.unreadable, tc.err)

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

func TestOperatorSeesOneLinePerPartitionJobThatChangedSomethingAndOnlyACreationGiveUpAtBootStopsTheWorker(t *testing.T) {
	dropGaveUp := fmt.Errorf("%w: deliveries_p20261201", postgres.ErrDropGaveUp)
	createGaveUp := fmt.Errorf("%w: deliveries_p20270105", postgres.ErrCreateGaveUp)
	for _, tc := range []struct {
		created, dropped, deleted int
		err                       error
		boot, fails               bool
		wants                     []string
	}{
		{0, 0, 0, nil, false, false, nil},
		{0, 0, 3, nil, false, false, []string{`"level":"INFO","msg":"partitions maintained","created":0,"dropped":0,"idempotency_keys_deleted":3`}},
		{4, 4, 0, nil, false, false, []string{`"level":"INFO","msg":"partitions maintained","created":4,"dropped":4`}},
		{0, 1, 0, dropGaveUp, false, false, []string{`"level":"INFO","msg":"partitions maintained","created":0,"dropped":1`,
			`"level":"WARN","msg":"partition job gave up","error":"partition drop gave up waiting for a lock: deliveries_p20261201"`}},
		{0, 1, 0, dropGaveUp, true, false, []string{`"level":"INFO","msg":"partitions maintained","created":0,"dropped":1`,
			`"level":"WARN","msg":"partition job gave up","error":"partition drop gave up waiting for a lock: deliveries_p20261201"`}},
		{1, 0, 0, createGaveUp, false, false, []string{`"level":"INFO","msg":"partitions maintained","created":1,"dropped":0`,
			`"level":"WARN","msg":"partition job gave up","error":"partition creation gave up waiting for a lock: deliveries_p20270105"`}},
		{1, 0, 0, createGaveUp, true, true, nil},
		{0, 0, 0, errors.New("conn reset"), false, true, nil},
	} {
		var stdout bytes.Buffer

		err := reportPartitions(bareLogger(&stdout), tc.created, tc.dropped, tc.deleted, tc.err, tc.boot)

		if (err != nil) != tc.fails {
			t.Errorf("%d %d %d %v boot %v: error %v, want failure %v", tc.created, tc.dropped, tc.deleted, tc.err, tc.boot, err, tc.fails)
		}
		lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
		if stdout.Len() == 0 {
			lines = nil
		}
		if len(lines) != len(tc.wants) {
			t.Fatalf("%d %d %d %v boot %v: log %q, want %q", tc.created, tc.dropped, tc.deleted, tc.err, tc.boot, lines, tc.wants)
		}
		for i, want := range tc.wants {
			if !strings.Contains(lines[i], want) {
				t.Errorf("%d %d %d %v boot %v: line %q lacks %s", tc.created, tc.dropped, tc.deleted, tc.err, tc.boot, lines[i], want)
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

	registry, err := notifiers(getenv)
	if err != nil {
		t.Fatal(err)
	}
	httpapi.New(slog.New(slog.NewJSONHandler(io.Discard, nil)), httpapi.Services{Keys: keys, Notifiers: registry}).ServeHTTP(w, req)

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

		if !slices.Equal(got, []string{"discord", "resend"}) {
			t.Errorf("FAKE_PROVIDER_ENABLED=%q: providers %v, want [discord resend]", value, got)
		}
	}
}

func TestOperatorWithFakeProviderEnabledTrueHasTheFakeProvider(t *testing.T) {
	got := providerNames(t, env(map[string]string{"FAKE_PROVIDER_ENABLED": "true"}))

	if !slices.Equal(got, []string{"discord", "fake", "resend"}) {
		t.Errorf("providers %v, want [discord fake resend]", got)
	}
}

// allowing is a Provider that declares only the most Attempts it allows.
type allowing int

func (a allowing) Fields() domain.ProviderFields           { return domain.ProviderFields{MaxAttempts: int(a)} }
func (allowing) ValidateChannel(_, _ map[string]any) error { return nil }
func (allowing) Send(context.Context, domain.ChannelConfig, domain.OutboundDelivery) (string, error) {
	return "", nil
}
func (allowing) ParseReports(domain.ChannelConfig, http.Header, []byte) ([]domain.DeliveryReport, error) {
	return nil, domain.ErrNoReports
}

func TestOperatorBootingWithAProviderAllowingAttemptsOutOf0To8IsRefused(t *testing.T) {
	for _, n := range []int{9, -1} {
		err := checkProviders(map[string]ports.Notifier{"resend": allowing(0), "slow": allowing(n)})

		if err == nil || !strings.Contains(err.Error(), "slow") {
			t.Errorf("MaxAttempts %d: error %v, want one naming the Provider", n, err)
		}
	}
	for _, n := range []int{0, 1, 8} {
		if err := checkProviders(map[string]ports.Notifier{"slow": allowing(n)}); err != nil {
			t.Errorf("MaxAttempts %d: error %v, want nil", n, err)
		}
	}
	if _, err := notifiers(env(map[string]string{"FAKE_PROVIDER_ENABLED": "true"})); err != nil {
		t.Errorf("resend and fake: error %v, want nil", err)
	}
}

func TestOperatorSeesTheWorkerPauseOnceOnAPostgresOutageAndResumeWhenItAnswers(t *testing.T) {
	var stdout bytes.Buffer
	consumes, pings := 0, 0
	consume := func(context.Context) error {
		if consumes++; consumes == 1 {
			return ports.ErrConsumerPaused
		}
		return nil // the SIGTERM after the resume
	}
	ping := func(context.Context) error {
		if pings++; pings < 3 {
			return errors.New("connection refused")
		}
		return nil
	}

	err := consumeWithPauses(context.Background(), bareLogger(&stdout), time.Millisecond, consume, ping)

	if err != nil || consumes != 2 || pings != 3 {
		t.Errorf("error %v, %d consumes, %d pings, want nil, 2 and 3: probe until Postgres answers, then consume again", err, consumes, pings)
	}
	log := stdout.String()
	if strings.Count(log, `"level":"ERROR","msg":"consumer paused"`) != 1 || strings.Count(log, `"level":"INFO","msg":"consumer resumed"`) != 1 {
		t.Errorf("log %s, want one error for the pause and one info for the resume", log)
	}
}

func TestOperatorStoppingAPausedWorkerHasItExitAtOnce(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	consumes := 0
	consume := func(context.Context) error {
		consumes++
		time.AfterFunc(10*time.Millisecond, stop) // SIGTERM while paused
		return ports.ErrConsumerPaused
	}
	ping := func(context.Context) error { return errors.New("connection refused") }
	done := make(chan error, 1)

	go func() {
		done <- consumeWithPauses(ctx, bareLogger(io.Discard), time.Hour, consume, ping)
	}()

	select {
	case err := <-done:
		if err != nil || consumes != 1 {
			t.Errorf("error %v after %d consumes, want nil after 1", err, consumes)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the paused worker did not exit on SIGTERM")
	}
}

func TestOperatorBootingWithATelemetryAddressListenRefusesSeesTheProcessNotStart(t *testing.T) {
	for _, subcommand := range []string{"serve", "work"} {
		vars := maps.Clone(workEnv)
		vars["TELEMETRY_ADDR"] = "9090" // no colon: net.Listen refuses it, before the database or the broker
		var stdout, stderr bytes.Buffer

		code := run(context.Background(), []string{subcommand}, env(vars), &stdout, &stderr)

		if code != 1 || !strings.Contains(stdout.String(), "missing port in address") {
			t.Errorf("%s: exit %d, stdout %q, want 1 with the listen error", subcommand, code, stdout.String())
		}
	}
}

// healthOn is the env of a healthcheck aimed at a telemetry port answering status to /health.
func healthOn(t *testing.T, status int) func(string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	_, port, _ := strings.Cut(srv.Listener.Addr().String(), ":")
	return env(map[string]string{"TELEMETRY_ADDR": ":" + port})
}

func TestComposeProbingAContainerGets0OnlyWhenItsHealthAnswers200(t *testing.T) {
	noListener := httptest.NewServer(http.NotFoundHandler())
	_, freed, _ := strings.Cut(noListener.Listener.Addr().String(), ":")
	noListener.Close()
	for name, tc := range map[string]struct {
		getenv func(string) string
		want   int
	}{
		"200":         {healthOn(t, http.StatusOK), 0},
		"503":         {healthOn(t, http.StatusServiceUnavailable), 1},
		"no listener": {env(map[string]string{"TELEMETRY_ADDR": "127.0.0.1:" + freed}), 1},
	} {
		var stdout, stderr bytes.Buffer

		code := run(context.Background(), []string{"healthcheck"}, tc.getenv, &stdout, &stderr)

		if code != tc.want || stdout.Len()+stderr.Len() != 0 {
			t.Errorf("%s: exit %d, stdout %q, stderr %q, want %d and nothing printed", name, code, stdout.String(), stderr.String(), tc.want)
		}
	}
}

func TestOperatorProbingABootingProcessSeesACheckFailUntilWhatItChecksIsOpen(t *testing.T) {
	c := lateCheck{name: "postgres", logger: bareLogger(io.Discard)}
	if c.check(context.Background()) == nil {
		t.Error("unset check: nil, want a failure")
	}
	down := errors.New("down")

	c.set(func(context.Context) error { return down })

	if err := c.check(context.Background()); err != down {
		t.Errorf("set check: %v, want the function's error", err)
	}
}

func TestOperatorSeesAHealthCheckFailureLoggedOncePerOutageWithItsCause(t *testing.T) {
	var stdout bytes.Buffer
	c := lateCheck{name: "postgres", logger: bareLogger(&stdout)}
	c.check(context.Background()) // booting: not ready, not an outage
	var down error
	c.set(func(context.Context) error { return down })

	for _, err := range []error{errors.New("connection refused"), errors.New("connection refused"), nil, errors.New("no route to host")} {
		down = err
		c.check(context.Background())
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	want := []string{
		`"level":"ERROR","msg":"health check failed","check":"postgres","error":"connection refused"`,
		`"level":"ERROR","msg":"health check failed","check":"postgres","error":"no route to host"`,
	}
	if len(lines) != len(want) {
		t.Fatalf("log %s, want one error per outage, none while booting", stdout.String())
	}
	for i, w := range want {
		if !strings.Contains(lines[i], w) {
			t.Errorf("line %s, want %s", lines[i], w)
		}
	}
}

func TestAnOperatorRunningTheBinaryOutsideComposeGetsTheTelemetryPortOnLoopbackOnly(t *testing.T) {
	if got := telemetryAddr(env(nil)); got != "127.0.0.1:9090" {
		t.Errorf("telemetryAddr without TELEMETRY_ADDR = %q, want 127.0.0.1:9090", got)
	}
}
