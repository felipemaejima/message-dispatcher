// Package postgres is the Postgres adapter: today only the migrations.
package postgres

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"io/fs"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	"github.com/pressly/goose/v3/lock"
)

// all: keeps go:embed compiling while migrations/ holds only .gitkeep.
//
//go:embed all:migrations
var migrationsFS embed.FS

// Migrate applies the pending migrations, holding a session lock so two migrate
// runs against the same database take turns.
func Migrate(ctx context.Context, databaseURL string) error {
	migrations, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		return err
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return err
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations, goose.WithSessionLocker(locker))
	if errors.Is(err, goose.ErrNoMigrations) {
		return ensureVersionTable(ctx, db, locker)
	}
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	return err
}

// ensureVersionTable does what the goose provider does before the first migration,
// which it refuses to do when there is none.
// ponytail: dead once tenancy adds 001_; delete it then.
func ensureVersionTable(ctx context.Context, db *sql.DB, locker lock.SessionLocker) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := locker.SessionLock(ctx, conn); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, locker.SessionUnlock(context.WithoutCancel(ctx), conn)) }()

	store, err := database.NewStore(goose.DialectPostgres, goose.DefaultTablename)
	if err != nil {
		return err
	}
	extender, ok := store.(database.StoreExtender)
	if !ok {
		return errors.New("goose postgres store cannot check the version table")
	}
	exists, err := extender.TableExists(ctx, conn)
	if err != nil || exists {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := store.CreateVersionTable(ctx, tx); err != nil {
		return err
	}
	if err := store.Insert(ctx, tx, database.InsertRequest{Version: 0}); err != nil {
		return err
	}
	return tx.Commit()
}
