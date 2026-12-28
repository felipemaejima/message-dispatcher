package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/providers/consumers/rabbitmq"
	"github.com/felipemaejima/message-dispatcher/internal/providers/notifiers/resend"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "work":
			return work(args[1:], getenv, stdout, stderr)
		case "migrate":
			return migrate(args[1:], getenv, stdout, stderr)
		}
	}
	fmt.Fprintf(stderr, "dispatcher %s\nusage: dispatcher work|migrate\n", version)
	return 2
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
	var errs []error
	cfg := workConfig{
		brokerURL:    getenv("RABBITMQ_BROKER_URL"),
		queue:        getenv("MESSAGES_QUEUE"),
		resendAPIKey: getenv("RESEND_API_KEY"),
		emailFrom:    getenv("EMAIL_FROM"),
	}
	if cfg.brokerURL == "" {
		errs = append(errs, errors.New("RABBITMQ_BROKER_URL is required"))
	}
	if cfg.queue == "" {
		cfg.queue = "messages"
	}
	level, err := loadLogLevel(getenv)
	cfg.logLevel = level
	return cfg, errors.Join(append(errs, err)...)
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

func work(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("work", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg, err := loadWorkConfig(getenv)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	logger := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: cfg.logLevel}))
	logger.Info("worker started", "version", version, "queue", cfg.queue)

	consumer := rabbitmq.NewConsumer(cfg.brokerURL, cfg.queue)
	dispatcher := application.NewDispatcher(map[string]ports.Notifier{
		"resend": resend.NewNotifier(cfg.resendAPIKey, cfg.emailFrom),
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	context.AfterFunc(ctx, stop) // a second signal kills the process

	if err := consumer.Consume(ctx, handleV1(logger, dispatcher)); err != nil {
		logger.Error("worker stopped", "error", err)
		return 1
	}
	logger.Info("worker stopped")
	return 0
}

// migrate applies the pending migrations and exits; no other subcommand migrates.
func migrate(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	var errs []error
	databaseURL := getenv("DATABASE_URL")
	if databaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}
	level, err := loadLogLevel(getenv)
	if err := errors.Join(append(errs, err)...); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	logger := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: level}))
	logger.Info("migrate started", "version", version)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	context.AfterFunc(ctx, stop) // a second signal kills the process

	if err := postgres.Migrate(ctx, databaseURL); err != nil {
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
