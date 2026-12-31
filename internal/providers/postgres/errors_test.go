package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/puddle/v2"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

func TestWorkerPausesOnlyForAPostgresFailureThatMayPassAndDeadLettersTheRest(t *testing.T) {
	transient := map[string]error{
		"08006 connection failure":        &pgconn.PgError{Code: "08006"},
		"08001 cannot connect":            &pgconn.PgError{Code: "08001"},
		"53100 disk full":                 &pgconn.PgError{Code: "53100"},
		"53200 out of memory":             &pgconn.PgError{Code: "53200"},
		"53300 too many connections":      &pgconn.PgError{Code: "53300"},
		"40001 serialization failure":     &pgconn.PgError{Code: "40001"},
		"40P01 deadlock":                  &pgconn.PgError{Code: "40P01"},
		"57P01 admin shutdown":            &pgconn.PgError{Code: "57P01"},
		"57P02 crash shutdown":            &pgconn.PgError{Code: "57P02"},
		"57P03 cannot connect now":        &pgconn.PgError{Code: "57P03"},
		"connect error, password refused": &pgconn.ConnectError{Config: &pgconn.Config{}},
		"network":                         &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
		"server gone mid-query":           fmt.Errorf("receive message: %w", io.ErrUnexpectedEOF),
		"server gone before the reply":    fmt.Errorf("read: %w", io.EOF),
		"conn closed by the driver":       fmt.Errorf("query: %w", pgconn.ErrConnClosed),
		"deadline waiting for a conn":     context.DeadlineExceeded,
		"closed pool":                     puddle.ErrClosedPool,
		"recipient deleted during a save": errDeletedDuringSave,
		"08006 wrapped by a transaction":  fmt.Errorf("commit: %w", &pgconn.PgError{Code: "08006"}),
	}
	for name, err := range transient {
		got := err
		classify(&got)
		if !errors.Is(got, ports.ErrPostgresTransient) || !errors.Is(got, err) {
			t.Errorf("%s: %v, want transient, still the error it was", name, got)
		}
	}

	data := map[string]error{
		"23505 unique violation":     &pgconn.PgError{Code: "23505"},
		"57014 query canceled":       &pgconn.PgError{Code: "57014"},
		"23514 no partition":         &pgconn.PgError{Code: "23514"},
		"42P01 undefined table":      &pgconn.PgError{Code: "42P01"},
		"not found, for the core":    ports.ErrNotFound,
		"an unreadable stored value": errors.New("json: cannot unmarshal"),
	}
	for name, err := range data {
		got := err
		classify(&got)
		if got != err {
			t.Errorf("%s: %v, want it back as it was", name, got)
		}
	}

	var none error
	if classify(&none); none != nil {
		t.Errorf("nil: %v, want nil", none)
	}
}

// A closed pool fails every call without touching the network, as an outage
// would: each method the worker calls must hand it back marked transient.
func TestWorkerPausesWhenPostgresIsDownWhicheverMethodItCalls(t *testing.T) {
	config, err := pgxpool.ParseConfig("postgres://app@127.0.0.1:1/app")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config) // lazy: MinConns 0 connects nothing
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	channels, err := NewChannels(pool, newKey(), nil)
	if err != nil {
		t.Fatal(err)
	}
	history, recipients, flows := NewHistory(pool), NewRecipients(pool), NewFlows(pool)
	ctx := context.Background()
	project := "acme"
	calls := map[string]func() error{
		"Deliveries": func() error { _, err := history.Deliveries(ctx, project, time.Now(), nil); return err },
		"Record":     func() error { return history.Record(ctx, domain.HistoryBatch{}) },
		"Reject":     func() error { return history.Reject(ctx, domain.RejectedPublication{Project: project}) },
		"RecordReport": func() error {
			_, err := history.RecordReport(ctx, domain.ReportRecord{Project: project, Type: domain.ReportDelivered})
			return err
		},
		"Project": func() error { _, err := NewProjects(pool).Project(ctx, project); return err },
		"SaveRecipients": func() error {
			return recipients.SaveRecipients(ctx, project, map[string]domain.RecipientPatch{"u1": {}}, time.Now())
		},
		"RegisteredRecipients": func() error { _, err := recipients.RegisteredRecipients(ctx, project, []string{"u1"}); return err },
		"ChannelsByName":       func() error { _, err := channels.ChannelsByName(ctx, project, []string{"email"}); return err },
		"EventFlows":           func() error { _, err := flows.EventFlows(ctx, project, "order.paid"); return err },
		"FlowExists":           func() error { _, err := flows.FlowExists(ctx, project, 1); return err },
		"TemplateVersion":      func() error { _, err := NewTemplates(pool).TemplateVersion(ctx, project, "welcome", 1); return err },
		"Audience": func() error {
			return NewGroups(pool).Audience(ctx, project, []string{"staff"}, nil, 1000, func([]string) error { return nil })
		},
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, ports.ErrPostgresTransient) {
			t.Errorf("%s: %v, want it marked transient", name, err)
		}
	}
}
