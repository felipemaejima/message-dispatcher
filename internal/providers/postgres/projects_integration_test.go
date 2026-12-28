package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestOperatorListsTheProjectsInByteOrderFromAnySlug(t *testing.T) {
	pool := migratedPool(t)
	projects := NewProjects(pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO projects (slug) VALUES ('ab'), ('a0'), ('b'), ('a-b')`); err != nil {
		t.Fatalf("erro criando os Projects: %v", err)
	}

	slugs := func(after string, limit int) []string {
		t.Helper()
		listed, err := projects.ListProjects(ctx, after, limit)
		if err != nil {
			t.Fatalf("erro listando depois de %q: %v", after, err)
		}
		out := make([]string, len(listed))
		for i, p := range listed {
			out[i] = p.Slug
			if p.CreatedAt.IsZero() {
				t.Errorf("%s sem created_at", p.Slug)
			}
		}
		return out
	}

	if got, want := slugs("", 10), []string{"a-b", "a0", "ab", "b"}; !slices.Equal(got, want) {
		t.Errorf("listou %v, quer %v", got, want)
	}
	if got, want := slugs("a-b", 2), []string{"a0", "ab"}; !slices.Equal(got, want) {
		t.Errorf("depois de a-b, listou %v, quer %v", got, want)
	}
}

// creation is the Project slug and the audit entry the application would make for it.
func creation(slug string) (domain.Project, domain.AuditEntry) {
	p := domain.Project{Slug: slug, CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)}
	return p, domain.AuditEntry{Project: slug, Actor: domain.Actor{Type: "instance_key", ID: "00000000-0000-0000-0000-000000000001"},
		Action: "create", ResourceType: "project", ResourceID: slug, After: p, OccurredAt: p.CreatedAt}
}

// auditRows is the audit_log as text, for there is no read port yet. Its last
// field says whether occurred_at is the instant After carries (revoked_at, else
// created_at): the API clock stamps both.
func auditRows(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT concat_ws('|', project, actor_type, actor_id, action, resource_type, resource_id,
		coalesce(before::text, 'NULL'), after::text, occurred_at = coalesce(after->>'revoked_at', after->>'created_at')::timestamptz) FROM audit_log ORDER BY id`)
	if err != nil {
		t.Fatalf("erro lendo o audit_log: %v", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("erro lendo o audit_log: %v", err)
	}
	return out
}

func TestOperatorCreatingAProjectStoresItWithItsAuditRow(t *testing.T) {
	pool := migratedPool(t)
	projects := NewProjects(pool)
	ctx := context.Background()

	p, entry := creation("acme")
	if err := projects.CreateProject(ctx, p, entry); err != nil {
		t.Fatalf("erro criando: %v", err)
	}

	listed, err := projects.ListProjects(ctx, "", 10)
	if err != nil || len(listed) != 1 || listed[0].Slug != "acme" || !listed[0].CreatedAt.Equal(time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)) {
		t.Errorf("listou %+v (%v), quer acme com o created_at dado", listed, err)
	}
	want := []string{`acme|instance_key|00000000-0000-0000-0000-000000000001|create|project|acme|NULL|{"slug": "acme", "created_at": "2026-01-02T03:04:05.123456Z"}|t`}
	if got := auditRows(t, pool); !slices.Equal(got, want) {
		t.Errorf("audit_log %q, quer %q", got, want)
	}
}

func TestOperatorCreatingATakenSlugGetsAlreadyExistsAndNoSecondAuditRow(t *testing.T) {
	pool := migratedPool(t)
	projects := NewProjects(pool)
	ctx := context.Background()
	p, entry := creation("acme")
	if err := projects.CreateProject(ctx, p, entry); err != nil {
		t.Fatalf("erro criando: %v", err)
	}

	err := projects.CreateProject(ctx, p, entry)

	if !errors.Is(err, ports.ErrAlreadyExists) {
		t.Errorf("erro %v, quer ports.ErrAlreadyExists", err)
	}
	if got := auditRows(t, pool); len(got) != 1 {
		t.Errorf("audit_log %q, quer só a linha da primeira criação", got)
	}
}

func TestProjectWhoseAuditRowFailsIsNotCreated(t *testing.T) {
	pool := migratedPool(t)
	projects := NewProjects(pool)
	ctx := context.Background()
	p, entry := creation("acme")
	entry.Actor.Type = "robot" // the audit_log check refuses it, after the Project insert went through

	if err := projects.CreateProject(ctx, p, entry); err == nil {
		t.Fatal("criou com uma linha de auditoria recusada")
	}

	if listed, err := projects.ListProjects(ctx, "", 10); err != nil || len(listed) != 0 {
		t.Errorf("listou %+v (%v), quer nenhum Project", listed, err)
	}
	if got := auditRows(t, pool); len(got) != 0 {
		t.Errorf("audit_log %q, quer vazio", got)
	}
}
