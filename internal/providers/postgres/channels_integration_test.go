package postgres

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/jackc/pgx/v5/pgxpool"
)

// channelsOn returns the Channels adapter on a fresh database with the Projects
// acme and globex, and keys made by the test.
func channelsOn(t *testing.T) (*Channels, *pgxpool.Pool) {
	t.Helper()
	pool := migratedPool(t)
	if _, err := pool.Exec(context.Background(), `INSERT INTO projects (slug) VALUES ('acme'), ('globex')`); err != nil {
		t.Fatalf("erro criando os Projects: %v", err)
	}
	channels, err := NewChannels(pool, newKey(), nil)
	if err != nil {
		t.Fatalf("erro montando o adapter: %v", err)
	}
	return channels, pool
}

// channelCreation is the Channel name of project and the audit entry the application would make for it.
func channelCreation(project, name string) (domain.Channel, domain.AuditEntry) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	rate := 2.5
	ch := domain.Channel{Project: project, Name: name, Provider: "resend", AddressLabel: "email",
		Settings: map[string]any{"from": "noreply@acme.com"}, Credentials: map[string]any{"api_key": "re_plain_secret"},
		RateLimit: &rate, CredentialsUpdatedAt: at, CreatedAt: at, UpdatedAt: at}
	return ch, domain.AuditEntry{Project: project, Actor: domain.Actor{Type: "project_key", ID: "00000000-0000-0000-0000-000000000004"},
		Action: "create", ResourceType: "channel", ResourceID: name, After: ch, OccurredAt: at}
}

func TestIntegratedSystemCreatingAChannelStoresTheCredentialsEncryptedAndReadsThemInClear(t *testing.T) {
	channels, pool := channelsOn(t)
	ctx := context.Background()
	ch, entry := channelCreation("acme", "email")

	if err := channels.CreateChannel(ctx, ch, entry); err != nil {
		t.Fatalf("erro criando: %v", err)
	}

	var blob []byte
	if err := pool.QueryRow(ctx, `SELECT credentials FROM channels WHERE project = 'acme' AND name = 'email'`).Scan(&blob); err != nil {
		t.Fatalf("erro lendo a coluna: %v", err)
	}
	if len(blob) == 0 || bytes.Contains(blob, []byte("re_plain_secret")) || bytes.Contains(blob, []byte("api_key")) {
		t.Errorf("coluna credentials %q, quer o blob cifrado", blob)
	}
	got, err := channels.Channel(ctx, "acme", "email")
	if err != nil {
		t.Fatalf("erro lendo: %v", err)
	}
	if got.Unreadable || !maps.Equal(got.Credentials, ch.Credentials) || got.Project != "acme" || got.Provider != "resend" ||
		got.AddressLabel != "email" || got.Settings["from"] != "noreply@acme.com" || got.RateLimit == nil || *got.RateLimit != 2.5 ||
		!got.CreatedAt.Equal(ch.CreatedAt) || !got.UpdatedAt.Equal(ch.UpdatedAt) || !got.CredentialsUpdatedAt.Equal(ch.CredentialsUpdatedAt) {
		t.Errorf("leu %+v, quer o Channel gravado com as credenciais em claro", got)
	}
	want := []string{`acme|project_key|00000000-0000-0000-0000-000000000004|create|channel|email|NULL|` +
		`{"name": "email", "provider": "resend", "settings": {"from": "noreply@acme.com"}, "created_at": "2026-01-02T03:04:05.123456Z", ` +
		`"rate_limit": 2.5, "updated_at": "2026-01-02T03:04:05.123456Z", "address_label": "email", ` +
		`"credentials_updated_at": "2026-01-02T03:04:05.123456Z"}|t`}
	if got := auditRows(t, pool); !slices.Equal(got, want) {
		t.Errorf("audit_log %q, quer %q", got, want)
	}
}

func TestChannelWhoseBlobWasCopiedFromAnotherChannelReadsAsUnreadable(t *testing.T) {
	channels, pool := channelsOn(t)
	ctx := context.Background()
	for _, pn := range [][2]string{{"acme", "email"}, {"acme", "sms"}, {"globex", "email"}} {
		ch, entry := channelCreation(pn[0], pn[1])
		if err := channels.CreateChannel(ctx, ch, entry); err != nil {
			t.Fatalf("erro criando %s/%s: %v", pn[0], pn[1], err)
		}
	}

	// whoever reaches the database copies acme/email's blob onto the other two
	if _, err := pool.Exec(ctx, `UPDATE channels SET credentials = (SELECT credentials FROM channels WHERE project = 'acme' AND name = 'email')
		WHERE NOT (project = 'acme' AND name = 'email')`); err != nil {
		t.Fatalf("erro copiando o blob: %v", err)
	}

	for _, pn := range [][2]string{{"acme", "sms"}, {"globex", "email"}} {
		got, err := channels.Channel(ctx, pn[0], pn[1])
		if err != nil || !got.Unreadable || got.Credentials != nil || got.Name != pn[1] {
			t.Errorf("%s/%s: leu %+v (%v), quer o Channel ilegível, sem credenciais", pn[0], pn[1], got, err)
		}
	}
	if got, _ := channels.Channel(ctx, "acme", "email"); got.Unreadable {
		t.Error("o Channel de origem ficou ilegível")
	}
}

func TestChannelAndItsAuditRowAreStoredTogetherOrNeither(t *testing.T) {
	channels, pool := channelsOn(t)
	ctx := context.Background()
	ch, entry := channelCreation("acme", "email")
	refused := entry
	refused.Actor.Type = "robot" // the audit_log check refuses it, after the Channel insert went through

	if err := channels.CreateChannel(ctx, ch, refused); err == nil {
		t.Fatal("criou com uma linha de auditoria recusada")
	}
	if _, err := channels.Channel(ctx, "acme", "email"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("leu o Channel (%v), quer ports.ErrNotFound: a escrita voltou atrás", err)
	}

	if err := channels.CreateChannel(ctx, ch, entry); err != nil {
		t.Fatalf("erro criando: %v", err)
	}
	if err := channels.CreateChannel(ctx, ch, entry); !errors.Is(err, ports.ErrAlreadyExists) {
		t.Errorf("nome repetido: erro %v, quer ports.ErrAlreadyExists", err)
	}
	if got := auditRows(t, pool); len(got) != 1 {
		t.Errorf("audit_log %q, quer só a linha da criação que entrou", got)
	}
}

func TestIntegratedSystemListsItsProjectsChannelsByNameInByteOrder(t *testing.T) {
	channels, _ := channelsOn(t)
	ctx := context.Background()
	for _, pn := range [][2]string{{"acme", "sms"}, {"globex", "b"}, {"acme", "e0"}, {"acme", "e-mail"}, {"acme", "email"}} {
		ch, entry := channelCreation(pn[0], pn[1])
		if err := channels.CreateChannel(ctx, ch, entry); err != nil {
			t.Fatalf("erro criando %s/%s: %v", pn[0], pn[1], err)
		}
	}

	names := func(after string, limit int) []string {
		t.Helper()
		listed, err := channels.ListChannels(ctx, "acme", after, limit)
		if err != nil {
			t.Fatalf("erro listando: %v", err)
		}
		var out []string
		for _, ch := range listed {
			out = append(out, ch.Name)
			if ch.Credentials["api_key"] != "re_plain_secret" {
				t.Errorf("%s listado com credenciais %v", ch.Name, ch.Credentials)
			}
		}
		return out
	}

	if got, want := names("", 10), []string{"e-mail", "e0", "email", "sms"}; !slices.Equal(got, want) {
		t.Errorf("listou %v, quer %v", got, want)
	}
	if got, want := names("e-mail", 2), []string{"e0", "email"}; !slices.Equal(got, want) {
		t.Errorf("depois de e-mail, listou %v, quer %v", got, want)
	}
}

func TestChannelWithoutRateLimitReadsAsUnlimited(t *testing.T) {
	channels, _ := channelsOn(t)
	ctx := context.Background()
	ch, entry := channelCreation("acme", "email")
	ch.RateLimit = nil
	if err := channels.CreateChannel(ctx, ch, entry); err != nil {
		t.Fatalf("erro criando: %v", err)
	}

	if got, err := channels.Channel(ctx, "acme", "email"); err != nil || got.RateLimit != nil {
		t.Errorf("leu rate_limit %v (%v), quer nil", got.RateLimit, err)
	}
}

// channelUpdate is ch changed as a PATCH of its settings would, with the audit entry of it.
func channelUpdate(ch domain.Channel) (domain.Channel, domain.AuditEntry) {
	at := ch.UpdatedAt.Add(time.Hour)
	updated := ch
	updated.Settings, updated.UpdatedAt = map[string]any{"from": "hello@acme.com"}, at
	return updated, domain.AuditEntry{Project: ch.Project, Actor: domain.Actor{Type: "project_key", ID: "00000000-0000-0000-0000-000000000004"},
		Action: "update", ResourceType: "channel", ResourceID: ch.Name, Before: ch, After: updated, OccurredAt: at}
}

func TestIntegratedSystemPatchingOnlySettingsAfterAKeySwapStillDecryptsByThePreviousKeyAndKeepsTheBlob(t *testing.T) {
	_, pool := channelsOn(t)
	ctx := context.Background()
	old, current := newKey(), newKey()
	before, err := NewChannels(pool, old, nil)
	if err != nil {
		t.Fatal(err)
	}
	ch, entry := channelCreation("acme", "email")
	if err := before.CreateChannel(ctx, ch, entry); err != nil {
		t.Fatalf("erro criando: %v", err)
	}
	blob := blobOf(t, pool, "acme", "email")
	swapped, err := NewChannels(pool, current, old) // the current key is not the one that sealed
	if err != nil {
		t.Fatal(err)
	}

	read, err := swapped.Channel(ctx, "acme", "email")
	if err != nil || read.Unreadable || read.Credentials["api_key"] != "re_plain_secret" {
		t.Fatalf("leu %+v (%v), quer as credenciais abertas pela chave anterior", read, err)
	}
	updated, audit := channelUpdate(read)
	if err := swapped.UpdateChannel(ctx, updated, read.UpdatedAt, false, audit); err != nil {
		t.Fatalf("erro alterando: %v", err)
	}

	got, err := swapped.Channel(ctx, "acme", "email")
	if err != nil || got.Settings["from"] != "hello@acme.com" || !got.UpdatedAt.Equal(updated.UpdatedAt) || got.Credentials["api_key"] != "re_plain_secret" {
		t.Errorf("leu %+v (%v), quer o from novo e as mesmas credenciais", got, err)
	}
	if !bytes.Equal(blobOf(t, pool, "acme", "email"), blob) {
		t.Error("um PATCH sem credentials regravou o blob")
	}
	if rows := auditRows(t, pool); len(rows) != 2 {
		t.Errorf("audit_log %q, quer a criação e a alteração", rows)
	}
}

func TestPatchingAChannelWhoseCredentialsNoKeyDecryptsKeepsTheBlobForTheRightKey(t *testing.T) {
	channels, pool := channelsOn(t)
	ctx := context.Background()
	ch, entry := channelCreation("acme", "email")
	if err := channels.CreateChannel(ctx, ch, entry); err != nil {
		t.Fatalf("erro criando: %v", err)
	}
	wrong, err := NewChannels(pool, newKey(), nil)
	if err != nil {
		t.Fatal(err)
	}
	read, err := wrong.Channel(ctx, "acme", "email")
	if err != nil || !read.Unreadable {
		t.Fatalf("leu %+v (%v), quer o Channel ilegível", read, err)
	}

	updated, audit := channelUpdate(read)
	if err := wrong.UpdateChannel(ctx, updated, read.UpdatedAt, false, audit); err != nil {
		t.Fatalf("erro alterando: %v", err)
	}

	if got, err := channels.Channel(ctx, "acme", "email"); err != nil || got.Unreadable || got.Credentials["api_key"] != "re_plain_secret" {
		t.Errorf("leu com a chave certa %+v (%v), quer as credenciais intactas", got, err)
	}
}

func TestIntegratedSystemSendingCredentialsRewritesTheBlob(t *testing.T) {
	channels, pool := channelsOn(t)
	ctx := context.Background()
	ch, entry := channelCreation("acme", "email")
	if err := channels.CreateChannel(ctx, ch, entry); err != nil {
		t.Fatalf("erro criando: %v", err)
	}
	blob := blobOf(t, pool, "acme", "email")

	updated, audit := channelUpdate(ch)
	updated.Credentials, updated.CredentialsUpdatedAt = map[string]any{"api_key": "re_new_secret"}, updated.UpdatedAt
	if err := channels.UpdateChannel(ctx, updated, ch.UpdatedAt, true, audit); err != nil {
		t.Fatalf("erro alterando: %v", err)
	}

	newBlob := blobOf(t, pool, "acme", "email")
	if bytes.Equal(newBlob, blob) || bytes.Contains(newBlob, []byte("re_new_secret")) {
		t.Errorf("coluna credentials %q, quer um blob novo e cifrado", newBlob)
	}
	got, err := channels.Channel(ctx, "acme", "email")
	if err != nil || got.Credentials["api_key"] != "re_new_secret" || !got.CredentialsUpdatedAt.Equal(updated.UpdatedAt) {
		t.Errorf("leu %+v (%v), quer as credenciais novas e o credentials_updated_at novo", got, err)
	}
}

func TestIntegratedSystemDeletingAChannelFreesItsNameAndWritesItsAuditRow(t *testing.T) {
	channels, pool := channelsOn(t)
	ctx := context.Background()
	ch, entry := channelCreation("acme", "email")
	if err := channels.CreateChannel(ctx, ch, entry); err != nil {
		t.Fatalf("erro criando: %v", err)
	}

	if err := channels.DeleteChannel(ctx, "acme", "email", domain.AuditEntry{Project: "acme", Actor: entry.Actor, Action: "delete",
		ResourceType: "channel", ResourceID: "email", Before: ch, OccurredAt: ch.CreatedAt.Add(time.Hour)}); err != nil {
		t.Fatalf("erro apagando: %v", err)
	}

	if _, err := channels.Channel(ctx, "acme", "email"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("leu depois de apagar (%v), quer ports.ErrNotFound", err)
	}
	var after *string
	if err := pool.QueryRow(ctx, `SELECT after::text FROM audit_log WHERE action = 'delete' AND before->>'name' = 'email'`).Scan(&after); err != nil || after != nil {
		t.Errorf("linha de auditoria do delete: after %v (%v), quer a linha com after NULL", after, err)
	}
	if err := channels.CreateChannel(ctx, ch, entry); err != nil {
		t.Errorf("recriar o mesmo nome: %v, quer criado", err)
	}
}

func TestIntegratedSystemDeletingAChannelPatchedSinceItsReadAuditsTheLastStoredVersionWithoutCredentials(t *testing.T) {
	channels, pool := channelsOn(t)
	ctx := context.Background()
	ch, entry := channelCreation("acme", "email")
	if err := channels.CreateChannel(ctx, ch, entry); err != nil {
		t.Fatalf("erro criando: %v", err)
	}
	read, err := channels.Channel(ctx, "acme", "email") // the DELETE's read, before a concurrent PATCH
	if err != nil {
		t.Fatal(err)
	}
	patched, audit := channelUpdate(ch)
	if err := channels.UpdateChannel(ctx, patched, ch.UpdatedAt, false, audit); err != nil {
		t.Fatalf("erro alterando: %v", err)
	}

	if err := channels.DeleteChannel(ctx, "acme", "email", domain.AuditEntry{Project: "acme", Actor: entry.Actor, Action: "delete",
		ResourceType: "channel", ResourceID: "email", Before: read, OccurredAt: patched.UpdatedAt.Add(time.Hour)}); err != nil {
		t.Fatalf("erro apagando: %v", err)
	}

	var before string
	if err := pool.QueryRow(ctx, `SELECT before::text FROM audit_log WHERE action = 'delete'`).Scan(&before); err != nil ||
		before != `{"name": "email", "provider": "resend", "settings": {"from": "hello@acme.com"}, "created_at": "2026-01-02T03:04:05.123456Z", `+
			`"rate_limit": 2.5, "updated_at": "2026-01-02T04:04:05.123456Z", "address_label": "email", `+
			`"credentials_updated_at": "2026-01-02T03:04:05.123456Z"}` {
		t.Errorf("before %s (%v), quer a versão do PATCH, sem credenciais", before, err)
	}
}

func TestWritingAChannelThatIsGoneWritesNothingAndLeavesNoAuditRow(t *testing.T) {
	channels, pool := channelsOn(t)
	ctx := context.Background()
	ch, _ := channelCreation("acme", "email")
	updated, audit := channelUpdate(ch)

	if err := channels.UpdateChannel(ctx, updated, ch.UpdatedAt, true, audit); !errors.Is(err, ports.ErrChanged) {
		t.Errorf("alterar: erro %v, quer ports.ErrChanged", err)
	}
	audit.Action, audit.After = "delete", nil
	if err := channels.DeleteChannel(ctx, "acme", "email", audit); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("apagar: erro %v, quer ports.ErrNotFound", err)
	}
	if rows := auditRows(t, pool); len(rows) != 0 {
		t.Errorf("audit_log %q, quer vazio", rows)
	}
}

func TestIntegratedSystemPatchingOverAChannelAnotherPatchChangedSinceItsReadWritesNothing(t *testing.T) {
	channels, pool := channelsOn(t)
	ctx := context.Background()
	ch, entry := channelCreation("acme", "email")
	if err := channels.CreateChannel(ctx, ch, entry); err != nil {
		t.Fatalf("erro criando: %v", err)
	}
	read, err := channels.Channel(ctx, "acme", "email") // both PATCHes read the same row
	if err != nil {
		t.Fatal(err)
	}
	first, firstAudit := channelUpdate(read)
	if err := channels.UpdateChannel(ctx, first, read.UpdatedAt, false, firstAudit); err != nil {
		t.Fatalf("primeiro PATCH: %v", err)
	}

	second, secondAudit := channelUpdate(read)
	second.Provider, second.Settings, second.UpdatedAt = "fake", map[string]any{}, first.UpdatedAt.Add(time.Second)
	secondAudit.OccurredAt = second.UpdatedAt
	if err := channels.UpdateChannel(ctx, second, read.UpdatedAt, true, secondAudit); !errors.Is(err, ports.ErrChanged) {
		t.Errorf("segundo PATCH: erro %v, quer ports.ErrChanged", err)
	}

	got, err := channels.Channel(ctx, "acme", "email")
	if err != nil || got.Provider != "resend" || got.Settings["from"] != "hello@acme.com" || !got.UpdatedAt.Equal(first.UpdatedAt) ||
		got.Credentials["api_key"] != "re_plain_secret" {
		t.Errorf("leu %+v (%v), quer o Channel do primeiro PATCH", got, err)
	}
	if rows := auditRows(t, pool); len(rows) != 2 {
		t.Errorf("audit_log %q, quer a criação e só o primeiro PATCH", rows)
	}
}

func TestWorkerLoadsTheNamedChannelsOfAPublicationInOneQuery(t *testing.T) {
	channels, pool := channelsOn(t)
	ctx := context.Background()
	for _, pn := range [][2]string{{"acme", "email"}, {"acme", "sms"}, {"acme", "push"}, {"globex", "whatsapp"}} {
		ch, entry := channelCreation(pn[0], pn[1])
		if err := channels.CreateChannel(ctx, ch, entry); err != nil {
			t.Fatalf("erro criando %s/%s: %v", pn[0], pn[1], err)
		}
	}
	// sms gets email's blob, which its AAD does not open
	if _, err := pool.Exec(ctx, `UPDATE channels SET credentials = (SELECT credentials FROM channels WHERE project = 'acme' AND name = 'email')
		WHERE project = 'acme' AND name = 'sms'`); err != nil {
		t.Fatalf("erro copiando o blob: %v", err)
	}

	got, err := channels.ChannelsByName(ctx, "acme", []string{"email", "sms", "missing", "whatsapp"})
	if err != nil {
		t.Fatalf("erro buscando: %v", err)
	}
	byName := map[string]domain.Channel{}
	for _, ch := range got {
		byName[ch.Name] = ch
	}
	if len(got) != 2 || byName["email"].Unreadable || byName["email"].Credentials["api_key"] != "re_plain_secret" ||
		!byName["sms"].Unreadable || byName["sms"].Credentials != nil {
		t.Errorf("buscou %+v, quer email legível e sms ilegível, sem o inexistente, o push não pedido nem o whatsapp de outro Project", got)
	}
}
