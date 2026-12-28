package postgres

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/jackc/pgx/v5/pgxpool"
)

var operator = domain.Key{ID: "00000000-0000-0000-0000-000000000001"} // the Instance key in the audit rows

// projectKeysOn returns the application over the adapters on pool, with the Projects acme and other.
func projectKeysOn(t *testing.T, pool *pgxpool.Pool) *application.ProjectKeys {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO projects (slug) VALUES ('acme'), ('other')`); err != nil {
		t.Fatalf("erro criando os Projects: %v", err)
	}
	return application.NewProjectKeys(NewKeys(pool), NewProjects(pool))
}

func TestOperatorIssuesListsAndRevokesAProjectKeyWithAuditRowsWithoutTheSecret(t *testing.T) {
	pool := migratedPool(t)
	keys := projectKeysOn(t, pool)
	ctx := context.Background()

	issued, secret, err := keys.Create(ctx, operator, "acme", domain.ScopeManage)
	if err != nil {
		t.Fatalf("erro emitindo: %v", err)
	}
	if err := keys.Revoke(ctx, operator, "acme", strings.ToUpper(issued.ID)); err != nil { // the audit row keeps the stored id
		t.Fatalf("erro revogando: %v", err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := keys.Revoke(ctx, operator, "acme", issued.ID); err != nil {
		t.Fatalf("erro revogando de novo: %v", err)
	}

	listed, err := keys.List(ctx, "acme", time.Time{}, "", 10)
	if err != nil || len(listed) != 1 || listed[0].ID != issued.ID || listed[0].Prefix != secret[:12] ||
		listed[0].Scope != domain.ScopeManage || !listed[0].CreatedAt.Equal(issued.CreatedAt) || listed[0].RevokedAt == nil {
		t.Fatalf("listou %+v (%v), quer a chave emitida, revogada", listed, err)
	}
	if k, err := NewKeys(pool).KeyByHash(ctx, domain.HashKey(secret)); err != nil || k.RevokedAt == nil || k.Project != "acme" {
		t.Errorf("pelo hash, achou %+v (%v), quer a chave de acme revogada", k, err)
	}
	rows := auditRows(t, pool)
	if len(rows) != 2 || !strings.HasPrefix(rows[0], "acme|instance_key|"+operator.ID+"|create|project_key|"+issued.ID+"|NULL|{") ||
		!strings.HasPrefix(rows[1], "acme|instance_key|"+operator.ID+"|revoke|project_key|"+issued.ID+`|{`) {
		t.Fatalf("audit_log %q, quer a criação e uma revogação só", rows)
	}
	revokedAt := listed[0].RevokedAt.UTC().Format("2006-01-02T15:04:05.999999Z")
	if !strings.Contains(rows[1], `"revoked_at": null}|{`) || !strings.Contains(rows[1], `"revoked_at": "`+revokedAt+`"}|t`) {
		t.Errorf("linha de revogação %q, quer before ativa e after com o revoked_at %s, o primeiro", rows[1], revokedAt)
	}
	hash := domain.HashKey(secret)
	for _, row := range rows {
		for _, leak := range []string{secret, secret[12:], hex.EncodeToString(hash), base64.StdEncoding.EncodeToString(hash)} {
			if strings.Contains(row, leak) {
				t.Errorf("linha %q contém o segredo ou o hash", row)
			}
		}
	}
}

func TestOperatorListsAProjectsKeysPageByPageInCreationOrder(t *testing.T) {
	pool := migratedPool(t)
	keys := projectKeysOn(t, pool)
	ctx := context.Background()
	var want []string
	for _, scope := range []domain.Scope{domain.ScopePublish, domain.ScopeManage, domain.ScopeAdmin} {
		k, _, err := keys.Create(ctx, operator, "acme", scope)
		if err != nil {
			t.Fatalf("erro emitindo: %v", err)
		}
		want = append(want, k.ID)
	}
	if _, _, err := keys.Create(ctx, operator, "other", domain.ScopeAdmin); err != nil {
		t.Fatalf("erro emitindo em other: %v", err)
	}

	var got []string
	var after domain.Key
	for range 5 {
		page, err := keys.List(ctx, "acme", after.CreatedAt, after.ID, 1)
		if err != nil {
			t.Fatalf("erro listando: %v", err)
		}
		if len(page) == 0 {
			break
		}
		got = append(got, page[0].ID)
		after = page[0]
	}
	if !slices.Equal(got, want) {
		t.Errorf("listou %v, quer as chaves de acme na ordem de criação, %v", got, want)
	}
}

func TestOperatorReachingAnUnknownProjectOrAnotherProjectsKeyGetsNotFound(t *testing.T) {
	pool := migratedPool(t)
	keys := projectKeysOn(t, pool)
	ctx := context.Background()
	others, _, err := keys.Create(ctx, operator, "other", domain.ScopeAdmin)
	if err != nil {
		t.Fatalf("erro emitindo: %v", err)
	}

	for _, slug := range []string{"ghost", "a\x00b", "\xff"} { // the last two the database cannot even store
		if _, _, err := keys.Create(ctx, operator, slug, domain.ScopeAdmin); !errors.Is(err, ports.ErrNotFound) {
			t.Errorf("emitindo em %q, erro %v, quer ports.ErrNotFound", slug, err)
		}
		if _, err := keys.List(ctx, slug, time.Time{}, "", 10); !errors.Is(err, ports.ErrNotFound) {
			t.Errorf("listando %q, erro %v, quer ports.ErrNotFound", slug, err)
		}
		if err := keys.Revoke(ctx, operator, slug, others.ID); !errors.Is(err, ports.ErrNotFound) {
			t.Errorf("revogando em %q, erro %v, quer ports.ErrNotFound", slug, err)
		}
	}
	for _, id := range []string{others.ID, "not-a-uuid"} {
		if err := keys.Revoke(ctx, operator, "acme", id); !errors.Is(err, ports.ErrNotFound) {
			t.Errorf("revogando %s em acme, erro %v, quer ports.ErrNotFound", id, err)
		}
	}
	if listed, _ := keys.List(ctx, "other", time.Time{}, "", 10); len(listed) != 1 || listed[0].RevokedAt != nil {
		t.Errorf("other listou %+v, quer a sua chave ativa", listed)
	}
}

func TestProjectKeyWhoseIDOrHashCollidesIsAnInternalErrorNotATakenName(t *testing.T) {
	pool := migratedPool(t)
	projectKeysOn(t, pool)
	keys := NewKeys(pool)
	ctx := context.Background()
	key := domain.Key{ID: "00000000-0000-0000-0000-0000000000aa", Project: "acme", Scope: domain.ScopeAdmin, Prefix: "mdk_aaaaaaaa",
		CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	audit := domain.AuditEntry{Project: "acme", Actor: domain.ActorOf(operator), Action: "create", ResourceType: "project_key",
		ResourceID: key.ID, After: key, OccurredAt: key.CreatedAt}
	if err := keys.CreateProjectKey(ctx, key, []byte("hash-1"), audit); err != nil {
		t.Fatalf("erro emitindo: %v", err)
	}
	sameHash := key
	sameHash.ID = "00000000-0000-0000-0000-0000000000bb"

	for name, c := range map[string]struct {
		key  domain.Key
		hash string
	}{"mesmo id": {key, "hash-2"}, "mesmo hash": {sameHash, "hash-1"}} {
		err := keys.CreateProjectKey(ctx, c.key, []byte(c.hash), audit)
		if err == nil || errors.Is(err, ports.ErrAlreadyExists) {
			t.Errorf("%s: erro %v, quer um erro interno (500), não ports.ErrAlreadyExists (409)", name, err)
		}
	}
}

func TestProjectKeyWhoseAuditRowFailsIsNeitherIssuedNorRevoked(t *testing.T) {
	pool := migratedPool(t)
	projectKeysOn(t, pool)
	keys := NewKeys(pool)
	ctx := context.Background()
	key := domain.Key{ID: "00000000-0000-0000-0000-0000000000aa", Project: "acme", Scope: domain.ScopeManage,
		Prefix: "mdk_aaaaaaaa", CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	refused := domain.AuditEntry{Project: "acme", Actor: domain.Actor{Type: "robot", ID: operator.ID}, // the check refuses it
		Action: "create", ResourceType: "project_key", ResourceID: key.ID, After: key}

	if err := keys.CreateProjectKey(ctx, key, []byte("hash"), refused); err == nil {
		t.Fatal("emitiu com uma linha de auditoria recusada")
	}
	if listed, err := keys.ListProjectKeys(ctx, "acme", time.Time{}, "", 10); err != nil || len(listed) != 0 {
		t.Fatalf("listou %+v (%v), quer nenhuma chave", listed, err)
	}

	accepted := refused
	accepted.Actor.Type = "instance_key"
	if err := keys.CreateProjectKey(ctx, key, []byte("hash"), accepted); err != nil {
		t.Fatalf("erro emitindo: %v", err)
	}
	revoked := key
	at := key.CreatedAt.Add(time.Hour)
	revoked.RevokedAt = &at
	refused.Action = "revoke"
	if err := keys.RevokeProjectKey(ctx, revoked, refused); err == nil {
		t.Fatal("revogou com uma linha de auditoria recusada")
	}
	if k, err := keys.ProjectKey(ctx, "acme", key.ID); err != nil || k.RevokedAt != nil {
		t.Errorf("achou %+v (%v), quer a chave ativa", k, err)
	}
	if got := auditRows(t, pool); len(got) != 1 {
		t.Errorf("audit_log %q, quer só a linha da emissão", got)
	}
}

func TestRevocationRacingAnotherFindsTheKeyRevokedAndStoresNothing(t *testing.T) {
	pool := migratedPool(t)
	app := projectKeysOn(t, pool)
	keys := NewKeys(pool)
	ctx := context.Background()
	issued, _, err := app.Create(ctx, operator, "acme", domain.ScopeManage)
	if err != nil {
		t.Fatalf("erro emitindo: %v", err)
	}
	if err := app.Revoke(ctx, operator, "acme", issued.ID); err != nil {
		t.Fatalf("erro revogando: %v", err)
	}
	first, err := keys.ProjectKey(ctx, "acme", issued.ID)
	if err != nil {
		t.Fatalf("erro lendo: %v", err)
	}
	// the loser of the race read the key active, and arrives with its own revoked_at
	late := issued
	at := first.RevokedAt.Add(time.Hour)
	late.RevokedAt = &at
	entry := domain.AuditEntry{Project: "acme", Actor: domain.ActorOf(operator), Action: "revoke",
		ResourceType: "project_key", ResourceID: issued.ID, Before: issued, After: late}

	if err := keys.RevokeProjectKey(ctx, late, entry); err != nil {
		t.Fatalf("erro %v, quer nil: a chave já está revogada", err)
	}

	if k, err := keys.ProjectKey(ctx, "acme", issued.ID); err != nil || !k.RevokedAt.Equal(*first.RevokedAt) {
		t.Errorf("achou %+v (%v), quer o revoked_at da primeira revogação, %v", k, err, first.RevokedAt)
	}
	if got := auditRows(t, pool); len(got) != 2 {
		t.Errorf("audit_log %q, quer a emissão e uma revogação só", got)
	}
}
