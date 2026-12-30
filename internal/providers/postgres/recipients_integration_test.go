package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/jackc/pgx/v5/pgxpool"
)

// recipientsOn returns the Recipients adapter on a fresh database with the
// Projects acme and globex.
func recipientsOn(t *testing.T) (*Recipients, *pgxpool.Pool) {
	t.Helper()
	pool := migratedPool(t)
	if _, err := pool.Exec(context.Background(), `INSERT INTO projects (slug) VALUES ('acme'), ('globex')`); err != nil {
		t.Fatalf("erro criando os Projects: %v", err)
	}
	return NewRecipients(pool), pool
}

var recipientActor = domain.Actor{Type: "project_key", ID: "00000000-0000-0000-0000-000000000004"}

// recipientCreation is the Recipient externalID of project and the audit entry
// the application would make for it.
func recipientCreation(project, externalID string) (domain.RegisteredRecipient, domain.AuditEntry) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	r := domain.RegisteredRecipient{Project: project, ExternalID: externalID, Addresses: map[string]string{"email": "a@b.com", "phone": "+55"},
		Attributes: map[string]any{"plan": "free"}, CreatedAt: at, UpdatedAt: at}
	return r, domain.AuditEntry{Project: project, Actor: recipientActor, Action: "create", ResourceType: "recipient",
		ResourceID: externalID, After: r, OccurredAt: at}
}

// created stores the Recipients externalIDs of project, failing on any error.
func created(t *testing.T, recipients *Recipients, project string, externalIDs ...string) {
	t.Helper()
	for _, id := range externalIDs {
		r, entry := recipientCreation(project, id)
		if err := recipients.CreateRecipient(context.Background(), r, entry); err != nil {
			t.Fatalf("erro criando %s/%s: %v", project, id, err)
		}
	}
}

// patchEntry is the audit entry the application hands PatchRecipient.
func patchEntry(project, externalID string, at time.Time) domain.AuditEntry {
	return domain.AuditEntry{Project: project, Actor: recipientActor, Action: "update", ResourceType: "recipient", ResourceID: externalID, OccurredAt: at}
}

func TestRecipientAndItsAuditRowAreStoredTogetherOrNeitherAndATakenExternalIDIsAlreadyExists(t *testing.T) {
	recipients, pool := recipientsOn(t)
	ctx := context.Background()
	r, entry := recipientCreation("acme", "a/b")
	refused := entry
	refused.Actor.Type = "robot" // the audit_log check refuses it, after the Recipient insert went through

	if err := recipients.CreateRecipient(ctx, r, refused); err == nil {
		t.Fatal("criou com uma linha de auditoria recusada")
	}
	if _, err := recipients.Recipient(ctx, "acme", "a/b"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("leu o Recipient (%v), quer ports.ErrNotFound: a escrita voltou atrás", err)
	}

	if err := recipients.CreateRecipient(ctx, r, entry); err != nil {
		t.Fatalf("erro criando: %v", err)
	}
	if err := recipients.CreateRecipient(ctx, r, entry); !errors.Is(err, ports.ErrAlreadyExists) {
		t.Errorf("external_id repetido: erro %v, quer ports.ErrAlreadyExists", err)
	}
	got, err := recipients.Recipient(ctx, "acme", "a/b")
	if err != nil || got.Project != "acme" || got.Addresses["phone"] != "+55" || got.Attributes["plan"] != "free" || !got.CreatedAt.Equal(r.CreatedAt) {
		t.Errorf("leu %+v (%v), quer o Recipient gravado", got, err)
	}
	want := []string{`acme|project_key|00000000-0000-0000-0000-000000000004|create|recipient|a/b|NULL|` +
		`{"addresses": {"email": "a@b.com", "phone": "+55"}, "attributes": {"plan": "free"}, "created_at": "2026-01-02T03:04:05.123456Z", ` +
		`"updated_at": "2026-01-02T03:04:05.123456Z", "external_id": "a/b"}|t`}
	if got := auditRows(t, pool); !slices.Equal(got, want) {
		t.Errorf("audit_log %q, quer %q", got, want)
	}
}

func TestRecipientExternalIDWithAC1ControlCharacterIsRefusedByTheTable(t *testing.T) {
	recipients, _ := recipientsOn(t)
	r, entry := recipientCreation("acme", "u\u0085")

	if err := recipients.CreateRecipient(context.Background(), r, entry); err == nil {
		t.Error("a tabela aceitou um external_id com U+0085")
	}
}

func TestIntegratedSystemPatchingARecipientWritesItAndItsAuditRowTogetherOrNeither(t *testing.T) {
	recipients, pool := recipientsOn(t)
	ctx := context.Background()
	created(t, recipients, "acme", "u1")
	at := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	phoneOut := map[string]any{"phone": nil}
	plan := map[string]any{"plan": "pro"}
	patch := domain.RecipientPatch{Addresses: &phoneOut, Attributes: &plan}
	refused := patchEntry("acme", "u1", at)
	refused.Actor.Type = "robot"

	if _, err := recipients.PatchRecipient(ctx, "acme", "u1", patch, refused); err == nil {
		t.Fatal("alterou com uma linha de auditoria recusada")
	}
	if got, _ := recipients.Recipient(ctx, "acme", "u1"); got.Addresses["phone"] != "+55" || got.Attributes["plan"] != "free" {
		t.Errorf("leu %+v, quer o Recipient como era: o UPDATE voltou atrás", got)
	}

	got, err := recipients.PatchRecipient(ctx, "acme", "u1", patch, patchEntry("acme", "u1", at))

	if err != nil || len(got.Addresses) != 1 || got.Addresses["email"] != "a@b.com" || got.Attributes["plan"] != "pro" || !got.UpdatedAt.Equal(at) {
		t.Fatalf("devolveu %+v (%v), quer sem phone, com plan pro e updated_at do pedido", got, err)
	}
	if read, _ := recipients.Recipient(ctx, "acme", "u1"); read.Addresses["phone"] != "" || !read.UpdatedAt.Equal(at) {
		t.Errorf("leu %+v, quer o resultado gravado", read)
	}
	rows := auditRows(t, pool)
	want := `acme|project_key|00000000-0000-0000-0000-000000000004|update|recipient|u1|` +
		`{"addresses": {"email": "a@b.com", "phone": "+55"}, "attributes": {"plan": "free"}, "created_at": "2026-01-02T03:04:05.123456Z", "updated_at": "2026-01-02T03:04:05.123456Z", "external_id": "u1"}|` +
		`{"addresses": {"email": "a@b.com"}, "attributes": {"plan": "pro"}, "created_at": "2026-01-02T03:04:05.123456Z", "updated_at": "2026-01-03T00:00:00Z", "external_id": "u1"}|f`
	if len(rows) != 2 || rows[1] != want {
		t.Errorf("audit_log %q, quer a criação e %q", rows, want)
	}

	if _, err := recipients.PatchRecipient(ctx, "acme", "u1", patch, patchEntry("acme", "u1", at.Add(time.Hour))); err != nil {
		t.Fatalf("erro repetindo: %v", err)
	}
	if read, _ := recipients.Recipient(ctx, "acme", "u1"); !read.UpdatedAt.Equal(at) || len(auditRows(t, pool)) != 2 {
		t.Errorf("repetido: updated_at %v e %d linhas, quer nada gravado", read.UpdatedAt, len(auditRows(t, pool)))
	}
	if _, err := recipients.PatchRecipient(ctx, "globex", "u1", patch, patchEntry("globex", "u1", at)); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("Recipient de outro Project: erro %v, quer ports.ErrNotFound", err)
	}
}

func TestTwoPatchesOnARecipientAtOnceLoseNeitherWrite(t *testing.T) {
	recipients, _ := recipientsOn(t)
	ctx := context.Background()
	created(t, recipients, "acme", "u1")
	var wg sync.WaitGroup
	errs := make([]error, 20)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			attributes := map[string]any{string(rune('a' + i)): true}
			_, errs[i] = recipients.PatchRecipient(ctx, "acme", "u1", domain.RecipientPatch{Attributes: &attributes},
				patchEntry("acme", "u1", time.Now().UTC().Truncate(time.Microsecond)))
		}()
	}
	wg.Wait()

	got, _ := recipients.Recipient(ctx, "acme", "u1")
	if err := errors.Join(errs...); err != nil || len(got.Attributes) != 21 {
		t.Errorf("attributes %v (%v), quer o plan e as 20 chaves", got.Attributes, err)
	}
}

func TestIntegratedSystemListsItsProjectsRecipientsByExternalIDInByteOrder(t *testing.T) {
	recipients, _ := recipientsOn(t)
	created(t, recipients, "acme", "u2", "u1", "U1", "u10", "é", "a/b")
	created(t, recipients, "globex", "b")

	ids := func(after string, limit int) []string {
		t.Helper()
		listed, err := recipients.ListRecipients(context.Background(), "acme", after, limit)
		if err != nil {
			t.Fatalf("erro listando: %v", err)
		}
		var out []string
		for _, r := range listed {
			out = append(out, r.ExternalID)
		}
		return out
	}

	if got, want := ids("", 10), []string{"U1", "a/b", "u1", "u10", "u2", "é"}; !slices.Equal(got, want) {
		t.Errorf("listou %v, quer %v", got, want)
	}
	if got, want := ids("u1", 2), []string{"u10", "u2"}; !slices.Equal(got, want) {
		t.Errorf("depois de u1, listou %v, quer %v", got, want)
	}
}

func TestIntegratedSystemPatchingOneAttributeKeepsEveryDigitOfTheOthers(t *testing.T) {
	recipients, _ := recipientsOn(t)
	ctx := context.Background()
	r, entry := recipientCreation("acme", "u1")
	r.Attributes = map[string]any{"crm_id": json.Number("12345678901234567890"), "score": json.Number("1.50")}
	if err := recipients.CreateRecipient(ctx, r, entry); err != nil {
		t.Fatal(err)
	}
	plan := map[string]any{"plan": "pro"}

	got, err := recipients.PatchRecipient(ctx, "acme", "u1", domain.RecipientPatch{Attributes: &plan}, patchEntry("acme", "u1", time.Now().UTC()))

	if b, _ := json.Marshal(got.Attributes); err != nil || string(b) != `{"crm_id":12345678901234567890,"plan":"pro","score":1.50}` {
		t.Errorf("attributes %s (%v), quer crm_id e score como gravados", b, err)
	}
}

func TestIntegratedSystemDeletingARecipientFreesItsExternalIDAndWritesItsAuditRow(t *testing.T) {
	recipients, pool := recipientsOn(t)
	ctx := context.Background()
	created(t, recipients, "acme", "u1")
	gone := domain.AuditEntry{Project: "acme", Actor: recipientActor, Action: "delete", ResourceType: "recipient", ResourceID: "u1",
		Before: map[string]string{"external_id": "u1"}, OccurredAt: time.Now()}

	if err := recipients.DeleteRecipient(ctx, "globex", "u1", gone); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("de outro Project: erro %v, quer ports.ErrNotFound", err)
	}
	if err := recipients.DeleteRecipient(ctx, "acme", "u1", gone); err != nil {
		t.Fatalf("erro apagando: %v", err)
	}

	if _, err := recipients.Recipient(ctx, "acme", "u1"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("leu depois de apagar (%v), quer ports.ErrNotFound", err)
	}
	if rows := auditRows(t, pool); len(rows) != 2 {
		t.Errorf("audit_log %q, quer a criação e a exclusão", rows)
	}
	created(t, recipients, "acme", "u1")
}

func TestIntegratedSystemRepeatingAPatchWhoseNumberJSONBNormalizesWritesOnce(t *testing.T) {
	recipients, pool := recipientsOn(t)
	ctx := context.Background()
	created(t, recipients, "acme", "u1")
	n := map[string]any{"n": json.Number("1e2")}
	patch := domain.RecipientPatch{Attributes: &n}

	first, err := recipients.PatchRecipient(ctx, "acme", "u1", patch, patchEntry("acme", "u1", time.Now().UTC()))
	if err != nil || first.Attributes["n"] != json.Number("100") {
		t.Fatalf("devolveu %v (%v), quer n 100, a forma gravada", first.Attributes, err)
	}
	again, err := recipients.PatchRecipient(ctx, "acme", "u1", patch, patchEntry("acme", "u1", time.Now().UTC().Add(time.Hour)))

	if err != nil || !again.UpdatedAt.Equal(first.UpdatedAt) || len(auditRows(t, pool)) != 2 {
		t.Errorf("repetido: %+v (%v), %d linhas; quer o mesmo Recipient e só a criação e uma update", again, err, len(auditRows(t, pool)))
	}
}

func TestIntegratedSystemSendingAttributesJSONBCannotStoreGetsTheFieldErrorAndNothingWritten(t *testing.T) {
	recipients, pool := recipientsOn(t)
	ctx := context.Background()
	created(t, recipients, "acme", "u1")
	for attributes, rule := range map[string]string{`{"a": ["x\u0000"]}`: "nul", `{"a\u0000": 1}`: "nul", `{"n": 1e999999}`: "range",
		`{"n": 0.` + strings.Repeat("1", 20000) + `}`: "range"} {
		var decoded map[string]any
		dec := json.NewDecoder(strings.NewReader(attributes))
		dec.UseNumber()
		if err := dec.Decode(&decoded); err != nil {
			t.Fatal(err)
		}
		want := domain.FieldErrors{{Field: "attributes", Rule: rule}}
		r, entry := recipientCreation("acme", "u2")
		r.Attributes = decoded

		createErr := recipients.CreateRecipient(ctx, r, entry)
		_, patchErr := recipients.PatchRecipient(ctx, "acme", "u1", domain.RecipientPatch{Attributes: &decoded}, patchEntry("acme", "u1", time.Now().UTC()))

		for _, err := range []error{createErr, patchErr} {
			var got domain.FieldErrors
			if !errors.As(err, &got) || !slices.Equal(got, want) {
				t.Errorf("%.30s: erro %v, quer %v", attributes, err, want)
			}
		}
	}
	if rows := auditRows(t, pool); len(rows) != 1 {
		t.Errorf("audit_log %q, quer só a criação de u1", rows)
	}
}
