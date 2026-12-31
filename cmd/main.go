package main

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/brokers/rabbitmq"
	"github.com/felipemaejima/message-dispatcher/internal/providers/brokers/redis"
	httpapi "github.com/felipemaejima/message-dispatcher/internal/providers/http"
	"github.com/felipemaejima/message-dispatcher/internal/providers/notifiers/discord"
	"github.com/felipemaejima/message-dispatcher/internal/providers/notifiers/fake"
	"github.com/felipemaejima/message-dispatcher/internal/providers/notifiers/resend"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres"
	"github.com/felipemaejima/message-dispatcher/internal/providers/telemetry"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	context.AfterFunc(ctx, stop) // a second signal kills the process
	os.Exit(run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// run dispatches the subcommand; ctx ends on SIGTERM or Ctrl-C.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "serve":
			return serve(ctx, args[1:], getenv, stdout, stderr)
		case "work":
			return work(ctx, args[1:], getenv, stdout, stderr)
		case "migrate":
			return migrate(ctx, args[1:], getenv, stdout, stderr)
		case "instance-key":
			return instanceKey(ctx, args[1:], getenv, stdout, stderr)
		case "rotate-credentials":
			return rotateCredentials(ctx, args[1:], getenv, stdout, stderr)
		case "healthcheck":
			return healthcheck(ctx, getenv)
		}
	}
	fmt.Fprintf(stderr, "dispatcher %s\nusage: dispatcher work|migrate|serve|instance-key|rotate-credentials|healthcheck\n", version)
	return 2
}

// boot rejects flags (no subcommand has one yet) and a bad config; 0 means carry on.
func boot(name string, args []string, stderr io.Writer, cfgErr error) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if cfgErr != nil {
		fmt.Fprintln(stderr, cfgErr)
		return 1
	}
	return 0
}

// newLogger is the logger of the subcommand cmd, every line with cmd and the
// binary's version, made the slog.Default(). A subcommand that never logs
// (instance-key, healthcheck) never calls it.
func newLogger(stdout io.Writer, level slog.Level, cmd string) *slog.Logger {
	logger := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: level})).With("cmd", cmd, "version", version)
	slog.SetDefault(logger)
	return logger
}

var logLevels = map[string]slog.Level{
	"debug": slog.LevelDebug,
	"info":  slog.LevelInfo,
	"warn":  slog.LevelWarn,
	"error": slog.LevelError,
}

// databaseConfig is what migrate reads, and the other configs with more.
type databaseConfig struct {
	databaseURL string
	logLevel    slog.Level
}

// loadDatabaseConfig reports every missing or invalid variable at once.
func loadDatabaseConfig(getenv func(string) string) (databaseConfig, error) {
	databaseURL, missing := required(getenv, "DATABASE_URL")
	level, err := loadLogLevel(getenv)
	return databaseConfig{databaseURL: databaseURL, logLevel: level}, errors.Join(missing, err)
}

// credentialsConfig is what rotate-credentials reads: the database and the
// credentials keys, decoded.
type credentialsConfig struct {
	databaseConfig
	credentialsKey         []byte
	credentialsKeyPrevious []byte // nil when absent
}

// loadCredentialsConfig reports every missing or invalid variable at once.
// CREDENTIALS_KEY_PREVIOUS is optional: empty counts as absent.
func loadCredentialsConfig(getenv func(string) string) (credentialsConfig, error) {
	db, dbErr := loadDatabaseConfig(getenv)
	cfg := credentialsConfig{databaseConfig: db}
	var keyErr, previousErr error
	if getenv("CREDENTIALS_KEY") == "" {
		keyErr = errors.New("CREDENTIALS_KEY is required")
	} else {
		cfg.credentialsKey, keyErr = credentialsKey(getenv, "CREDENTIALS_KEY")
	}
	if getenv("CREDENTIALS_KEY_PREVIOUS") != "" {
		cfg.credentialsKeyPrevious, previousErr = credentialsKey(getenv, "CREDENTIALS_KEY_PREVIOUS")
	}
	return cfg, errors.Join(dbErr, keyErr, previousErr)
}

// serveConfig is what serve reads: the credentials config, the broker and the telemetry port.
type serveConfig struct {
	credentialsConfig
	broker        string // rabbitmq or redis
	brokerURL     string // the chosen broker's: RABBITMQ_BROKER_URL or REDIS_URL
	queue         string
	telemetryAddr string
}

// loadServeConfig reports every missing or invalid variable at once.
// BROKER is rabbitmq when unset, and only its URL is required.
// MESSAGES_QUEUE is messages when unset.
func loadServeConfig(getenv func(string) string) (serveConfig, error) {
	creds, credsErr := loadCredentialsConfig(getenv)
	cfg := serveConfig{credentialsConfig: creds, broker: getenv("BROKER"), queue: getenv("MESSAGES_QUEUE"), telemetryAddr: telemetryAddr(getenv)}
	if cfg.broker == "" {
		cfg.broker = "rabbitmq"
	}
	var brokerErr error
	switch cfg.broker {
	case "rabbitmq":
		cfg.brokerURL, brokerErr = required(getenv, "RABBITMQ_BROKER_URL")
	case "redis":
		cfg.brokerURL, brokerErr = required(getenv, "REDIS_URL")
	default:
		brokerErr = fmt.Errorf("BROKER %q must be rabbitmq or redis", cfg.broker)
	}
	if cfg.queue == "" {
		cfg.queue = "messages"
	}
	return cfg, errors.Join(credsErr, brokerErr)
}

// workConfig is what work reads: serve's and the history retention.
type workConfig struct {
	serveConfig
	retentionDays int
}

// loadWorkConfig reports every missing or invalid variable at once.
// HISTORY_RETENTION_DAYS is 30 when unset, and an integer from 1 otherwise.
func loadWorkConfig(getenv func(string) string) (workConfig, error) {
	serve, serveErr := loadServeConfig(getenv)
	cfg := workConfig{serveConfig: serve, retentionDays: 30}
	var retentionErr error
	if v := getenv("HISTORY_RETENTION_DAYS"); v != "" {
		if days, err := strconv.Atoi(v); err != nil || days < 1 {
			retentionErr = fmt.Errorf("HISTORY_RETENTION_DAYS %q must be an integer from 1", v)
		} else {
			cfg.retentionDays = days
		}
	}
	return cfg, errors.Join(serveErr, retentionErr)
}

// telemetryAddr reads TELEMETRY_ADDR, 127.0.0.1:9090 when unset: outside Compose
// the unauthenticated port stays off the network; compose.yml passes :9090.
func telemetryAddr(getenv func(string) string) string {
	if addr := getenv("TELEMETRY_ADDR"); addr != "" {
		return addr
	}
	return "127.0.0.1:9090"
}

// errNotReady fails a /health check while booting or with the consumer off:
// not an outage, so never logged as one (the pause logs its own).
var errNotReady = errors.New("not ready")

// lateCheck is a /health check that fails until set: the telemetry port opens
// before the pool and the broker it checks. Once set, it logs the cause of a
// failure at error, once per passage from ok to failing: the Compose probes
// every 10 s. The line comes when the function returns, which a Ping that
// ignores its context does after the handler's 1 s.
type lateCheck struct {
	name    string
	logger  *slog.Logger
	f       atomic.Pointer[func(context.Context) error]
	failing atomic.Bool
}

func (c *lateCheck) set(f func(context.Context) error) { c.f.Store(&f) }

func (c *lateCheck) check(ctx context.Context) error {
	f := c.f.Load()
	if f == nil {
		return errNotReady
	}
	err := (*f)(ctx)
	if wasFailing := c.failing.Swap(err != nil); err != nil && !wasFailing {
		c.logger.Error("health check failed", "check", c.name, "error", err)
	}
	return err
}

// credentialsKey decodes the variable name, which must be 32 bytes in standard
// base64; its error never echoes the value.
func credentialsKey(getenv func(string) string, name string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(getenv(name))
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("%s must be 32 bytes in base64 (openssl rand -base64 32)", name)
	}
	return key, nil
}

// required reads a variable that must be set.
func required(getenv func(string) string, name string) (string, error) {
	v := getenv(name)
	if v == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	return v, nil
}

// loadLogLevel reads LOG_LEVEL, info when unset.
func loadLogLevel(getenv func(string) string) (slog.Level, error) {
	lvl := getenv("LOG_LEVEL")
	if lvl == "" {
		return slog.LevelInfo, nil
	}
	level, ok := logLevels[lvl]
	if !ok {
		return level, fmt.Errorf("LOG_LEVEL %q must be debug, info, warn or error", lvl)
	}
	return level, nil
}

// serve runs the API on :8080 until ctx ends, then lets in-flight requests finish.
func serve(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, err := loadServeConfig(getenv)
	if code := boot("serve", args, stderr, err); code != 0 {
		return code
	}

	logger := newLogger(stdout, cfg.logLevel, "serve")
	// First up and last down: its checks fail until the pool and the broker are open.
	postgresUp, brokerUp := lateCheck{name: "postgres", logger: logger}, lateCheck{name: "broker", logger: logger}
	telemetrySrv, err := telemetry.Listen(cfg.telemetryAddr, version,
		[]telemetry.Check{{Name: "postgres", Func: postgresUp.check}, {Name: "broker", Func: brokerUp.check}})
	if err != nil {
		logger.Error("api stopped", "error", err)
		return 1
	}
	defer telemetrySrv.Close()
	registry, err := notifiers(getenv)
	if err != nil {
		logger.Error("api stopped", "error", err)
		return 1
	}
	pool, err := postgres.Open(ctx, cfg.databaseURL)
	if err != nil {
		logger.Error("api stopped", "error", err)
		return 1
	}
	defer pool.Close()
	postgresUp.set(pool.Ping)
	channels, err := postgres.NewChannels(pool, cfg.credentialsKey, cfg.credentialsKeyPrevious)
	if err != nil {
		logger.Error("api stopped", "error", err)
		return 1
	}
	templates := postgres.NewTemplates(pool)
	// Without the broker at boot the api does not start; later, a dropped connection reopens on the next publish.
	broker, err := dialPublisher(ctx, cfg)
	if err != nil {
		logger.Error("api stopped", "error", err)
		return 1
	}
	defer broker.Close()
	logger.Info("topology declared", "queue", cfg.queue)
	brokerUp.set(broker.Ping)
	// Timeouts bound a slow or idle client: the body is at most 1 MiB, so 30 s to read it is ample.
	srv := &http.Server{
		Addr: ":8080",
		Handler: httpapi.New(logger, httpapi.Services{
			Keys:            postgres.NewKeys(pool),
			Projects:        application.NewProjects(postgres.NewProjects(pool)),
			ProjectKeys:     application.NewProjectKeys(postgres.NewKeys(pool), postgres.NewProjects(pool)),
			AuditLog:        postgres.NewAuditLog(pool),
			Channels:        application.NewChannels(channels, templates, registry),
			Templates:       application.NewTemplates(templates, channels, registry),
			Recipients:      application.NewRecipients(postgres.NewRecipients(pool)),
			Groups:          application.NewGroups(postgres.NewGroups(pool)),
			Flows:           application.NewFlows(postgres.NewFlows(pool)),
			Notifiers:       registry,
			Publisher:       broker,
			IdempotencyKeys: postgres.NewIdempotencyKeys(pool),
			HistoryReader:   postgres.NewHistory(pool),
		}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	logger.Info("api started", "addr", srv.Addr, "telemetry_addr", cfg.telemetryAddr)

	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	select {
	case err := <-failed:
		logger.Error("api stopped", "error", err)
		return 1
	case <-ctx.Done():
	}

	// Under the 10 s Compose waits before SIGKILL.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("api stopped", "error", err)
		return 1
	}
	logger.Info("api stopped")
	return 0
}

// publisher is what serve needs of the chosen broker: the Publisher, its
// /health check and its Close.
type publisher interface {
	ports.Publisher
	Ping(context.Context) error
	Close() error
}

// dialPublisher opens the broker cfg chose and declares its topology.
func dialPublisher(ctx context.Context, cfg serveConfig) (publisher, error) {
	switch cfg.broker {
	case "redis":
		return redis.Dial(ctx, cfg.brokerURL, cfg.queue, domain.RetryMinDelay, domain.RetryMaxDelay, redis.ClaimMinIdle, redis.HeartbeatInterval)
	default:
		return rabbitmq.Dial(cfg.brokerURL, cfg.queue, domain.RetryMinDelay, domain.RetryMaxDelay, rabbitmq.DeliveryLimit)
	}
}

// consumer is what work needs of the chosen broker: the Consumer, the
// Publisher of the flow_batch lots, its /health check and its Close.
type consumer interface {
	ports.Consumer
	ports.Publisher
	Consuming() bool
	Close() error
}

// dialConsumer opens the broker cfg chose and declares its topology. On Redis
// it also starts the mover of the delayed messages, until ctx ends.
func dialConsumer(ctx context.Context, cfg workConfig) (consumer, error) {
	switch cfg.broker {
	case "redis":
		b, err := redis.Dial(ctx, cfg.brokerURL, cfg.queue, domain.RetryMinDelay, domain.RetryMaxDelay, redis.ClaimMinIdle, redis.HeartbeatInterval)
		if err != nil {
			return nil, err
		}
		go b.MoveDelayed(ctx)
		return b, nil
	default:
		return rabbitmq.Dial(cfg.brokerURL, cfg.queue, domain.RetryMinDelay, domain.RetryMaxDelay, rabbitmq.DeliveryLimit)
	}
}

func work(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, err := loadWorkConfig(getenv)
	if code := boot("work", args, stderr, err); code != 0 {
		return code
	}

	logger := newLogger(stdout, cfg.logLevel, "work")
	// First up and last down, so the partition job answers 503, not refused. The
	// consumer is active only inside Consume with both queues consuming: off at
	// boot, in a pause and after SIGTERM.
	postgresUp := lateCheck{name: "postgres", logger: logger}
	var consuming atomic.Pointer[consumer]
	telemetrySrv, err := telemetry.Listen(cfg.telemetryAddr, version, []telemetry.Check{
		{Name: "postgres", Func: postgresUp.check},
		{Name: "consumer", Func: func(context.Context) error {
			if b := consuming.Load(); b == nil || !(*b).Consuming() || ctx.Err() != nil {
				return errNotReady
			}
			return nil
		}},
	})
	if err != nil {
		logger.Error("worker stopped", "error", err)
		return 1
	}
	defer telemetrySrv.Close()
	registry, err := notifiers(getenv)
	if err != nil {
		logger.Error("worker stopped", "error", err)
		return 1
	}
	pool, err := postgres.Open(ctx, cfg.databaseURL)
	if err != nil {
		logger.Error("worker stopped", "error", err)
		return 1
	}
	defer pool.Close()
	postgresUp.set(pool.Ping)
	channels, err := postgres.NewChannels(pool, cfg.credentialsKey, cfg.credentialsKeyPrevious)
	if err != nil {
		logger.Error("worker stopped", "error", err)
		return 1
	}
	partitionJob := func(now time.Time, wait bool) error {
		created, dropped, deleted, err := postgres.RunPartitionJob(ctx, pool, cfg.retentionDays, now, wait)
		return reportPartitions(logger, created, dropped, deleted, err, wait)
	}
	// Before consuming: without the window's partitions every insert would fail.
	if err := partitionJob(time.Now(), true); err != nil {
		logger.Error("worker stopped", "error", err)
		return 1
	}
	go func() {
		tick := time.NewTicker(time.Hour)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				if err := partitionJob(now, false); err != nil && ctx.Err() == nil {
					logger.Error("partition job failed", "error", err) // the next tick tries again
				}
			}
		}
	}()
	broker, err := dialConsumer(ctx, cfg)
	if err != nil {
		logger.Error("worker stopped", "error", err)
		return 1
	}
	defer broker.Close()
	consuming.Store(&broker)
	logger.Info("topology declared", "queue", cfg.queue)
	logger.Info("worker started", "queue", cfg.queue, "telemetry_addr", cfg.telemetryAddr)

	history, projects, recipients := postgres.NewHistory(pool), postgres.NewProjects(pool), postgres.NewRecipients(pool)
	flows, channelCache := postgres.NewFlows(pool), application.NewChannelCache(channels, logger)
	admission := application.NewAdmission(history, projects, cfg.retentionDays)
	handler := application.Handler(
		application.NewDirectMessages(admission, recipients, channelCache, registry, logger),
		application.NewEvents(admission, recipients, flows, postgres.NewGroups(pool), broker, logger),
		application.NewFlowBatches(admission, recipients, flows, postgres.NewTemplates(pool), channelCache,
			application.NewTemplateCache(registry), registry, logger),
		application.NewDeliveryReports(history, logger))
	consume := func(ctx context.Context) error { return broker.Consume(ctx, handler) }
	if err := consumeWithPauses(ctx, logger, 5*time.Second, consume, pool.Ping); err != nil {
		logger.Error("worker stopped", "error", err) // the broker connection dropped: the restart reconnects
		return 1
	}
	logger.Info("worker stopped")
	return 0
}

// consumeWithPauses consumes until ctx ends or consume fails. On a pause by a
// Postgres failure it logs an error, pings Postgres every interval, each ping
// bounded by it, and once one answers logs an info and consumes again. ctx
// ending while paused returns nil at once.
func consumeWithPauses(ctx context.Context, logger *slog.Logger, every time.Duration,
	consume func(context.Context) error, ping func(context.Context) error) error {
	for {
		err := consume(ctx)
		if !errors.Is(err, ports.ErrConsumerPaused) {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		logger.Error("consumer paused", "error", err)
		for answered := false; !answered; {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(every):
			}
			probe, cancel := context.WithTimeout(ctx, every)
			answered = ping(probe) == nil
			cancel()
		}
		logger.Info("consumer resumed")
	}
}

// reportPartitions logs the partition job that created, dropped or deleted something,
// and a give-up on the lock_timeout as a warning: the next run tries again. At
// boot a creation that gave up is the caller's, like any other failure: without
// the window's partitions every insert would fail.
func reportPartitions(logger *slog.Logger, created, dropped, deleted int, err error, boot bool) error {
	gaveUp := errors.Is(err, postgres.ErrDropGaveUp) || !boot && errors.Is(err, postgres.ErrCreateGaveUp)
	if (err == nil || gaveUp) && created+dropped+deleted > 0 {
		logger.Info("partitions maintained", "created", created, "dropped", dropped, "idempotency_keys_deleted", deleted)
	}
	if gaveUp {
		logger.Warn("partition job gave up", "error", err)
		return nil
	}
	return err
}

// notifiers is the Provider registry, keyed by Provider name, that serve and work use.
// The fake exists only with FAKE_PROVIDER_ENABLED=true, exactly. A Provider
// checkProviders refuses is an error, and the process does not start.
func notifiers(getenv func(string) string) (map[string]ports.Notifier, error) {
	registry := map[string]ports.Notifier{"resend": resend.NewNotifier(), "discord": discord.NewNotifier()}
	if getenv("FAKE_PROVIDER_ENABLED") == "true" {
		registry["fake"] = fake.NewNotifier()
	}
	return registry, checkProviders(registry)
}

// checkProviders refuses a registry with a Provider that declares MaxAttempts
// out of 0 to domain.MaxAttempts: the process does not start.
func checkProviders(registry map[string]ports.Notifier) error {
	for _, name := range slices.Sorted(maps.Keys(registry)) {
		if n := registry[name].Fields().MaxAttempts; n < 0 || n > domain.MaxAttempts {
			return fmt.Errorf("provider %s declares MaxAttempts %d, out of 0 to %d", name, n, domain.MaxAttempts)
		}
	}
	return nil
}

// healthcheck is the Compose healthcheck of api and worker: 0 when the /health
// of the telemetry port on 127.0.0.1 answers 200 within 3 s, 1 otherwise. It
// reads only TELEMETRY_ADDR and prints nothing.
func healthcheck(ctx context.Context, getenv func(string) string) int {
	_, port, err := net.SplitHostPort(telemetryAddr(getenv))
	if err != nil {
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort("127.0.0.1", port)+"/health", nil)
	if err != nil {
		return 1
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

// rotateCredentials re-encrypts, with CREDENTIALS_KEY, every Channel credential
// it or CREDENTIALS_KEY_PREVIOUS opens. Outside the audit_log, like instance-key.
func rotateCredentials(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, err := loadCredentialsConfig(getenv)
	if code := boot("rotate-credentials", args, stderr, err); code != 0 {
		return code
	}

	logger := newLogger(stdout, cfg.logLevel, "rotate-credentials")
	pool, err := postgres.Open(ctx, cfg.databaseURL)
	if err != nil {
		logger.Error("rotate-credentials failed", "error", err)
		return 1
	}
	defer pool.Close()
	channels, err := postgres.NewChannels(pool, cfg.credentialsKey, cfg.credentialsKeyPrevious)
	if err != nil {
		logger.Error("rotate-credentials failed", "error", err)
		return 1
	}
	rotated, unreadable, err := channels.RotateCredentials(ctx)
	return reportRotation(logger, rotated, unreadable, err)
}

// reportRotation logs each Channel no key opens and the counts, never a
// credential or a key; 1 when one was unreadable or the rotation failed.
func reportRotation(logger *slog.Logger, rotated int, unreadable []postgres.ChannelRef, err error) int {
	for _, ch := range unreadable {
		logger.Error("credentials unreadable", "project", ch.Project, "channel", ch.Name)
	}
	if err != nil {
		logger.Error("rotate-credentials failed", "rotated", rotated, "error", err)
		return 1
	}
	logger.Info("rotate-credentials finished", "rotated", rotated, "unreadable", len(unreadable))
	if len(unreadable) > 0 {
		return 1
	}
	return 0
}

// migrate applies the pending migrations and exits; no other subcommand migrates.
func migrate(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, err := loadDatabaseConfig(getenv)
	if code := boot("migrate", args, stderr, err); code != 0 {
		return code
	}

	logger := newLogger(stdout, cfg.logLevel, "migrate")
	logger.Info("migrate started")

	if err := postgres.Migrate(ctx, cfg.databaseURL); err != nil {
		logger.Error("migrate failed", "error", err)
		return 1
	}
	logger.Info("migrate finished")
	return 0
}

// instanceKey is the operator's bootstrap and emergency access. It reads only
// DATABASE_URL, logs nothing, and prints a created key on stdout alone.
func instanceKey(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if !(len(args) == 1 && (args[0] == "create" || args[0] == "list") || len(args) == 2 && args[0] == "revoke") {
		fmt.Fprintln(stderr, "usage: dispatcher instance-key create|list|revoke <id>")
		return 2
	}
	databaseURL, err := required(getenv, "DATABASE_URL")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	pool, err := postgres.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer pool.Close()
	return instanceKeyWith(ctx, args, application.NewInstanceKeys(postgres.NewKeys(pool)), stdout, stderr)
}

// instanceKeyWith runs a well-formed instance-key command.
func instanceKeyWith(ctx context.Context, args []string, keys *application.InstanceKeys, stdout, stderr io.Writer) int {
	var err error
	switch args[0] {
	case "create":
		var key string
		if key, err = keys.Create(ctx); err == nil {
			fmt.Fprintln(stdout, key)
			fmt.Fprintln(stderr, "Instance key created: store it now, it will not be shown again.")
		}
	case "list":
		var listed []domain.Key
		if listed, err = keys.List(ctx); err == nil {
			for _, k := range listed {
				revoked := ""
				if k.RevokedAt != nil {
					revoked = k.RevokedAt.UTC().Format(time.RFC3339)
				}
				fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n", k.ID, k.Prefix, k.CreatedAt.UTC().Format(time.RFC3339), revoked)
			}
		}
	case "revoke":
		if err = keys.Revoke(ctx, args[1]); errors.Is(err, ports.ErrNotFound) {
			err = fmt.Errorf("no Instance key with id %q", args[1])
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "instance-key "+args[0]+":", err)
		return 1
	}
	return 0
}
