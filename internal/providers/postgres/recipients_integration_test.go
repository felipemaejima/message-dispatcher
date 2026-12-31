package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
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
		if _, err := recipients.CreateRecipient(context.Background(), r, entry); err != nil {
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

	if _, err := recipients.CreateRecipient(ctx, r, refused); err == nil {
		t.Fatal("criou com uma linha de auditoria recusada")
	}
	if _, err := recipients.Recipient(ctx, "acme", "a/b"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("leu o Recipient (%v), quer ports.ErrNotFound: a escrita voltou atrás", err)
	}

	if _, err := recipients.CreateRecipient(ctx, r, entry); err != nil {
		t.Fatalf("erro criando: %v", err)
	}
	if _, err := recipients.CreateRecipient(ctx, r, entry); !errors.Is(err, ports.ErrAlreadyExists) {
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

	if _, err := recipients.CreateRecipient(context.Background(), r, entry); err == nil {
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
	if _, err := recipients.CreateRecipient(ctx, r, entry); err != nil {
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
		OccurredAt: time.Now()} // no Before: the adapter fills it with the row it deleted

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
	var before map[string]any
	if err := pool.QueryRow(ctx, `SELECT before FROM audit_log WHERE action = 'delete'`).Scan(&before); err != nil ||
		before["external_id"] != "u1" || before["addresses"].(map[string]any)["phone"] != "+55" || before["attributes"].(map[string]any)["plan"] != "free" {
		t.Errorf("before %v (%v), quer o Recipient como estava ao ser apagado", before, err)
	}
	created(t, recipients, "acme", "u1")
}

func TestIntegratedSystemCreatingARecipientGetsItBackAsStored(t *testing.T) {
	recipients, _ := recipientsOn(t)
	r, entry := recipientCreation("acme", "u1")
	r.Attributes = map[string]any{"n": json.Number("1e2")}

	got, err := recipients.CreateRecipient(context.Background(), r, entry)

	if err != nil || got.Attributes["n"] != json.Number("100") || got.ExternalID != "u1" || !got.CreatedAt.Equal(r.CreatedAt) {
		t.Errorf("criou %+v (%v), quer o Recipient como o jsonb o grava, 1e2 como 100", got, err)
	}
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

		_, createErr := recipients.CreateRecipient(ctx, r, entry)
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

func TestSavesAndAPatchOnTheSameRecipientsAtOnceLoseNoWriteAndNeverDeadlock(t *testing.T) {
	recipients, _ := recipientsOn(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	created(t, recipients, "acme", "u1")
	ids := []string{"u5", "u1", "u4", "u2", "u3"} // u2 to u5 created by the saves themselves
	var wg sync.WaitGroup
	errs := make([]error, 20)
	for i := range errs {
		wg.Go(func() {
			label := "l" + string(rune('a'+i))
			if i%4 == 0 { // a PATCH on u1, between the saves
				attributes := map[string]any{label: true}
				_, errs[i] = recipients.PatchRecipient(ctx, "acme", "u1", domain.RecipientPatch{Attributes: &attributes},
					patchEntry("acme", "u1", time.Now().UTC().Truncate(time.Microsecond)))
				return
			}
			patches := map[string]domain.RecipientPatch{}
			for _, id := range ids {
				addresses := map[string]any{label: id + "@" + label}
				patches[id] = domain.RecipientPatch{Addresses: &addresses}
			}
			errs[i] = recipients.SaveRecipients(ctx, "acme", patches, time.Now().UTC().Truncate(time.Microsecond))
		})
	}
	wg.Wait()

	if err := errors.Join(errs...); err != nil {
		t.Fatalf("erro: %v", err)
	}
	for _, id := range ids {
		got, _ := recipients.Recipient(ctx, "acme", id)
		wantAddresses := 15 // one label per save
		if id == "u1" {
			wantAddresses += 2 // email and phone of its creation
			if len(got.Attributes) != 6 {
				t.Errorf("u1: attributes %v, quer o plan e as 5 chaves dos PATCHes", got.Attributes)
			}
		}
		if len(got.Addresses) != wantAddresses {
			t.Errorf("%s: addresses %v, quer %d", id, got.Addresses, wantAddresses)
		}
	}
}

func TestSaveWhoseRecipientIsDeletedInTheMiddleFailsToBeRetriedInsteadOfDroppingIt(t *testing.T) {
	recipients, pool := recipientsOn(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	created(t, recipients, "acme", "a", "x")
	holder, err := pool.Begin(ctx) // holds a, so the save stops between its insert and its locks
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `SELECT 1 FROM recipients WHERE project = 'acme' AND external_id = 'a' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	patches := map[string]domain.RecipientPatch{}
	for _, id := range []string{"a", "x"} {
		attributes := map[string]any{"saved": true}
		patches[id] = domain.RecipientPatch{Attributes: &attributes}
	}
	saved := make(chan error, 1)
	go func() {
		saved <- recipients.SaveRecipients(ctx, "acme", patches, time.Now().UTC().Truncate(time.Microsecond))
	}()
	for waiting := 0; waiting == 0; time.Sleep(10 * time.Millisecond) {
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `DELETE FROM recipients WHERE project = 'acme' AND external_id = 'x'`); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	err = <-saved

	var unstorable domain.FieldErrors
	if err == nil || errors.As(err, &unstorable) {
		t.Errorf("erro %v, quer um erro comum, que o worker repete: x sumiria do save calado", err)
	}
	if got, _ := recipients.Recipient(ctx, "acme", "a"); got.Attributes["saved"] != nil {
		t.Errorf("a: attributes %v, quer nada gravado", got.Attributes)
	}
}

func TestSaveOfAttributesJSONBCannotStoreGetsTheFieldErrorAndWritesNothing(t *testing.T) {
	recipients, _ := recipientsOn(t)
	ctx := context.Background()
	created(t, recipients, "acme", "u1")
	for attributes, rule := range map[string]string{`{"a": "x\u0000"}`: "nul", `{"n": 1e999999}`: "range"} {
		var decoded map[string]any
		dec := json.NewDecoder(strings.NewReader(attributes))
		dec.UseNumber()
		if err := dec.Decode(&decoded); err != nil {
			t.Fatal(err)
		}
		addresses := map[string]any{"sms": "+55"}

		err := recipients.SaveRecipients(ctx, "acme", map[string]domain.RecipientPatch{
			"u1": {Addresses: &addresses}, "u-new": {Attributes: &decoded}}, time.Now().UTC())

		var got domain.FieldErrors
		if want := (domain.FieldErrors{{Field: "attributes", Rule: rule}}); !errors.As(err, &got) || !slices.Equal(got, want) {
			t.Errorf("%s: erro %v, quer %v", attributes, err, want)
		}
		if _, err := recipients.Recipient(ctx, "acme", "u-new"); !errors.Is(err, ports.ErrNotFound) {
			t.Errorf("%s: u-new lido (%v), quer ports.ErrNotFound: nem o vazio fica", attributes, err)
		}
		if u1, _ := recipients.Recipient(ctx, "acme", "u1"); u1.Addresses["sms"] != "" {
			t.Errorf("%s: u1 %v, quer sem o sms", attributes, u1.Addresses)
		}
	}
}

// keysFrom is an attributes value of n keys named prefix and a number.
func keysFrom(prefix string, n int) map[string]any {
	out := map[string]any{}
	for i := range n {
		out[prefix+strconv.Itoa(i)] = json.Number("1")
	}
	return out
}

// 900 keys stored and 200 new pass alone and sum 1,100: the merge under the
// lock refuses the result, and nothing is written.
func TestPatchOrSaveWhoseMergePasses1000KeysIsRefusedAndWritesNothing(t *testing.T) {
	recipients, pool := recipientsOn(t)
	ctx := context.Background()
	r, entry := recipientCreation("acme", "u-z")
	r.Attributes = keysFrom("old", 900)
	if _, err := recipients.CreateRecipient(ctx, r, entry); err != nil {
		t.Fatal(err)
	}
	added := keysFrom("new", 200)

	_, patchErr := recipients.PatchRecipient(ctx, "acme", "u-z", domain.RecipientPatch{Attributes: &added}, patchEntry("acme", "u-z", time.Now().UTC()))
	plan := map[string]any{"plan": "pro"}
	saveErr := recipients.SaveRecipients(ctx, "acme", map[string]domain.RecipientPatch{"u-a": {Attributes: &plan}, "u-z": {Attributes: &added}}, time.Now().UTC())

	var broken domain.FieldErrors
	if want := (domain.FieldErrors{{Field: "attributes", Rule: "too_many_items"}}); !errors.As(patchErr, &broken) || !slices.Equal(broken, want) {
		t.Errorf("Patch: erro %v, quer %v", patchErr, want)
	}
	var refused domain.RecipientRefused
	if !errors.As(saveErr, &refused) || refused.ExternalID != "u-z" || !slices.Equal(refused.Errors, domain.FieldErrors{{Field: "attributes", Rule: "too_many_items"}}) {
		t.Errorf("Save: erro %v, quer u-z recusado em attributes", saveErr)
	}
	if u, _ := recipients.Recipient(ctx, "acme", "u-z"); len(u.Attributes) != 900 {
		t.Errorf("u-z com %d chaves, quer as 900", len(u.Attributes))
	}
	if _, err := recipients.Recipient(ctx, "acme", "u-a"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("u-a lido (%v), quer ports.ErrNotFound: o save inteiro é desfeito", err)
	}
	if rows := auditRows(t, pool); len(rows) != 1 {
		t.Errorf("audit_log %q, quer só a criação", rows)
	}
}

func TestWorkerReadsTheAddressesAndAttributesOfItsProjectsRegisteredExternalIDsAndASaveThatChangesNothingWritesNothing(t *testing.T) {
	recipients, _ := recipientsOn(t)
	ctx := context.Background()
	created(t, recipients, "acme", "u1")
	created(t, recipients, "globex", "u3")
	first := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	empty := map[string]any{}
	if err := recipients.SaveRecipients(ctx, "acme", map[string]domain.RecipientPatch{"u2": {Addresses: &empty}}, first); err != nil {
		t.Fatal(err)
	}

	got, err := recipients.RegisteredRecipients(ctx, "acme", []string{"u1", "u2", "u3", "ghost"})

	want := map[string]map[string]string{"u1": {"email": "a@b.com", "phone": "+55"}, "u2": {}}
	if err != nil || len(got) != 2 || !maps.Equal(got["u1"].Addresses, want["u1"]) || got["u2"].Addresses == nil || len(got["u2"].Addresses) != 0 {
		t.Errorf("recipients %v (%v), quer os Addresses %v: u3 é de outro Project, ghost não existe", got, err, want)
	}
	if got["u1"].Attributes["plan"] != "free" || got["u2"].Attributes == nil {
		t.Errorf("attributes %v e %v, quer os do cadastro, {} no u2", got["u1"].Attributes, got["u2"].Attributes)
	}
	if err := recipients.SaveRecipients(ctx, "acme", map[string]domain.RecipientPatch{"u2": {Addresses: &empty}}, first.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if u2, _ := recipients.Recipient(ctx, "acme", "u2"); !u2.UpdatedAt.Equal(first) || !u2.CreatedAt.Equal(first) {
		t.Errorf("u2 criado %v, alterado %v, quer os dois em %v: o save sem mudança não escreve", u2.CreatedAt, u2.UpdatedAt, first)
	}
}
