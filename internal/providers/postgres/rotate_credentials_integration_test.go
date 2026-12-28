package postgres

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// blobOf is the credentials column of project/name, as stored.
func blobOf(t *testing.T, pool *pgxpool.Pool, project, name string) []byte {
	t.Helper()
	var blob []byte
	if err := pool.QueryRow(context.Background(), `SELECT credentials FROM channels WHERE project = $1 AND name = $2`, project, name).Scan(&blob); err != nil {
		t.Fatalf("erro lendo o blob de %s/%s: %v", project, name, err)
	}
	return blob
}

// channelsWithKeys is the adapter, on pool, holding current and previous.
func channelsWithKeys(t *testing.T, pool *pgxpool.Pool, current, previous []byte) *Channels {
	t.Helper()
	channels, err := NewChannels(pool, current, previous)
	if err != nil {
		t.Fatalf("erro montando o adapter: %v", err)
	}
	return channels
}

func TestOperatorRotatingTheCredentialsKeyKeepsTheChannelsReadableWithoutTheOldKey(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO projects (slug) VALUES ('acme'), ('globex')`); err != nil {
		t.Fatalf("erro criando os Projects: %v", err)
	}
	oldKey, currentKey, lostKey := newKey(), newKey(), newKey()
	before := channelsWithKeys(t, pool, oldKey, nil)
	for _, pn := range [][2]string{{"acme", "email"}, {"globex", "email"}} {
		ch, entry := channelCreation(pn[0], pn[1])
		if err := before.CreateChannel(ctx, ch, entry); err != nil {
			t.Fatalf("erro criando %s/%s: %v", pn[0], pn[1], err)
		}
	}
	ch, entry := channelCreation("acme", "lost") // sealed with a key the operator no longer has
	if err := channelsWithKeys(t, pool, lostKey, nil).CreateChannel(ctx, ch, entry); err != nil {
		t.Fatalf("erro criando acme/lost: %v", err)
	}
	lostBlob, audit := blobOf(t, pool, "acme", "lost"), auditRows(t, pool)

	rotated, unreadable, err := channelsWithKeys(t, pool, currentKey, oldKey).RotateCredentials(ctx)

	if err != nil || rotated != 2 || !slices.Equal(unreadable, []ChannelRef{{"acme", "lost"}}) {
		t.Fatalf("recifrou %d, ilegíveis %v (%v), quer 2 e só acme/lost", rotated, unreadable, err)
	}
	after := channelsWithKeys(t, pool, currentKey, nil)
	for _, pn := range [][2]string{{"acme", "email"}, {"globex", "email"}} {
		got, err := after.Channel(ctx, pn[0], pn[1])
		if err != nil || got.Unreadable || got.Credentials["api_key"] != "re_plain_secret" || !got.CredentialsUpdatedAt.Equal(ch.CredentialsUpdatedAt) {
			t.Errorf("%s/%s sem a chave velha: leu %+v (%v), quer as credenciais em claro e o credentials_updated_at de antes", pn[0], pn[1], got, err)
		}
	}
	if got := blobOf(t, pool, "acme", "lost"); !bytes.Equal(got, lostBlob) {
		t.Error("a credencial ilegível foi regravada, quer como estava")
	}
	if got := auditRows(t, pool); !slices.Equal(got, audit) {
		t.Errorf("audit_log %q depois da rotação, quer o de antes %q", got, audit)
	}

	// running it again does no harm: only the nonce changes
	first := blobOf(t, pool, "acme", "email")
	if rotated, _, err := after.RotateCredentials(ctx); err != nil || rotated != 2 {
		t.Fatalf("de novo: recifrou %d (%v), quer 2", rotated, err)
	}
	if bytes.Equal(blobOf(t, pool, "acme", "email"), first) {
		t.Error("de novo: o blob ficou igual, quer um nonce novo")
	}
	if got, err := after.Channel(ctx, "acme", "email"); err != nil || got.Credentials["api_key"] != "re_plain_secret" {
		t.Errorf("de novo: leu %+v (%v), quer as credenciais em claro", got, err)
	}

	// a PATCH of only settings, without the old key, still decrypts the current credentials
	read, err := after.Channel(ctx, "globex", "email")
	if err != nil || read.Unreadable {
		t.Fatalf("PATCH só de settings: leu %+v (%v), quer as credenciais legíveis", read, err)
	}
	updated, patch := channelUpdate(read)
	if err := after.UpdateChannel(ctx, updated, read.UpdatedAt, false, patch); err != nil {
		t.Fatalf("PATCH só de settings: erro alterando: %v", err)
	}
	if got, err := after.Channel(ctx, "globex", "email"); err != nil || got.Unreadable || got.Settings["from"] != "hello@acme.com" ||
		got.Credentials["api_key"] != "re_plain_secret" {
		t.Errorf("PATCH só de settings: leu %+v (%v), quer o from novo e as credenciais em claro", got, err)
	}
}

func TestOperatorRotatingWhileAPatchChangesTheCredentialsSkipsThatChannel(t *testing.T) {
	channels, pool := channelsOn(t)
	ctx := context.Background()
	for _, pn := range [][2]string{{"acme", "email"}, {"acme", "sms"}} {
		ch, entry := channelCreation(pn[0], pn[1])
		if err := channels.CreateChannel(ctx, ch, entry); err != nil {
			t.Fatalf("erro criando %s/%s: %v", pn[0], pn[1], err)
		}
	}
	patched, err := channels.cipher.seal("acme", "email", map[string]any{"api_key": "re_patched"})
	if err != nil {
		t.Fatalf("erro cifrando: %v", err)
	}

	// a PATCH writes acme/email and has not committed yet
	patch, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("erro abrindo a transação: %v", err)
	}
	defer patch.Rollback(ctx)
	if _, err := patch.Exec(ctx, `UPDATE channels SET credentials = $1 WHERE project = 'acme' AND name = 'email'`, patched); err != nil {
		t.Fatalf("erro no PATCH: %v", err)
	}
	type result struct {
		rotated    int
		unreadable []ChannelRef
		err        error
	}
	done := make(chan result, 1)
	go func() {
		rotated, unreadable, err := channels.RotateCredentials(ctx)
		done <- result{rotated, unreadable, err}
	}()
	// the rotation read the old blob and now waits for the PATCH's row lock
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
			t.Fatalf("erro lendo pg_stat_activity: %v", err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a rotação não chegou a esperar pelo PATCH")
		}
	}
	if err := patch.Commit(ctx); err != nil {
		t.Fatalf("erro no commit do PATCH: %v", err)
	}

	got := <-done
	if got.err != nil || got.rotated != 1 || len(got.unreadable) != 0 {
		t.Fatalf("recifrou %d, ilegíveis %v (%v), quer só acme/sms recifrado", got.rotated, got.unreadable, got.err)
	}
	if !bytes.Equal(blobOf(t, pool, "acme", "email"), patched) {
		t.Error("acme/email não tem o blob do PATCH: a rotação sobrescreveu")
	}
}
