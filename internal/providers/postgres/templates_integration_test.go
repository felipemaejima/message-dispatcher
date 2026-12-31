package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/jackc/pgx/v5/pgxpool"
)

// templatesOn returns the Templates adapter on a fresh database with the
// Projects acme and globex.
func templatesOn(t *testing.T) (*Templates, *pgxpool.Pool) {
	t.Helper()
	pool := migratedPool(t)
	if _, err := pool.Exec(context.Background(), `INSERT INTO projects (slug) VALUES ('acme'), ('globex')`); err != nil {
		t.Fatalf("erro criando os Projects: %v", err)
	}
	return NewTemplates(pool), pool
}

// templateWrite is the version of key in acme with html, and the audit entry the
// application would make for action on it.
func templateWrite(key, html, action string) (domain.Template, domain.AuditEntry) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	return domain.Template{Project: "acme", Key: key, Required: []string{"data.name"}, CreatedAt: at,
			Content: map[string]map[string]string{"email": {"subject": "Oi", "html": html}}},
		domain.AuditEntry{Project: "acme", Actor: domain.Actor{Type: "project_key", ID: "00000000-0000-0000-0000-000000000004"},
			Action: action, ResourceType: "template", ResourceID: key, OccurredAt: at}
}

// templateAudit is the audit_log as "action before after" lines.
func templateAudit(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT concat_ws(' ', action, coalesce(before::text, 'NULL'), coalesce(after::text, 'NULL')) FROM audit_log ORDER BY id`)
	if err != nil {
		t.Fatalf("erro lendo o audit_log: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestIntegratedSystemVersioningATemplateReadsEachVersionAndAuditsOnlyTheReference(t *testing.T) {
	templates, pool := templatesOn(t)
	ctx := context.Background()
	v1, create := templateWrite("welcome", "<p>1</p>", "create")
	v2, update := templateWrite("welcome", "<p>2</p>", "update")

	created, err := templates.CreateTemplate(ctx, v1, create)
	if err != nil || created.Version != 1 {
		t.Fatalf("criou %+v (%v), quer a versão 1", created, err)
	}
	edited, err := templates.UpdateTemplate(ctx, v2, update)
	if err != nil || edited.Version != 2 {
		t.Fatalf("editou %+v (%v), quer a versão 2", edited, err)
	}
	same, err := templates.UpdateTemplate(ctx, v2, update)
	if err != nil || same.Version != 2 {
		t.Fatalf("repetiu %+v (%v), quer a versão 2", same, err)
	}

	current, err := templates.Template(ctx, "acme", "welcome")
	if err != nil || current.Version != 2 || current.Content["email"]["html"] != "<p>2</p>" || !slices.Equal(current.Required, []string{"data.name"}) ||
		!current.CreatedAt.Equal(v2.CreatedAt) {
		t.Errorf("leu %+v (%v), quer a versão 2 inteira", current, err)
	}
	if old, err := templates.TemplateVersion(ctx, "acme", "welcome", 1); err != nil || old.Content["email"]["html"] != "<p>1</p>" {
		t.Errorf("leu a versão 1 %+v (%v)", old, err)
	}
	want := []string{`create NULL {"key": "welcome", "version": 1}`, `update {"key": "welcome", "version": 1} {"key": "welcome", "version": 2}`}
	if got := templateAudit(t, pool); !slices.Equal(got, want) {
		t.Errorf("audit_log %q, quer %q, sem linha do PUT repetido", got, want)
	}
}

func TestTwoConcurrentPutsGetConsecutiveVersions(t *testing.T) {
	templates, _ := templatesOn(t)
	ctx := context.Background()
	v1, create := templateWrite("welcome", "<p>0</p>", "create")
	if _, err := templates.CreateTemplate(ctx, v1, create); err != nil {
		t.Fatal(err)
	}

	const puts = 8
	var wg sync.WaitGroup
	got := make([]int, puts)
	for i := range puts {
		wg.Go(func() {
			v, entry := templateWrite("welcome", fmt.Sprintf("<p>%d</p>", i+1), "update")
			edited, err := templates.UpdateTemplate(ctx, v, entry)
			if err != nil {
				t.Errorf("PUT %d: %v", i, err)
			}
			got[i] = edited.Version
		})
	}
	wg.Wait()

	slices.Sort(got)
	if want := []int{2, 3, 4, 5, 6, 7, 8, 9}; !slices.Equal(got, want) {
		t.Errorf("versões %v, quer %v, sem buraco e sem repetição", got, want)
	}
}

func TestTwoConcurrentPostsOfTheSameKeyGiveOneTemplateAndOneConflict(t *testing.T) {
	templates, _ := templatesOn(t)
	ctx := context.Background()

	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			v, entry := templateWrite("welcome", "<p>x</p>", "create")
			_, errs[i] = templates.CreateTemplate(ctx, v, entry)
		})
	}
	wg.Wait()

	if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs...), ports.ErrAlreadyExists) {
		t.Errorf("erros %v, quer um nil e um ports.ErrAlreadyExists", errs)
	}
}

func TestIntegratedSystemRecreatingADeletedTemplateCarriesOnItsNumbering(t *testing.T) {
	templates, pool := templatesOn(t)
	ctx := context.Background()
	v1, create := templateWrite("welcome", "<p>1</p>", "create")
	v2, update := templateWrite("welcome", "<p>2</p>", "update")
	_, del := templateWrite("welcome", "", "delete")
	if _, err := templates.CreateTemplate(ctx, v1, create); err != nil {
		t.Fatal(err)
	}
	if _, err := templates.UpdateTemplate(ctx, v2, update); err != nil {
		t.Fatal(err)
	}

	if err := templates.DeleteTemplate(ctx, "acme", "welcome", del); err != nil {
		t.Fatalf("erro apagando: %v", err)
	}
	if _, err := templates.Template(ctx, "acme", "welcome"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("leu o apagado (%v), quer ports.ErrNotFound", err)
	}
	if _, err := templates.ListTemplateVersions(ctx, "acme", "welcome", 0, 10); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("listou as versões do apagado (%v), quer ports.ErrNotFound", err)
	}
	if _, err := templates.UpdateTemplate(ctx, v2, update); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("editou o apagado (%v), quer ports.ErrNotFound", err)
	}
	recreated, err := templates.CreateTemplate(ctx, v1, create)
	if err != nil || recreated.Version != 3 {
		t.Fatalf("recriou %+v (%v), quer a versão 3", recreated, err)
	}

	listed, err := templates.ListTemplateVersions(ctx, "acme", "welcome", 0, 10)
	if err != nil || len(listed) != 1 || listed[0].Version != 3 {
		t.Errorf("listou %+v (%v), quer só a 3", listed, err)
	}
	if old, err := templates.TemplateVersion(ctx, "acme", "welcome", 2); err != nil || old.Content["email"]["html"] != "<p>2</p>" {
		t.Errorf("leu a versão 2 %+v (%v), quer a do Template apagado", old, err)
	}
	if got := templateAudit(t, pool); len(got) != 4 || got[2] != `delete {"key": "welcome", "version": 2} NULL` {
		t.Errorf("audit_log %q, quer o delete com a versão 2 no before", got)
	}
}

func TestTemplateWriteAndItsAuditRowAreStoredTogetherOrNeither(t *testing.T) {
	templates, pool := templatesOn(t)
	ctx := context.Background()
	v1, create := templateWrite("welcome", "<p>1</p>", "create")
	refused := create
	refused.Actor.Type = "robot" // the audit_log check refuses it, after the version went in

	if _, err := templates.CreateTemplate(ctx, v1, refused); err == nil {
		t.Fatal("criou com uma linha de auditoria recusada")
	}
	if _, err := templates.Template(ctx, "acme", "welcome"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("leu o Template (%v), quer ports.ErrNotFound: a escrita voltou atrás", err)
	}
	if _, err := templates.CreateTemplate(ctx, v1, create); err != nil {
		t.Fatal(err)
	}
	v2, update := templateWrite("welcome", "<p>2</p>", "update")
	update.Actor.Type = "robot"
	if _, err := templates.UpdateTemplate(ctx, v2, update); err == nil {
		t.Fatal("editou com uma linha de auditoria recusada")
	}
	_, del := templateWrite("welcome", "", "delete")
	del.Actor.Type = "robot"
	if err := templates.DeleteTemplate(ctx, "acme", "welcome", del); err == nil {
		t.Fatal("apagou com uma linha de auditoria recusada")
	}

	if current, err := templates.Template(ctx, "acme", "welcome"); err != nil || current.Version != 1 {
		t.Errorf("leu %+v (%v), quer a versão 1 viva", current, err)
	}
	if _, err := templates.TemplateVersion(ctx, "acme", "welcome", 2); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("leu a versão 2 (%v), quer ports.ErrNotFound", err)
	}
	if got := templateAudit(t, pool); len(got) != 1 {
		t.Errorf("audit_log %q, quer só a criação que entrou", got)
	}
}

func TestIntegratedSystemListsItsProjectsTemplatesByKeyInByteOrder(t *testing.T) {
	templates, _ := templatesOn(t)
	ctx := context.Background()
	for _, key := range []string{"sms", "e0", "e-mail", "email"} {
		v, entry := templateWrite(key, "<p>x</p>", "create")
		if _, err := templates.CreateTemplate(ctx, v, entry); err != nil {
			t.Fatalf("erro criando %s: %v", key, err)
		}
	}
	other, entry := templateWrite("b", "<p>x</p>", "create")
	other.Project, entry.Project = "globex", "globex"
	if _, err := templates.CreateTemplate(ctx, other, entry); err != nil {
		t.Fatal(err)
	}

	keys := func(after string, limit int) []string {
		t.Helper()
		listed, err := templates.ListTemplates(ctx, "acme", after, limit)
		if err != nil {
			t.Fatalf("erro listando: %v", err)
		}
		var out []string
		for _, v := range listed {
			out = append(out, v.Key)
			if v.Version != 1 || v.CreatedAt.IsZero() || v.Content != nil {
				t.Errorf("%s listado como %+v, quer versão e created_at sem content", v.Key, v)
			}
		}
		return out
	}

	if got, want := keys("", 10), []string{"e-mail", "e0", "email", "sms"}; !slices.Equal(got, want) {
		t.Errorf("listou %v, quer %v", got, want)
	}
	if got, want := keys("e-mail", 2), []string{"e0", "email"}; !slices.Equal(got, want) {
		t.Errorf("depois de e-mail, listou %v, quer %v", got, want)
	}
}

func TestChannelInUseReadsOnlyTheCurrentVersionsOfLiveTemplatesThatDeclareIt(t *testing.T) {
	templates, _ := templatesOn(t)
	ctx := context.Background()
	write := func(key string, channels ...string) domain.Template {
		v, _ := templateWrite(key, "", "create")
		v.Content = map[string]map[string]string{}
		for _, ch := range channels {
			v.Content[ch] = map[string]string{"subject": "Oi", "html": "<p>" + key + "</p>"}
		}
		return v
	}
	create := func(v domain.Template) {
		t.Helper()
		_, audit := templateWrite(v.Key, "", "create")
		if _, err := templates.CreateTemplate(ctx, v, audit); err != nil {
			t.Fatal(err)
		}
	}
	create(write("zeta", "email"))
	create(write("alpha", "email", "sms"))
	create(write("moved", "email")) // its current version moves to sms
	_, update := templateWrite("moved", "", "update")
	if _, err := templates.UpdateTemplate(ctx, write("moved", "sms"), update); err != nil {
		t.Fatal(err)
	}
	create(write("gone", "email")) // soft deleted
	_, del := templateWrite("gone", "", "delete")
	if err := templates.DeleteTemplate(ctx, "acme", "gone", del); err != nil {
		t.Fatal(err)
	}
	other := write("beta", "email")
	other.Project = "globex"
	_, audit := templateWrite("beta", "", "create")
	audit.Project = "globex"
	if _, err := templates.CreateTemplate(ctx, other, audit); err != nil {
		t.Fatal(err)
	}

	got, err := templates.CurrentVersionsDeclaring(ctx, "acme", "email")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, v := range got {
		keys = append(keys, v.Key)
	}
	if !slices.Equal(keys, []string{"alpha", "zeta"}) || got[0].Version != 1 || got[0].Content["email"]["html"] != "<p>alpha</p>" {
		t.Errorf("leu %+v, quer as versões atuais de alpha e zeta, com o conteúdo", got)
	}
}
