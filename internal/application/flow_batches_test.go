package application

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
)

// lot is a flow_batch handler over in-memory fakes: Project acme, its Channels
// email (mail) and orphan (a Provider out of the registry), its Template
// receipt v1 for email, the Flow receipts sending it on order.paid, and the
// Recipients u1 (Ana, a@x.com) and u2 (Bia, b@x.com). Its JSON log goes to logs.
type lot struct {
	*FlowBatches
	history   *portstest.History
	registry  *portstest.Recipients
	templates *portstest.Templates
	flows     *portstest.Flows
	channels  *countedChannels
	notifier  *recordingNotifier
	room      *recordingNotifier // a Provider that declares the Address optional
	flow      domain.FlowRef
	at        time.Time // the occurred_at of its lots
	logs      *bytes.Buffer
}

func newLot(t *testing.T) *lot {
	t.Helper()
	l := &lot{history: &portstest.History{}, templates: &portstest.Templates{}, notifier: &recordingNotifier{}, logs: &bytes.Buffer{},
		at: time.Now().UTC().Truncate(time.Microsecond),
		registry: &portstest.Recipients{Stored: []domain.RegisteredRecipient{
			{Project: "acme", ExternalID: "u1", Addresses: map[string]string{"email": "a@x.com"}, Attributes: map[string]any{"name": "Ana"}},
			{Project: "acme", ExternalID: "u2", Addresses: map[string]string{"email": "b@x.com"}, Attributes: map[string]any{"name": "Bia"}},
		}},
		channels: &countedChannels{Channels: &portstest.Channels{Stored: []domain.Channel{
			{Project: "acme", Name: "email", Provider: "mail", AddressLabel: "email", Settings: map[string]any{}, Credentials: map[string]any{}},
			{Project: "acme", Name: "orphan", Provider: "gone", AddressLabel: "email", Settings: map[string]any{}, Credentials: map[string]any{}},
			{Project: "acme", Name: "room", Provider: "room", AddressLabel: "room_user_id", Settings: map[string]any{}, Credentials: map[string]any{}},
		}}}}
	l.room = &recordingNotifier{addressOptional: true}
	l.flows = &portstest.Flows{Templates: l.templates, Groups: &portstest.Groups{}}
	l.template(t, []string{}, map[string]map[string]string{"email": {"subject": "Pedido {{.data.order_id}}", "html": "<p>Oi {{.recipient.attributes.name}}</p>"}})
	ctx := context.Background()
	if _, err := l.flows.CreateFlow(ctx, domain.Flow{Project: "acme", Key: "receipts", Event: "order.paid", Template: "receipt"}, domain.AuditEntry{}); err != nil {
		t.Fatal(err)
	}
	triggered, _ := l.flows.EventFlows(ctx, "acme", "order.paid")
	l.flow = triggered[0].FlowRef
	logger := slog.New(slog.NewJSONHandler(l.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	notifiers := map[string]ports.Notifier{"mail": l.notifier, "room": l.room}
	l.FlowBatches = NewFlowBatches(NewAdmission(l.history, &portstest.Projects{Stored: []domain.Project{{Slug: "acme"}}}, 30), l.registry, l.flows, l.templates,
		NewChannelCache(l.channels, logger), NewTemplateCache(notifiers), notifiers, logger)
	return l
}

// template stores the next version of acme's Template receipt.
func (l *lot) template(t *testing.T, required []string, content map[string]map[string]string) {
	t.Helper()
	tpl := domain.Template{Project: "acme", Key: "receipt", Required: required, Content: content}
	var err error
	if _, lookup := l.templates.Template(context.Background(), "acme", "receipt"); lookup != nil {
		_, err = l.templates.CreateTemplate(context.Background(), tpl, domain.AuditEntry{})
	} else {
		_, err = l.templates.UpdateTemplate(context.Background(), tpl, domain.AuditEntry{})
	}
	if err != nil {
		t.Fatal(err)
	}
}

// body is a lot of the Flow receipts, on page 1 of order.paid with data
// {"order_id": 123}, to recipients, with change applied.
func (l *lot) body(change func(b *domain.FlowBatch), recipients ...domain.Recipient) []byte {
	b := domain.FlowBatch{Envelope: domain.Envelope{Project: "acme", ID: uuid.MustParse(publicationUUID), OccurredAt: l.at},
		Name: "order.paid", Data: map[string]any{"order_id": 123}, Flow: l.flow, Template: domain.TemplateRef{Key: "receipt", Version: 1},
		Page: 1, Recipients: recipients}
	if change != nil {
		change(&b)
	}
	return b.Encode()
}

func (l *lot) handle(t *testing.T, body []byte) domain.Outcome {
	t.Helper()
	out := l.Handle(context.Background(), body)
	for _, secret := range []string{"a@x.com", "b@x.com", "Ana", "Bia", `"u1"`, `"u2"`, "Pedido"} {
		if strings.Contains(l.logs.String(), secret) {
			t.Errorf("log leaks %q: %s", secret, l.logs.String())
		}
	}
	return out
}

// sent is the content each Address got, by Address.
func (l *lot) sent() map[string]map[string]string {
	l.notifier.mu.Lock()
	defer l.notifier.mu.Unlock()
	out := map[string]map[string]string{}
	for _, d := range l.notifier.sent {
		out[d.Address] = d.Content
	}
	return out
}

func member(id string) domain.Recipient { return domain.Recipient{ExternalID: id} }

func TestRecipientOfAGroupGetsTheTemplateRenderedWithTheEventDataAndTheirAttributes(t *testing.T) {
	l := newLot(t)

	out := l.handle(t, l.body(nil, member("u1")))

	if out != domain.Ack {
		t.Errorf("outcome %+v, want ack", out)
	}
	if got := l.sent()["a@x.com"]; got["subject"] != "Pedido 123" || got["html"] != "<p>Oi Ana</p>" {
		t.Errorf("a@x.com got %v, want the receipt rendered", got)
	}
	id := domain.DeliveryID("acme", uuid.MustParse(publicationUUID), "1", "e:u1", "email")
	d := l.history.Stored[id]
	if d.Status != domain.StatusSent || d.Flow != l.flow || d.Template != (domain.TemplateRef{Key: "receipt", Version: 1}) || d.RecipientExternalID != "u1" {
		t.Errorf("delivery %+v, want sent with the Flow and the Template, under the id with the Flow's id in decimal", d)
	}
	run := domain.FlowRunID("acme", uuid.MustParse(publicationUUID), l.flow.ID).String()
	if lines := (&worker{logs: l.logs}).lines(t, "delivery sent"); len(lines) != 1 || !has(lines[0], map[string]any{"flow_run_id": run, "publication_id": publicationUUID}) {
		t.Errorf("sent lines %v, want the flow_run_id in the context", lines)
	}
}

// statuses is each stored Delivery's channel, Recipient identity, status and reason, sorted.
func (l *lot) statuses() []string { return (&worker{history: l.history}).statuses() }

// recipient stores a Recipient of acme.
func (l *lot) recipient(id string, addresses map[string]string, attributes map[string]any) {
	l.registry.Stored = append(l.registry.Stored, domain.RegisteredRecipient{Project: "acme", ExternalID: id, Addresses: addresses, Attributes: attributes})
}

func TestRecipientsOfALotGetTheFirstTouchOfTheirSituation(t *testing.T) {
	l := newLot(t)
	l.template(t, []string{"recipient.attributes.name"}, map[string]map[string]string{"email": {"subject": "Pedido",
		"html": "Oi {{.recipient.attributes.name}} de {{.recipient.attributes.city}}"}})
	l.registry.Stored[0].Attributes["city"] = "SP"
	l.recipient("u4", map[string]string{"sms": "+55"}, map[string]any{"name": "Duda"})
	l.recipient("u5", map[string]string{"email": "e@x.com"}, map[string]any{})
	l.recipient("u6", map[string]string{"email": "f@x.com"}, map[string]any{"name": "Eva", "city": "RJ"})
	l.recipient("u7", map[string]string{"email": "g@x.com"}, map[string]any{"name": "Gil"})
	exhausted := domain.DeliveryID("acme", uuid.MustParse(publicationUUID), "1", "e:u6", "email")
	l.history.Record(context.Background(), domain.HistoryBatch{Deliveries: []domain.DeliveryRecord{{ID: exhausted, OccurredAt: l.at, Project: "acme",
		Status: domain.StatusRetrying, AttemptCount: domain.MaxAttempts, Channel: "email", RecipientExternalID: "u6"}}})

	out := l.handle(t, l.body(func(b *domain.FlowBatch) { b.Template.Version = 2 },
		member("u1"), member("u9"), member("u4"), member("u5"), member("u6"), member("u7")))

	want := []string{
		"email u1 sent ",
		"email u4 skipped missing_address",
		"email u5 skipped missing_data",
		"email u6 failed attempts_exhausted",
		"email u7 failed render_failed",
		"email u9 skipped recipient_not_found",
	}
	if got := l.statuses(); out != domain.Ack || !slices.Equal(got, want) {
		t.Errorf("outcome %+v, deliveries %q, want ack with %q", out, got, want)
	}
	if got := l.sent(); len(got) != 1 || got["a@x.com"]["html"] != "Oi Ana de SP" {
		t.Errorf("sent %v, want only u1's", got)
	}
	for _, a := range l.history.Attempts {
		if a.DeliveryID != domain.DeliveryID("acme", uuid.MustParse(publicationUUID), "1", "e:u1", "email") {
			t.Errorf("attempt %+v, want only u1's: no Attempt on a first touch that does not send", a)
		}
	}
}

func TestChannelsOfAVersionTheProjectCannotUseFailTheirDeliveries(t *testing.T) {
	l := newLot(t)
	l.channels.Stored = append(l.channels.Stored, domain.Channel{Project: "acme", Name: "sms", Provider: "mail", AddressLabel: "email",
		Settings: map[string]any{}, Credentials: map[string]any{}})
	l.template(t, []string{}, map[string]map[string]string{"email": {"subject": "Oi", "html": "<p>Oi</p>"}, "orphan": {"subject": "Oi"},
		"ghost": {"subject": "Oi"}, "sms": {"subject": "Oi"}})

	l.handle(t, l.body(func(b *domain.FlowBatch) { b.Template.Version = 2 }, member("u1")))

	want := []string{"email u1 sent ", "ghost u1 failed channel_not_configured", "orphan u1 failed channel_not_configured", "sms u1 failed invalid_content"}
	if got := l.statuses(); !slices.Equal(got, want) {
		t.Errorf("deliveries %q, want %q", got, want)
	}
}

func TestDeletingTheFlowSkipsWhatItsLotsHaveNotSentWithoutReadingChannelsNorRecipients(t *testing.T) {
	l := newLot(t)
	l.handle(t, l.body(nil, member("u1")))
	if err := l.flows.DeleteFlow(context.Background(), "acme", "receipts", domain.AuditEntry{}); err != nil {
		t.Fatal(err)
	}
	queries, reads := len(l.channels.queries), l.registry.AddressReads.Load()

	out := l.handle(t, l.body(nil, member("u1"), member("u2")))

	want := []string{"email u1 sent ", "email u2 skipped flow_deleted"}
	if got := l.statuses(); out != domain.Ack || !slices.Equal(got, want) {
		t.Errorf("outcome %+v, deliveries %q, want ack with %q", out, got, want)
	}
	if len(l.channels.queries) != queries || l.registry.AddressReads.Load() != reads || len(l.sent()) != 1 {
		t.Errorf("channel queries %d → %d, recipient reads %d → %d, sent %v: want none after the delete",
			queries, len(l.channels.queries), reads, l.registry.AddressReads.Load(), l.sent())
	}
	d := l.history.Stored[domain.DeliveryID("acme", uuid.MustParse(publicationUUID), "1", "e:u2", "email")]
	if d.Flow != l.flow || d.Template != (domain.TemplateRef{Key: "receipt", Version: 1}) {
		t.Errorf("flow_deleted delivery %+v, want the Flow's key and the version from the lot", d)
	}
}

func TestFlowCreatedAgainWithTheSameKeyDoesNotRevivetheLotsOfTheOldOne(t *testing.T) {
	l := newLot(t)
	ctx := context.Background()
	l.flows.DeleteFlow(ctx, "acme", "receipts", domain.AuditEntry{})
	if _, err := l.flows.CreateFlow(ctx, domain.Flow{Project: "acme", Key: "receipts", Event: "order.paid", Template: "receipt"}, domain.AuditEntry{}); err != nil {
		t.Fatal(err)
	}

	l.handle(t, l.body(nil, member("u1")))

	if got := l.statuses(); !slices.Equal(got, []string{"email u1 skipped flow_deleted"}) {
		t.Errorf("deliveries %q, want the old incarnation's lot skipped", got)
	}
	if len(l.channels.queries) != 0 || l.registry.AddressReads.Load() != 0 {
		t.Errorf("%d channel queries and %d recipient reads, want none for a deleted Flow", len(l.channels.queries), l.registry.AddressReads.Load())
	}
}

func TestForgedLotWithAVersionThatNeverExistedIsDeadLetteredAsInvalid(t *testing.T) {
	l := newLot(t)

	out := l.handle(t, l.body(func(b *domain.FlowBatch) { b.Template.Version = 9 }, member("u1")))

	want := domain.FieldErrors{{Field: "template", Rule: "unknown"}}
	if out != domain.DeadLetter(domain.ReasonInvalid) || len(l.history.Rejected) != 1 || !slices.Equal(l.history.Rejected[0].Errors, want) {
		t.Errorf("outcome %+v, rejections %+v, want dead_letter(invalid) with %v", out, l.history.Rejected, want)
	}
	if len(l.history.Stored) != 0 {
		t.Errorf("deliveries %q, want none", l.statuses())
	}
}

// rateLimited limits the email Channel to perSecond, before its first load.
func (l *lot) rateLimited(perSecond float64) { l.channels.Stored[0].RateLimit = &perSecond }

func TestDeliveryDeferredByItsChannelsBucketIsNotRendered(t *testing.T) {
	l := newLot(t)
	l.rateLimited(0.1)
	l.recipient("u5", map[string]string{"email": "e@x.com"}, map[string]any{}) // no name: rendering it fails

	out := l.handle(t, l.body(nil, member("u1"), member("u5")))

	if got := l.statuses(); out != domain.RetryRateLimit || !slices.Equal(got, []string{"email u1 sent "}) {
		t.Errorf("outcome %+v, deliveries %q, want retry(rate_limit) with u5 deferred, without a row", out, got)
	}
}

func TestDeliveryThatFailsToRenderGivesItsTokenBackToTheNextRecipient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLot(t)
		l.rateLimited(0.1)
		l.recipient("u5", map[string]string{"email": "e@x.com"}, map[string]any{})

		out := l.handle(t, l.body(nil, member("u5"), member("u1")))

		want := []string{"email u1 sent ", "email u5 failed render_failed"}
		if got := l.statuses(); out != domain.Ack || !slices.Equal(got, want) {
			t.Errorf("outcome %+v, deliveries %q, want ack with %q", out, got, want)
		}
	})
}

func TestRecipientOfTheToSeesItsInlineAttributesMergedOverTheRegistryForThisSendOnly(t *testing.T) {
	l := newLot(t)
	l.registry.Stored[0].Attributes = map[string]any{"name": "Ana", "plan": "pro", "city": "SP"}
	l.template(t, []string{}, map[string]map[string]string{"email": {"subject": "Oi",
		"html": "{{.recipient.attributes.name}} {{.recipient.attributes.plan}} {{len .recipient.attributes}}"}})

	l.handle(t, l.body(func(b *domain.FlowBatch) { b.Page, b.Template.Version = 0, 2 },
		domain.Recipient{ExternalID: "u1", Attributes: map[string]any{"name": "Inline", "city": nil}}))

	if got := l.sent()["a@x.com"]["html"]; got != "Inline pro 2" {
		t.Errorf("html %q, want the inline name, the registry's plan and city removed", got)
	}
	if got := l.registry.Stored[0].Attributes; got["name"] != "Ana" || got["city"] != "SP" {
		t.Errorf("registry %v, want it unchanged", got)
	}
}

func TestRequiredAttributeTheInlineAloneMeetsLetsTheRecipientThrough(t *testing.T) {
	l := newLot(t)
	l.template(t, []string{"recipient.attributes.plan"}, map[string]map[string]string{"email": {"subject": "Oi", "html": "{{.recipient.attributes.plan}}"}})

	l.handle(t, l.body(func(b *domain.FlowBatch) { b.Page, b.Template.Version = 0, 2 },
		domain.Recipient{ExternalID: "u2", Attributes: map[string]any{"plan": "gold"}}, member("u1")))

	want := []string{"email u1 skipped missing_data", "email u2 sent "}
	if got := l.statuses(); !slices.Equal(got, want) || l.sent()["b@x.com"]["html"] != "gold" {
		t.Errorf("deliveries %q, sent %v, want %q with u2's plan", got, l.sent(), want)
	}
}

func TestRecipientWithoutRegistrySeesOnlyItsInlineAddressesAndAttributes(t *testing.T) {
	l := newLot(t)
	l.template(t, []string{}, map[string]map[string]string{"email": {"subject": "Oi",
		"html": "{{.recipient.attributes.name}} {{.recipient.addresses.email}} {{len .recipient.attributes}}"}})

	l.handle(t, l.body(func(b *domain.FlowBatch) { b.Page, b.Template.Version = 0, 2 },
		domain.Recipient{Addresses: map[string]string{"email": "guest@x.com"}, Attributes: map[string]any{"name": "Guest"}},
		domain.Recipient{ExternalID: "u8", Addresses: map[string]string{"email": "new@x.com"}, Attributes: map[string]any{"name": "Nina"}}))

	if got := l.sent(); got["guest@x.com"]["html"] != "Guest guest@x.com 1" || got["new@x.com"]["html"] != "Nina new@x.com 1" {
		t.Errorf("sent %v, want each seeing only its inline", got)
	}
}

func TestRecipientAlreadySentByALotIsNotSentAgainWhenAReexpansionShiftsThePages(t *testing.T) {
	l := newLot(t)
	l.handle(t, l.body(nil, member("u1"), member("u2")))

	out := l.handle(t, l.body(func(b *domain.FlowBatch) { b.Page = 2 }, member("u2")))

	if got := l.statuses(); out != domain.Ack || !slices.Equal(got, []string{"email u1 sent ", "email u2 sent "}) || len(l.notifier.sent) != 2 {
		t.Errorf("outcome %+v, deliveries %q, %d sends, want ack without a second send to u2", out, got, len(l.notifier.sent))
	}
}

func TestTemplateSeesTheIntegersOfTheEventDataAsInt64(t *testing.T) {
	l := newLot(t)
	l.template(t, []string{}, map[string]map[string]string{"email": {"subject": `{{printf "%T" .data.order_id}}`, "html": "<p>Oi</p>"}})

	l.handle(t, l.body(func(b *domain.FlowBatch) { b.Template.Version = 2 }, member("u1")))

	if got := l.sent()["a@x.com"]["subject"]; got != "int64" {
		t.Errorf("subject %q, want int64", got)
	}
}

func TestProviderGetsWithEachDeliveryOfALotTheReferenceItEchoesInItsReports(t *testing.T) {
	l := newLot(t)

	l.handle(t, l.body(nil, member("u1")))

	id := domain.DeliveryID("acme", uuid.MustParse(publicationUUID), "1", "e:u1", "email")
	if len(l.notifier.sent) != 1 || l.notifier.sent[0].Ref != domain.EncodeDeliveryRef(id, l.at) {
		t.Errorf("sent %+v, want one with the reference of the Delivery id at the lot's occurred_at", l.notifier.sent)
	}
}

func TestLotWhilePostgresFailsIsRetriedForPostgresOrDeadLetteredWhenTheDataIsRefused(t *testing.T) {
	for _, tc := range postgresFailures {
		for _, step := range []string{"deliveries", "registry"} {
			l := newLot(t)
			switch step {
			case "deliveries":
				l.history.Err = tc.err
			case "registry":
				l.registry.Err = tc.err
			}

			out := l.handle(t, l.body(nil, member("u1")))

			if out != tc.want || len(l.notifier.sent) != 0 {
				t.Errorf("%s, %v: outcome %+v with %d sends, want %+v with none", step, tc.err, out, len(l.notifier.sent), tc.want)
			}
			if !strings.Contains(l.logs.String(), `"level":"ERROR"`) {
				t.Errorf("%s, %v: log %s, want an error", step, tc.err, l.logs.String())
			}
		}
	}
}

func TestLotRecipientWithoutTheChannelsLabelIsDeliveredWhenTheProviderDoesNotRequireAnAddress(t *testing.T) {
	l := newLot(t)
	l.template(t, []string{}, map[string]map[string]string{"room": {"subject": "Pedido", "html": "<p>Oi</p>"}})
	l.recipient("u4", map[string]string{"sms": "+55"}, map[string]any{})

	out := l.handle(t, l.body(func(b *domain.FlowBatch) { b.Template.Version = 2 }, member("u1"), member("u4"), member("u9")))

	want := []string{
		"room u1 sent ", // registered, but under another label
		"room u4 sent ",
		"room u9 skipped recipient_not_found",
	}
	if got := l.statuses(); out != domain.Ack || !slices.Equal(got, want) {
		t.Errorf("outcome %+v, deliveries %q, want ack with %q", out, got, want)
	}
	if got := l.room.addresses(); !slices.Equal(got, []string{"", ""}) {
		t.Errorf("sent to %q, want both without an Address", got)
	}
}
