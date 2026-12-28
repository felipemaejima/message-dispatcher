package postgres

import (
	"context"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

const (
	instanceActor = "00000000-0000-0000-0000-000000000001"
	projectActor  = "00000000-0000-0000-0000-000000000002"
)

func TestIntegratedSystemReadsTheAuditOfItsProjectNewestFirstAndNarrowed(t *testing.T) {
	pool := migratedPool(t)
	audit := NewAuditLog(pool)
	ctx := context.Background()
	at := func(minute int) time.Time { return time.Date(2026, 1, 2, 3, minute, 0, 0, time.UTC) }
	// ids follow the insert order: 2 and 3 share an occurred_at, 4 is globex's
	if _, err := pool.Exec(ctx, `INSERT INTO projects (slug) VALUES ('acme'), ('globex');
		INSERT INTO audit_log (project, occurred_at, actor_type, actor_id, action, resource_type, resource_id, before, after) VALUES
		('acme',   '2026-01-02T03:04:00Z', 'instance_key', '`+instanceActor+`', 'create', 'project',     'acme',   NULL,          '{"slug": "acme"}'),
		('acme',   '2026-01-02T03:05:00Z', 'project_key',  '`+projectActor+`',  'create', 'project_key', 'k1',     NULL,          '{"id": "k1"}'),
		('acme',   '2026-01-02T03:05:00Z', 'project_key',  '`+projectActor+`',  'revoke', 'project_key', 'k1',     '{"id": "k1"}', '{"id": "k1", "revoked_at": "x"}'),
		('globex', '2026-01-02T03:05:00Z', 'instance_key', '`+instanceActor+`', 'create', 'project',     'globex', NULL,          '{"slug": "globex"}'),
		('acme',   '2026-01-02T03:06:00Z', 'instance_key', '`+instanceActor+`', 'create', 'project_key', 'k2',     NULL,          '{"id": "k2"}')`); err != nil {
		t.Fatalf("erro semeando o audit_log: %v", err)
	}
	acme := ports.AuditFilter{Project: "acme", From: at(0), To: at(59), After: ports.AuditPosition{OccurredAt: at(59), ID: math.MaxInt64}}
	list := func(f ports.AuditFilter, limit int) []domain.AuditItem {
		t.Helper()
		items, err := audit.ListAuditEntries(ctx, f, limit)
		if err != nil {
			t.Fatalf("erro listando %+v: %v", f, err)
		}
		return items
	}
	ids := func(items []domain.AuditItem) []int64 {
		out := []int64{}
		for _, i := range items {
			out = append(out, i.ID)
		}
		return out
	}
	with := func(change func(*ports.AuditFilter)) ports.AuditFilter { f := acme; change(&f); return f }

	all := list(acme, 10)
	if got := ids(all); !slices.Equal(got, []int64{5, 3, 2, 1}) {
		t.Fatalf("listou %v, quer [5 3 2 1]", got)
	}
	first := all[3]
	if !first.OccurredAt.Equal(at(4)) || first.Actor != (domain.Actor{Type: "instance_key", ID: instanceActor}) || first.Action != "create" ||
		first.ResourceType != "project" || first.ResourceID != "acme" || first.Before != nil || string(first.After) != `{"slug": "acme"}` {
		t.Errorf("linha 1 %+v (before %s, after %s), quer a criação do acme com before NULL", first, first.Before, first.After)
	}
	if string(all[1].Before) != `{"id": "k1"}` {
		t.Errorf("before da revogação %s, quer o JSON gravado", all[1].Before)
	}

	for name, c := range map[string]struct {
		filter ports.AuditFilter
		limit  int
		want   []int64
	}{
		"primeira página":                 {acme, 2, []int64{5, 3}},
		"depois do empate em occurred_at": {with(func(f *ports.AuditFilter) { f.After = ports.AuditPosition{OccurredAt: at(5), ID: 3} }), 2, []int64{2, 1}},
		"id 0 é só uma posição":           {with(func(f *ports.AuditFilter) { f.After = ports.AuditPosition{OccurredAt: at(5), ID: 0} }), 10, []int64{1}},
		"from inclusivo, to exclusivo":    {with(func(f *ports.AuditFilter) { f.From, f.To = at(5), at(6) }), 10, []int64{3, 2}},
		"resource_type":                   {with(func(f *ports.AuditFilter) { f.ResourceType = "project_key" }), 10, []int64{5, 3, 2}},
		"resource_id":                     {with(func(f *ports.AuditFilter) { f.ResourceID = "k1" }), 10, []int64{3, 2}},
		"actor_id":                        {with(func(f *ports.AuditFilter) { f.ActorID = projectActor }), 10, []int64{3, 2}},
		"actor_id que não é UUID":         {with(func(f *ports.AuditFilter) { f.ActorID = "not-a-uuid" }), 10, []int64{}},
		"resource_type com NUL":           {with(func(f *ports.AuditFilter) { f.ResourceType = "project\x00" }), 10, []int64{}},
		"resource_id em UTF-8 inválido":   {with(func(f *ports.AuditFilter) { f.ResourceID = "k1\xff" }), 10, []int64{}},
		"outro Project":                   {with(func(f *ports.AuditFilter) { f.Project = "globex" }), 10, []int64{4}},
	} {
		if got := ids(list(c.filter, c.limit)); !slices.Equal(got, c.want) {
			t.Errorf("%s: listou %v, quer %v", name, got, c.want)
		}
	}
}
