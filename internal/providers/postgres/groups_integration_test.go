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

// groupsOn returns the Groups adapter on a fresh database with the Projects
// acme and globex, the acme Group vip and the acme Recipients externalIDs.
func groupsOn(t *testing.T, externalIDs ...string) (*Groups, *Recipients, *pgxpool.Pool) {
	t.Helper()
	recipients, pool := recipientsOn(t)
	created(t, recipients, "acme", externalIDs...)
	groups := NewGroups(pool)
	g, entry := groupCreation("acme", "vip")
	if err := groups.CreateGroup(context.Background(), g, entry); err != nil {
		t.Fatalf("erro criando o Group: %v", err)
	}
	return groups, recipients, pool
}

// groupCreation is the Group key of project and the audit entry the application would make for it.
func groupCreation(project, key string) (domain.Group, domain.AuditEntry) {
	g := domain.Group{Project: project, Key: key, CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)}
	return g, domain.AuditEntry{Project: project, Actor: recipientActor, Action: "create", ResourceType: "group", ResourceID: key, After: g, OccurredAt: g.CreatedAt}
}

// membersEntry is the audit entry the application hands AddMembers or RemoveMembers.
func membersEntry(action string) domain.AuditEntry {
	return domain.AuditEntry{Project: "acme", Actor: recipientActor, Action: action, ResourceType: "group", ResourceID: "vip", OccurredAt: time.Now()}
}

// membersOf lists every member of the acme Group vip.
func membersOf(t *testing.T, groups *Groups) []string {
	t.Helper()
	ids, err := groups.ListMembers(context.Background(), "acme", "vip", "", 1000)
	if err != nil {
		t.Fatalf("erro listando os membros: %v", err)
	}
	return ids
}

func TestGroupAndItsAuditRowAreStoredTogetherOrNeitherAndATakenKeyIsAlreadyExists(t *testing.T) {
	groups, _, pool := groupsOn(t)
	ctx := context.Background()
	g, entry := groupCreation("acme", "other")
	refused := entry
	refused.Actor.Type = "robot"

	if err := groups.CreateGroup(ctx, g, refused); err == nil {
		t.Fatal("criou com uma linha de auditoria recusada")
	}
	if _, err := groups.Group(ctx, "acme", "other"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("leu o Group (%v), quer ports.ErrNotFound: a escrita voltou atrás", err)
	}
	if err := groups.CreateGroup(ctx, g, entry); err != nil {
		t.Fatalf("erro criando: %v", err)
	}
	if err := groups.CreateGroup(ctx, g, entry); !errors.Is(err, ports.ErrAlreadyExists) {
		t.Errorf("key repetida: erro %v, quer ports.ErrAlreadyExists", err)
	}
	if got, err := groups.Group(ctx, "acme", "other"); err != nil || got.Project != "acme" || got.Key != "other" || !got.CreatedAt.Equal(g.CreatedAt) {
		t.Errorf("leu %+v (%v), quer %+v", got, err, g)
	}
	if list, err := groups.ListGroups(ctx, "acme", "", 10); err != nil || len(list) != 2 || list[0].Key != "other" || list[1].Key != "vip" {
		t.Errorf("listou %+v (%v), quer other e vip", list, err)
	}
	want := `acme|project_key|00000000-0000-0000-0000-000000000004|create|group|other|NULL|{"key": "other", "created_at": "2026-01-02T03:04:05.123456Z"}|t`
	if rows := auditRows(t, pool); len(rows) != 2 || rows[1] != want {
		t.Errorf("audit_log %q, quer a criação do vip e %q", rows, want)
	}
}

func TestIntegratedSystemChangingMembersWritesThemAndOneAuditRowOfTheChangedTogetherOrNeither(t *testing.T) {
	groups, _, pool := groupsOn(t, "u1", "u2", "u3")
	ctx := context.Background()
	refused := membersEntry("add_members")
	refused.Actor.Type = "robot"

	if err := groups.AddMembers(ctx, "acme", "vip", []string{"u2", "u1"}, refused); err == nil {
		t.Fatal("adicionou com uma linha de auditoria recusada")
	}
	if got := membersOf(t, groups); len(got) != 0 {
		t.Errorf("membros %v, quer nenhum: a escrita voltou atrás", got)
	}

	if err := groups.AddMembers(ctx, "acme", "vip", []string{"u2", "u1"}, membersEntry("add_members")); err != nil {
		t.Fatalf("erro adicionando: %v", err)
	}
	if err := groups.AddMembers(ctx, "acme", "vip", []string{"u3", "u1", "u2"}, membersEntry("add_members")); err != nil {
		t.Fatalf("erro adicionando: %v", err)
	}
	if err := groups.AddMembers(ctx, "acme", "vip", []string{"u1"}, membersEntry("add_members")); err != nil {
		t.Fatalf("erro repetindo: %v", err)
	}
	if err := groups.RemoveMembers(ctx, "acme", "vip", []string{"u3", "u1"}, membersEntry("remove_members")); err != nil {
		t.Fatalf("erro removendo: %v", err)
	}
	if err := groups.RemoveMembers(ctx, "acme", "vip", []string{"u3"}, membersEntry("remove_members")); err != nil {
		t.Fatalf("erro removendo quem não é membro: %v", err)
	}

	if got := membersOf(t, groups); !slices.Equal(got, []string{"u2"}) {
		t.Errorf("membros %v, quer [u2]", got)
	}
	prefix := "acme|project_key|00000000-0000-0000-0000-000000000004|"
	want := []string{
		prefix + `add_members|group|vip|NULL|{"external_ids": ["u1", "u2"]}`,
		prefix + `add_members|group|vip|NULL|{"external_ids": ["u3"]}`,
		prefix + `remove_members|group|vip|{"external_ids": ["u1", "u3"]}`,
	}
	if rows := auditRows(t, pool); len(rows) != 7 || !slices.Equal(rows[4:], want) {
		t.Errorf("audit_log %q, quer as criações e %q", rows, want)
	}
}

func TestIntegratedSystemDeletingAGroupRecreatedSinceItsReadAuditsTheGroupItDeleted(t *testing.T) {
	groups, _, pool := groupsOn(t)
	ctx := context.Background()
	read, err := groups.Group(ctx, "acme", "vip") // the DELETE's read, before another DELETE and a recreation
	if err != nil {
		t.Fatal(err)
	}
	if err := groups.DeleteGroup(ctx, "acme", "vip", membersEntry("delete")); err != nil {
		t.Fatal(err)
	}
	recreated, entry := groupCreation("acme", "vip")
	recreated.CreatedAt = recreated.CreatedAt.Add(time.Hour)
	entry.After, entry.OccurredAt = recreated, recreated.CreatedAt
	if err := groups.CreateGroup(ctx, recreated, entry); err != nil {
		t.Fatal(err)
	}

	gone := membersEntry("delete")
	gone.Before = read
	if err := groups.DeleteGroup(ctx, "acme", "vip", gone); err != nil {
		t.Fatalf("erro apagando: %v", err)
	}

	rows, err := pool.Query(ctx, `SELECT coalesce(before::text, 'NULL') FROM audit_log WHERE action = 'delete' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	before, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{`{"key": "vip", "created_at": "2026-01-02T03:04:05.123456Z"}`, `{"key": "vip", "created_at": "2026-01-02T04:04:05.123456Z"}`}; !slices.Equal(before, want) {
		t.Errorf("befores %q, quer %q: cada um o Group que apagou", before, want)
	}
}

func TestIntegratedSystemNamingUnregisteredMembersGetsThemInByteOrderAndNothingWritten(t *testing.T) {
	groups, _, pool := groupsOn(t, "u1", "U2")
	ctx := context.Background()
	if err := groups.AddMembers(ctx, "acme", "vip", []string{"u1"}, membersEntry("add_members")); err != nil {
		t.Fatal(err)
	}
	created(t, NewRecipients(pool), "globex", "zz")

	for _, change := range []func(context.Context, string, string, []string, domain.AuditEntry) error{groups.AddMembers, groups.RemoveMembers} {
		err := change(ctx, "acme", "vip", []string{"zz", "u1", "U2", "a/b", "U1"}, membersEntry("add_members"))

		var unknown ports.UnknownRecipients
		if !errors.As(err, &unknown) || !slices.Equal(unknown.Missing, []string{"U1", "a/b", "zz"}) {
			t.Errorf("erro %v, quer ports.UnknownRecipients com U1, a/b e zz", err)
		}
		if got := membersOf(t, groups); !slices.Equal(got, []string{"u1"}) || len(auditRows(t, pool)) != 5 {
			t.Errorf("membros %v e %d linhas, quer [u1] e nada gravado", got, len(auditRows(t, pool)))
		}
	}
	if err := groups.AddMembers(ctx, "globex", "vip", []string{"zz"}, membersEntry("add_members")); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("Group de outro Project: erro %v, quer ports.ErrNotFound", err)
	}
}

func TestDeletingARecipientOrAGroupTakesItsMembershipsWithIt(t *testing.T) {
	groups, recipients, pool := groupsOn(t, "u1", "u2")
	ctx := context.Background()
	g, entry := groupCreation("acme", "other")
	if err := groups.CreateGroup(ctx, g, entry); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"vip", "other"} {
		if err := groups.AddMembers(ctx, "acme", key, []string{"u1", "u2"}, membersEntry("add_members")); err != nil {
			t.Fatal(err)
		}
	}
	audited := len(auditRows(t, pool))

	if err := recipients.DeleteRecipient(ctx, "acme", "u1", domain.AuditEntry{Project: "acme", Actor: recipientActor, Action: "delete",
		ResourceType: "recipient", ResourceID: "u1", OccurredAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := membersOf(t, groups); !slices.Equal(got, []string{"u2"}) {
		t.Errorf("membros do vip %v, quer [u2]: u1 saiu com o Recipient", got)
	}
	if err := groups.DeleteGroup(ctx, "acme", "vip", membersEntry("delete")); err != nil {
		t.Fatal(err)
	}
	if err := groups.DeleteGroup(ctx, "acme", "vip", membersEntry("delete")); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("apagando de novo: erro %v, quer ports.ErrNotFound", err)
	}

	var left []string
	rows, _ := pool.Query(ctx, `SELECT group_key || '/' || external_id FROM group_members ORDER BY 1`)
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		left = append(left, s)
	}
	if !slices.Equal(left, []string{"other/u2"}) {
		t.Errorf("group_members %v, quer só other/u2", left)
	}
	if n := len(auditRows(t, pool)); n != audited+2 {
		t.Errorf("%d linhas, quer %d: só a do Recipient e a do Group, nenhuma da cascata", n, audited+2)
	}
}

func TestARecipientDeletedInTheMiddleOfAddingMembersLeavesNoOrphanMember(t *testing.T) {
	groups, _, pool := groupsOn(t, "u1", "u2")
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM recipients WHERE project = 'acme' AND external_id = 'u2'`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() {
		done <- groups.AddMembers(ctx, "acme", "vip", []string{"u1", "u2"}, membersEntry("add_members"))
	}()
	select {
	case err := <-done:
		t.Fatalf("AddMembers terminou (%v) sem esperar o DELETE em curso", err)
	case <-time.After(300 * time.Millisecond): // waiting on u2's row lock
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var unknown ports.UnknownRecipients
	if err := <-done; !errors.As(err, &unknown) || !slices.Equal(unknown.Missing, []string{"u2"}) {
		t.Errorf("erro %v, quer ports.UnknownRecipients com u2", err)
	}
	if got := membersOf(t, groups); len(got) != 0 {
		t.Errorf("membros %v, quer nenhum", got)
	}
}

func TestTheAudienceOfAFlowDedupsMembersOfTwoGroupsInByteOrderFromOneSnapshot(t *testing.T) {
	groups, _, _ := groupsOn(t, "b", "a", "B", "é", "c", "x", "d")
	ctx := context.Background()
	g, entry := groupCreation("acme", "staff")
	if err := groups.CreateGroup(ctx, g, entry); err != nil {
		t.Fatal(err)
	}
	if err := groups.AddMembers(ctx, "acme", "vip", []string{"a", "b", "B"}, membersEntry("add_members")); err != nil {
		t.Fatal(err)
	}
	if err := groups.AddMembers(ctx, "acme", "staff", []string{"b", "c", "é", "x"}, membersEntry("add_members")); err != nil {
		t.Fatal(err)
	}

	var pages [][]string
	err := groups.Audience(ctx, "acme", []string{"vip", "staff"}, []string{"x"}, 2, func(ids []string) error {
		if len(pages) == 0 { // d joins between two pages of the same snapshot
			if err := groups.AddMembers(ctx, "acme", "vip", []string{"d"}, membersEntry("add_members")); err != nil {
				t.Fatal(err)
			}
		}
		pages = append(pages, ids)
		return nil
	})

	want := [][]string{{"B", "a"}, {"b", "c"}, {"é"}}
	if err != nil || !slices.EqualFunc(pages, want, slices.Equal) {
		t.Errorf("páginas %q (%v), quer %q: sem repetir b, sem x, sem o d que entrou no meio", pages, err, want)
	}
	if err := groups.Audience(ctx, "acme", []string{"vip"}, nil, 10, func(ids []string) error {
		pages = append(pages, ids)
		return nil
	}); err != nil || !slices.Equal(pages[len(pages)-1], []string{"B", "a", "b", "d"}) {
		t.Errorf("página sem exclusão %q (%v), quer o vip inteiro com o d", pages[len(pages)-1], err)
	}
}

func TestTheAudienceStopsAtThePagesErrorAndHandsItBack(t *testing.T) {
	groups, _, _ := groupsOn(t, "a", "b")
	ctx := context.Background()
	if err := groups.AddMembers(ctx, "acme", "vip", []string{"a", "b"}, membersEntry("add_members")); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("broker refused")
	calls := 0

	err := groups.Audience(ctx, "acme", []string{"vip"}, nil, 1, func([]string) error { calls++; return refused })

	if !errors.Is(err, refused) || calls != 1 {
		t.Errorf("erro %v depois de %d páginas, quer o da página depois de 1", err, calls)
	}
}
