package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/jackc/pgx/v5/pgxpool"
)

// migratedPool opens a pool on a fresh, migrated database.
func migratedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := freshDatabase(t)
	if err := Migrate(context.Background(), databaseURL); err != nil {
		t.Fatalf("erro no migrate: %v", err)
	}
	pool, err := Open(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("erro abrindo o pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestOperatorRevokingAnInstanceKeyTwiceSeesItListedWithTheFirstRevocation(t *testing.T) {
	pool := migratedPool(t)
	keys := NewKeys(pool)
	ctx := context.Background()
	for _, prefix := range []string{"mdi_aaaaaaaa", "mdi_bbbbbbbb"} {
		if err := keys.CreateInstanceKey(ctx, prefix, []byte(prefix)); err != nil {
			t.Fatalf("erro criando %s: %v", prefix, err)
		}
	}

	listed, err := keys.ListInstanceKeys(ctx)
	if err != nil {
		t.Fatalf("erro listando: %v", err)
	}
	if len(listed) != 2 || listed[0].Prefix != "mdi_aaaaaaaa" || listed[1].Prefix != "mdi_bbbbbbbb" {
		t.Fatalf("listou %+v, quer as duas chaves na ordem de criação", listed)
	}
	if listed[0].ID == "" || listed[0].CreatedAt.IsZero() || listed[0].RevokedAt != nil {
		t.Errorf("chave nova %+v, quer id, created_at e ativa", listed[0])
	}

	if err := keys.RevokeInstanceKey(ctx, listed[0].ID); err != nil {
		t.Fatalf("erro revogando: %v", err)
	}
	first := revokedAt(t, keys, listed[0].ID)
	time.Sleep(10 * time.Millisecond)
	if err := keys.RevokeInstanceKey(ctx, listed[0].ID); err != nil {
		t.Fatalf("erro revogando de novo: %v", err)
	}
	if again := revokedAt(t, keys, listed[0].ID); !again.Equal(first) {
		t.Errorf("revoked_at mudou de %v para %v", first, again)
	}
	if other := revokedAt(t, keys, listed[1].ID); !other.IsZero() {
		t.Errorf("a outra chave foi revogada em %v", other)
	}
}

// revokedAt is the key's revoked_at as listed, zero while active.
func revokedAt(t *testing.T, keys *Keys, id string) time.Time {
	t.Helper()
	listed, err := keys.ListInstanceKeys(context.Background())
	if err != nil {
		t.Fatalf("erro listando: %v", err)
	}
	for _, k := range listed {
		if k.ID == id {
			if k.RevokedAt == nil {
				return time.Time{}
			}
			return *k.RevokedAt
		}
	}
	t.Fatalf("chave %s não listada", id)
	return time.Time{}
}

func TestOperatorReachesNoProjectKeyThroughTheInstanceKeyCalls(t *testing.T) {
	pool := migratedPool(t)
	keys := NewKeys(pool)
	ctx := context.Background()
	var projectKeyID string
	err := pool.QueryRow(ctx, `WITH p AS (INSERT INTO projects (slug) VALUES ('acme') RETURNING slug)
		INSERT INTO keys (project, scope, prefix, hash) SELECT slug, 'admin', 'mdk_cccccccc', 'h' FROM p RETURNING id::text`).Scan(&projectKeyID)
	if err != nil {
		t.Fatalf("erro criando a Project key: %v", err)
	}

	listed, err := keys.ListInstanceKeys(ctx)
	if err != nil || len(listed) != 0 {
		t.Errorf("listou %+v (erro %v), quer nenhuma Instance key", listed, err)
	}
	for _, id := range []string{projectKeyID, "00000000-0000-0000-0000-000000000000", "not-a-uuid"} {
		if err := keys.RevokeInstanceKey(ctx, id); !errors.Is(err, ports.ErrNotFound) {
			t.Errorf("revogar %q: erro %v, quer ErrNotFound", id, err)
		}
	}
}

func TestDatabaseRefusesKeysAndProjectsOutsideTheSpec(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO projects (slug) VALUES ('acme');
		INSERT INTO keys (prefix, hash) VALUES ('mdi_dddddddd', 'dup')`); err != nil {
		t.Fatalf("erro no dado de base: %v", err)
	}
	for name, stmt := range map[string]string{
		"slug fora da regra":        `INSERT INTO projects (slug) VALUES ('Acme')`,
		"project sem scope":         `INSERT INTO keys (project, prefix, hash) VALUES ('acme', 'p', 'a')`,
		"scope sem project":         `INSERT INTO keys (scope, prefix, hash) VALUES ('admin', 'p', 'b')`,
		"scope desconhecido":        `INSERT INTO keys (project, scope, prefix, hash) VALUES ('acme', 'root', 'p', 'c')`,
		"hash repetido":             `INSERT INTO keys (prefix, hash) VALUES ('p', 'dup')`,
		"auditoria sem project":     `INSERT INTO audit_log (actor_type, actor_id, action, resource_type, resource_id) VALUES ('instance_key', gen_random_uuid(), 'create', 'project', 'acme')`,
		"ator de tipo desconhecido": `INSERT INTO audit_log (project, actor_type, actor_id, action, resource_type, resource_id) VALUES ('acme', 'cli', gen_random_uuid(), 'create', 'project', 'acme')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err == nil {
			t.Errorf("%s: aceito, quer recusa", name)
		}
	}
}

func TestAPIFindsAPresentedKeyByItsHashWithItsProjectScopeAndRevocation(t *testing.T) {
	pool := migratedPool(t)
	keys := NewKeys(pool)
	ctx := context.Background()
	if err := keys.CreateInstanceKey(ctx, "mdi_eeeeeeee", []byte("instance")); err != nil {
		t.Fatalf("erro criando a Instance key: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO projects (slug) VALUES ('acme');
		INSERT INTO keys (project, scope, prefix, hash, revoked_at) VALUES ('acme', 'manage', 'mdk_ffffffff', 'project', now())`); err != nil {
		t.Fatalf("erro criando a Project key: %v", err)
	}

	instance, err := keys.KeyByHash(ctx, []byte("instance"))
	if err != nil || instance.ID == "" || instance.Project != "" || instance.Scope != "" || instance.Prefix != "mdi_eeeeeeee" || instance.RevokedAt != nil {
		t.Errorf("Instance key %+v (erro %v), quer id, sem project nem scope, ativa", instance, err)
	}
	project, err := keys.KeyByHash(ctx, []byte("project"))
	if err != nil || project.Project != "acme" || project.Scope != domain.ScopeManage || project.RevokedAt == nil {
		t.Errorf("Project key %+v (erro %v), quer acme, manage e revogada", project, err)
	}
	if _, err := keys.KeyByHash(ctx, []byte("unknown")); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("hash desconhecido: erro %v, quer ErrNotFound", err)
	}
}
