package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/jackc/pgx/v5/pgxpool"
)

// flowsOn returns the Flows, Templates and Groups adapters on a fresh database
// with the Projects acme and globex, the acme Templates receipt and welcome and
// the acme Groups vip and staff.
func flowsOn(t *testing.T) (*Flows, *Templates, *Groups, *pgxpool.Pool) {
	t.Helper()
	templates, pool := templatesOn(t)
	ctx := context.Background()
	for _, key := range []string{"receipt", "welcome"} {
		tpl, entry := templateWrite(key, "<p>Oi</p>", "create")
		if _, err := templates.CreateTemplate(ctx, tpl, entry); err != nil {
			t.Fatalf("erro criando o Template: %v", err)
		}
	}
	groups := NewGroups(pool)
	for _, key := range []string{"vip", "staff"} {
		g, entry := groupCreation("acme", key)
		if err := groups.CreateGroup(ctx, g, entry); err != nil {
			t.Fatalf("erro criando o Group: %v", err)
		}
	}
	return NewFlows(pool), templates, groups, pool
}

// flowCreation is the acme Flow key citing receipt and groups, and the audit
// entry the application would make for it.
func flowCreation(key string, groups ...string) (domain.Flow, domain.AuditEntry) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	f := domain.Flow{Project: "acme", Key: key, Event: "order.paid", Template: "receipt", Groups: groups, CreatedAt: at, UpdatedAt: at}
	return f, domain.AuditEntry{Project: "acme", Actor: recipientActor, Action: "create", ResourceType: "flow", ResourceID: key, OccurredAt: at}
}

// flowEntry is the audit entry the application hands UpdateFlow or DeleteFlow.
func flowEntry(action, key string) domain.AuditEntry {
	return domain.AuditEntry{Project: "acme", Actor: recipientActor, Action: action, ResourceType: "flow", ResourceID: key,
		OccurredAt: time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC)}
}

// flowRows is the audit_log rows of Flows as "action before after" lines.
func flowRows(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	return templateAudit(t, pool)[4:] // past the two Templates and the two Groups
}

func TestIntegratedSystemStoresAFlowWithItsAuditRowAndReadsItBackByKey(t *testing.T) {
	flows, _, _, pool := flowsOn(t)
	ctx := context.Background()
	f, entry := flowCreation("receipts", "vip", "staff")
	refused := entry
	refused.Actor.Type = "robot"

	if _, err := flows.CreateFlow(ctx, f, refused); err == nil {
		t.Fatal("criou com uma linha de auditoria recusada")
	}
	if _, err := flows.Flow(ctx, "acme", "receipts"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("leu o Flow (%v), quer ports.ErrNotFound: a escrita voltou atrás", err)
	}
	stored, err := flows.CreateFlow(ctx, f, entry)
	if err != nil {
		t.Fatalf("erro criando: %v", err)
	}
	if _, err := flows.CreateFlow(ctx, f, entry); !errors.Is(err, ports.ErrAlreadyExists) {
		t.Errorf("key repetida: erro %v, quer ports.ErrAlreadyExists", err)
	}
	if !slices.Equal(stored.Groups, []string{"staff", "vip"}) {
		t.Errorf("guardou %+v, quer os Groups em ordem asc", stored)
	}
	got, err := flows.Flow(ctx, "acme", "receipts")
	if err != nil || got.Key != "receipts" || got.Event != "order.paid" || got.Template != "receipt" ||
		!slices.Equal(got.Groups, []string{"staff", "vip"}) || !got.CreatedAt.Equal(f.CreatedAt) || !got.UpdatedAt.Equal(f.UpdatedAt) {
		t.Errorf("leu %+v (%v), quer %+v", got, err, stored)
	}
	bare, _ := flowCreation("alpha")
	if _, err := flows.CreateFlow(ctx, bare, flowEntry("create", "alpha")); err != nil {
		t.Fatal(err)
	}
	if list, err := flows.ListFlows(ctx, "acme", "", 10); err != nil || len(list) != 2 || list[0].Key != "alpha" ||
		list[0].Groups == nil || len(list[0].Groups) != 0 || list[1].Key != "receipts" || len(list[1].Groups) != 2 {
		t.Errorf("listou %+v (%v), quer alpha sem Groups e receipts", list, err)
	}
	if list, err := flows.ListFlows(ctx, "acme", "alpha", 10); err != nil || len(list) != 1 || list[0].Key != "receipts" {
		t.Errorf("listou depois de alpha %+v (%v), quer receipts", list, err)
	}
	want := `create NULL {"key": "receipts", "event": "order.paid", "groups": ["staff", "vip"], "template": "receipt", "created_at": "2026-01-02T03:04:05.123456Z", "updated_at": "2026-01-02T03:04:05.123456Z"}`
	if rows := flowRows(t, pool); len(rows) != 2 || rows[0] != want {
		t.Errorf("audit_log %q, quer %q e a de alpha", rows, want)
	}
}

func TestFlowNamingADeletedTemplateOrAMissingGroupIsRefusedWithTheFieldsAndNothingWritten(t *testing.T) {
	flows, templates, _, pool := flowsOn(t)
	ctx := context.Background()
	_, del := templateWrite("welcome", "", "delete")
	if err := templates.DeleteTemplate(ctx, "acme", "welcome", del); err != nil {
		t.Fatal(err)
	}
	f, entry := flowCreation("receipts", "vip", "nobody", "staff")
	f.Template = "welcome"

	_, err := flows.CreateFlow(ctx, f, entry)

	var refused domain.InvalidConfiguration
	if !errors.As(err, &refused) || len(refused.Errors) != 2 || refused.Errors[0] != (domain.FieldError{Field: "template", Rule: "unknown"}) ||
		refused.Errors[1] != (domain.FieldError{Field: "groups[1]", Rule: "unknown"}) {
		t.Errorf("erro %v, quer template e groups[1] unknown", err)
	}
	f.Template = "not\x00a-slug"
	if _, err := flows.CreateFlow(ctx, f, entry); !errors.As(err, &refused) || refused.Errors[0].Field != "template" {
		t.Errorf("template fora da regra: erro %v, quer template unknown", err)
	}
	if rows := flowRows(t, pool); len(rows) != 1 { // the Template's deletion
		t.Errorf("audit_log %q, quer nada do Flow", rows)
	}
	if _, err := flows.Flow(ctx, "acme", "receipts"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("leu o Flow (%v), quer ports.ErrNotFound", err)
	}
}

func TestPatchingAFlowWritesTheResultWithBeforeAndAfterAndNothingWhenUnchanged(t *testing.T) {
	flows, _, _, pool := flowsOn(t)
	ctx := context.Background()
	f, entry := flowCreation("receipts", "vip", "staff")
	if _, err := flows.CreateFlow(ctx, f, entry); err != nil {
		t.Fatal(err)
	}
	same := "receipt"

	if got, err := flows.UpdateFlow(ctx, "acme", "receipts", domain.FlowPatch{Template: &same, Groups: &[]string{"vip", "staff"}}, flowEntry("update", "receipts")); err != nil ||
		!got.UpdatedAt.Equal(f.UpdatedAt) {
		t.Errorf("sem mudança: %+v (%v), quer o Flow como estava", got, err)
	}
	welcome, nobody := "welcome", []string{"nobody"}
	var refused domain.InvalidConfiguration
	if _, err := flows.UpdateFlow(ctx, "acme", "receipts", domain.FlowPatch{Groups: &nobody}, flowEntry("update", "receipts")); !errors.As(err, &refused) ||
		refused.Errors[0] != (domain.FieldError{Field: "groups[0]", Rule: "unknown"}) {
		t.Errorf("Group inexistente: erro %v, quer groups[0] unknown", err)
	}
	got, err := flows.UpdateFlow(ctx, "acme", "receipts", domain.FlowPatch{Template: &welcome, Groups: &[]string{"vip"}}, flowEntry("update", "receipts"))
	if err != nil || got.Template != "welcome" || !slices.Equal(got.Groups, []string{"vip"}) || got.Event != "order.paid" {
		t.Fatalf("alterou %+v (%v), quer welcome e só vip", got, err)
	}
	if read, _ := flows.Flow(ctx, "acme", "receipts"); read.Template != "welcome" || !slices.Equal(read.Groups, []string{"vip"}) || !read.UpdatedAt.Equal(got.UpdatedAt) {
		t.Errorf("leu %+v, quer %+v", read, got)
	}
	if _, err := flows.UpdateFlow(ctx, "acme", "nope", domain.FlowPatch{Template: &welcome}, flowEntry("update", "nope")); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("Flow inexistente: erro %v, quer ports.ErrNotFound", err)
	}
	if err := flows.DeleteFlow(ctx, "acme", "receipts", flowEntry("delete", "receipts")); err != nil {
		t.Fatal(err)
	}
	if err := flows.DeleteFlow(ctx, "acme", "receipts", flowEntry("delete", "receipts")); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("de novo: erro %v, quer ports.ErrNotFound", err)
	}
	after := `{"key": "receipts", "event": "order.paid", "groups": ["vip"], "template": "welcome", "created_at": "2026-01-02T03:04:05.123456Z", "updated_at": "2026-01-03T03:04:05Z"}`
	want := []string{
		`update {"key": "receipts", "event": "order.paid", "groups": ["staff", "vip"], "template": "receipt", "created_at": "2026-01-02T03:04:05.123456Z", "updated_at": "2026-01-02T03:04:05.123456Z"} ` + after,
		`delete ` + after + ` NULL`,
	}
	if rows := flowRows(t, pool); len(rows) != 3 || !slices.Equal(rows[1:], want) {
		t.Errorf("audit_log %q, quer a criação e %q", rows, want)
	}
}

func TestATemplateOrAGroupAFlowCitesIsNotDeletedUntilTheFlowIs(t *testing.T) {
	flows, templates, groups, pool := flowsOn(t)
	ctx := context.Background()
	for _, key := range []string{"receipts", "alerts"} {
		f, entry := flowCreation(key, "vip")
		if _, err := flows.CreateFlow(ctx, f, entry); err != nil {
			t.Fatal(err)
		}
	}
	_, del := templateWrite("receipt", "", "delete")

	var inUse domain.InUse
	if err := templates.DeleteTemplate(ctx, "acme", "receipt", del); !errors.As(err, &inUse) || !slices.Equal(inUse.Flows, []string{"alerts", "receipts"}) {
		t.Errorf("Template: erro %v, quer domain.InUse com alerts e receipts", err)
	}
	if err := groups.DeleteGroup(ctx, "acme", "vip", membersEntry("delete")); !errors.As(err, &inUse) || !slices.Equal(inUse.Flows, []string{"alerts", "receipts"}) {
		t.Errorf("Group: erro %v, quer domain.InUse com alerts e receipts", err)
	}
	if rows := flowRows(t, pool); len(rows) != 2 {
		t.Errorf("audit_log %q, quer só as criações dos Flows", rows)
	}
	for _, key := range []string{"receipts", "alerts"} {
		if err := flows.DeleteFlow(ctx, "acme", key, flowEntry("delete", key)); err != nil {
			t.Fatal(err)
		}
	}
	if err := templates.DeleteTemplate(ctx, "acme", "receipt", del); err != nil {
		t.Errorf("Template sem Flow: erro %v", err)
	}
	if err := groups.DeleteGroup(ctx, "acme", "vip", membersEntry("delete")); err != nil {
		t.Errorf("Group sem Flow: erro %v", err)
	}
}

func TestAGroupDeletedWhileAFlowCitingItIsBeingCreatedIsInUse(t *testing.T) {
	flows, _, groups, pool := flowsOn(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// What CreateFlow holds mid-transaction: the Group's key share and the Flow's rows.
	if _, err := tx.Exec(ctx, `SELECT FROM groups WHERE project = 'acme' AND key = 'vip' FOR KEY SHARE`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `WITH f AS (INSERT INTO flows (project, key, event, template_id, created_at, updated_at)
		SELECT 'acme', 'receipts', 'order.paid', id, now(), now() FROM templates WHERE key = 'receipt' RETURNING id)
		INSERT INTO flow_groups (flow_id, project, group_key) SELECT id, 'acme', 'vip' FROM f`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() { done <- groups.DeleteGroup(ctx, "acme", "vip", membersEntry("delete")) }()
	select {
	case err := <-done:
		t.Fatalf("DeleteGroup terminou (%v) sem esperar o POST em curso", err)
	case <-time.After(300 * time.Millisecond): // waiting on the Group's key share
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var inUse domain.InUse
	if err := <-done; !errors.As(err, &inUse) || !slices.Equal(inUse.Flows, []string{"receipts"}) {
		t.Errorf("erro %v, quer domain.InUse com receipts", err)
	}
	if _, err := groups.Group(ctx, "acme", "vip"); err != nil {
		t.Errorf("leu o Group (%v), quer ele ainda lá", err)
	}
	if got, err := flows.Flow(ctx, "acme", "receipts"); err != nil || !slices.Equal(got.Groups, []string{"vip"}) {
		t.Errorf("leu %+v (%v), quer o Flow com vip", got, err)
	}
}

func TestAFlowCreatedWhileItsTemplateIsBeingDeletedIsRefused(t *testing.T) {
	flows, _, _, pool := flowsOn(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// What DeleteTemplate holds mid-transaction: the Template's row lock and the mark.
	if _, err := tx.Exec(ctx, `SELECT FROM templates WHERE project = 'acme' AND key = 'receipt' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE templates SET deleted_at = now() WHERE project = 'acme' AND key = 'receipt'`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() {
		f, entry := flowCreation("receipts")
		_, err := flows.CreateFlow(ctx, f, entry)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("CreateFlow terminou (%v) sem esperar o DELETE em curso", err)
	case <-time.After(300 * time.Millisecond): // waiting on the Template's row lock
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var refused domain.InvalidConfiguration
	if err := <-done; !errors.As(err, &refused) || refused.Errors[0] != (domain.FieldError{Field: "template", Rule: "unknown"}) {
		t.Errorf("erro %v, quer template unknown", err)
	}
}

func TestAnEventReadsTheFlowsOfItsNameWithTheCurrentVersionOfTheirTemplateAndTheirGroups(t *testing.T) {
	flows, templates, _, _ := flowsOn(t)
	ctx := context.Background()
	for _, f := range []string{"receipts", "audit"} {
		flow, entry := flowCreation(f, "vip", "staff")
		if _, err := flows.CreateFlow(ctx, flow, entry); err != nil {
			t.Fatal(err)
		}
	}
	other, entry := flowCreation("other")
	other.Event = "user.created"
	if _, err := flows.CreateFlow(ctx, other, entry); err != nil {
		t.Fatal(err)
	}
	tpl, tplEntry := templateWrite("receipt", "<p>{{.data.order_id}}</p>", "update")
	tpl.Required = []string{"data.order_id"}
	if _, err := templates.UpdateTemplate(ctx, tpl, tplEntry); err != nil {
		t.Fatal(err)
	}

	got, err := flows.EventFlows(ctx, "acme", "order.paid")

	if err != nil || len(got) != 2 || got[0].Key != "audit" || got[1].Key != "receipts" || got[0].ID == got[1].ID || got[0].ID == 0 {
		t.Fatalf("Flows %+v (%v), quer audit e receipts, cada um com o seu id", got, err)
	}
	if f := got[1]; f.Template != (domain.TemplateRef{Key: "receipt", Version: 2}) || !slices.Equal(f.Required, []string{"data.order_id"}) ||
		!slices.Equal(f.Groups, []string{"staff", "vip"}) {
		t.Errorf("receipts %+v, quer a versão 2 de receipt com o required e os Groups em ordem", f)
	}
	if none, err := flows.EventFlows(ctx, "globex", "order.paid"); err != nil || len(none) != 0 {
		t.Errorf("Flows de globex %+v (%v), quer nenhum", none, err)
	}
}

func TestALotFindsItsFlowByIncarnationUntilItIsDeleted(t *testing.T) {
	flows, _, _, _ := flowsOn(t)
	ctx := context.Background()
	flow, entry := flowCreation("receipts")
	if _, err := flows.CreateFlow(ctx, flow, entry); err != nil {
		t.Fatal(err)
	}
	triggered, err := flows.EventFlows(ctx, "acme", "order.paid")
	if err != nil || len(triggered) != 1 {
		t.Fatalf("Flows %+v (%v)", triggered, err)
	}
	id := triggered[0].ID

	live, err := flows.FlowExists(ctx, "acme", id)
	elsewhere, _ := flows.FlowExists(ctx, "globex", id)
	if err != nil || !live || elsewhere {
		t.Errorf("existe %v em acme (%v) e %v em globex, quer só em acme", live, err, elsewhere)
	}
	if err := flows.DeleteFlow(ctx, "acme", "receipts", flowEntry("delete", "receipts")); err != nil {
		t.Fatal(err)
	}
	if _, err := flows.CreateFlow(ctx, flow, entry); err != nil { // the same key, another incarnation
		t.Fatal(err)
	}
	if live, err := flows.FlowExists(ctx, "acme", id); err != nil || live {
		t.Errorf("existe %v (%v) depois do DELETE, quer não: o Flow recriado tem outro id", live, err)
	}
}
