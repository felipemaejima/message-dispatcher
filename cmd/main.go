package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/consumers/rabbitmq"
	httpapi "github.com/felipemaejima/message-dispatcher/internal/providers/http"
	"github.com/felipemaejima/message-dispatcher/internal/providers/notifiers/resend"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres"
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
		}
	}
	fmt.Fprintf(stderr, "dispatcher %s\nusage: dispatcher work|migrate|serve\n", version)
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

func newLogger(stdout io.Writer, level slog.Level) *slog.Logger {
	return slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: level}))
}

var logLevels = map[string]slog.Level{
	"debug": slog.LevelDebug,
	"info":  slog.LevelInfo,
	"warn":  slog.LevelWarn,
	"error": slog.LevelError,
}

type workConfig struct {
	brokerURL    string
	queue        string
	logLevel     slog.Level
	resendAPIKey string
	emailFrom    string
}

// loadWorkConfig reports every missing or invalid variable at once.
// RESEND_API_KEY and EMAIL_FROM are optional: without them Resend refuses the send.
func loadWorkConfig(getenv func(string) string) (workConfig, error) {
	brokerURL, missing := required(getenv, "RABBITMQ_BROKER_URL")
	level, err := loadLogLevel(getenv)
	cfg := workConfig{
		brokerURL:    brokerURL,
		queue:        getenv("MESSAGES_QUEUE"),
		logLevel:     level,
		resendAPIKey: getenv("RESEND_API_KEY"),
		emailFrom:    getenv("EMAIL_FROM"),
	}
	if cfg.queue == "" {
		cfg.queue = "messages"
	}
	return cfg, errors.Join(missing, err)
}

type migrateConfig struct {
	databaseURL string
	logLevel    slog.Level
}

// loadMigrateConfig reports every missing or invalid variable at once.
func loadMigrateConfig(getenv func(string) string) (migrateConfig, error) {
	databaseURL, missing := required(getenv, "DATABASE_URL")
	level, err := loadLogLevel(getenv)
	return migrateConfig{databaseURL: databaseURL, logLevel: level}, errors.Join(missing, err)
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
	level, err := loadLogLevel(getenv)
	if code := boot("serve", args, stderr, err); code != 0 {
		return code
	}

	logger := newLogger(stdout, level)
	// Timeouts bound a slow or idle client: the body is at most 1 MiB, so 30 s to read it is ample.
	srv := &http.Server{
		Addr:              ":8080",
		Handler:           httpapi.New(logger),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	logger.Info("api started", "version", version, "addr", srv.Addr)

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

func work(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, err := loadWorkConfig(getenv)
	if code := boot("work", args, stderr, err); code != 0 {
		return code
	}

	logger := newLogger(stdout, cfg.logLevel)
	logger.Info("worker started", "version", version, "queue", cfg.queue)

	consumer := rabbitmq.NewConsumer(cfg.brokerURL, cfg.queue)
	dispatcher := application.NewDispatcher(map[string]ports.Notifier{
		"resend": resend.NewNotifier(cfg.resendAPIKey, cfg.emailFrom),
	})

	if err := consumer.Consume(ctx, handleV1(logger, dispatcher)); err != nil {
		logger.Error("worker stopped", "error", err)
		return 1
	}
	logger.Info("worker stopped")
	return 0
}

// migrate applies the pending migrations and exits; no other subcommand migrates.
func migrate(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, err := loadMigrateConfig(getenv)
	if code := boot("migrate", args, stderr, err); code != 0 {
		return code
	}

	logger := newLogger(stdout, cfg.logLevel)
	logger.Info("migrate started", "version", version)

	if err := postgres.Migrate(ctx, cfg.databaseURL); err != nil {
		logger.Error("migrate failed", "error", err)
		return 1
	}
	logger.Info("migrate finished")
	return 0
}

// handleV1 delivers a v1 payload and logs each step without the message content,
// which carries recipient addresses.
func handleV1(logger *slog.Logger, dispatcher *application.Dispatcher) func([]byte) error {
	return func(body []byte) error {
		var notification domain.Notification
		if err := json.Unmarshal(body, &notification); err != nil {
			logger.Warn("message refused", "error", err)
			return err
		}
		logger.Info("message received", "channel", notification.Channel)
		if err := dispatcher.Dispatch(notification); err != nil {
			logger.Warn("message refused", "channel", notification.Channel, "error", err)
			return err
		}
		logger.Info("message delivered", "channel", notification.Channel)
		return nil
	}
}
