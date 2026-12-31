package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"
)

// freshDatabase creates an empty database on DATABASE_URL's server and returns its URL.
func freshDatabase(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("integracao: exige Postgres no ar")
	}
	serverURL := os.Getenv("DATABASE_URL")
	if serverURL == "" {
		t.Skip("integracao: sem DATABASE_URL no ambiente")
	}
	admin, err := sql.Open("pgx", serverURL)
	if err != nil {
		t.Fatalf("erro abrindo: %v", err)
	}
	t.Cleanup(func() { admin.Close() })
	name := fmt.Sprintf("migrate_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatalf("erro criando banco: %v", err)
	}
	t.Cleanup(func() { admin.Exec("DROP DATABASE " + name + " WITH (FORCE)") })
	u, err := url.Parse(serverURL)
	if err != nil {
		t.Fatalf("erro na URL: %v", err)
	}
	u.Path = "/" + name
	return u.String()
}

func TestOperatorsMigratingAnEmptyDatabaseAtOnceGetEveryTableAtTheLastVersion(t *testing.T) {
	databaseURL := freshDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	// Two operators run migrate at once, then one runs it again.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() { errs[i] = Migrate(ctx, databaseURL) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("erro no migrate %d: %v", i, err)
		}
	}
	if err := Migrate(ctx, databaseURL); err != nil {
		t.Errorf("erro no migrate seguinte: %v", err)
	}

	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatalf("erro abrindo: %v", err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow("SELECT max(version_id) FROM goose_db_version").Scan(&version); err != nil {
		t.Fatalf("erro lendo a tabela de versão: %v", err)
	}
	if version != 10 {
		t.Errorf("versão %d, quer 10", version)
	}
	for _, table := range []string{"projects", "keys", "audit_log", "channels", "publications", "deliveries", "attempts", "rejected_publications", "idempotency_keys", "recipients", "groups", "group_members", "templates", "template_versions", "flows", "flow_groups", "flow_runs"} {
		if _, err := db.Exec("SELECT FROM " + table); err != nil {
			t.Errorf("tabela %s: %v", table, err)
		}
	}
}
