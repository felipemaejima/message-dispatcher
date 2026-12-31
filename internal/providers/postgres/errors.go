package postgres

import (
	"context"
	"errors"
	"io"
	"net"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/puddle/v2"

	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// classify marks *err with ports.ErrPostgresTransient when Postgres may answer
// the same call later: the connection, the network, the pool, a deadline, its
// resources, a shutdown, a deadlock or serialization conflict, a Recipient
// deleted during a save. Any other error stays as it was. Deferred by every
// method the worker calls: one left out turns an outage into dead-letters.
func classify(err *error) {
	if *err != nil && transient(*err) {
		*err = transientError{*err}
	}
}

func transient(err error) bool {
	var connect *pgconn.ConnectError
	if errors.As(err, &connect) { // before the PgError: a refused password stays a pause
		return true
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code[:min(2, len(pg.Code))] {
		case "08", "53", "40":
			return true
		}
		return pg.Code == "57P01" || pg.Code == "57P02" || pg.Code == "57P03"
	}
	var network net.Error
	return errors.As(err, &network) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, pgconn.ErrConnClosed) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, puddle.ErrClosedPool) || errors.Is(err, errDeletedDuringSave)
}

// transientError is an error classify marked: its message is the error's, so
// the log reads as before, and no pgx type crosses the port but behind Unwrap.
type transientError struct{ error }

func (transientError) Is(target error) bool { return target == ports.ErrPostgresTransient }
func (e transientError) Unwrap() error      { return e.error }
