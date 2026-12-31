package application

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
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
	flow      domain.FlowRef
	logs      *bytes.Buffer
}

func newLot(t *testing.T) *lot {
	t.Helper()
	l := &lot{history: &portstest.History{}, templates: &portstest.Templates{}, notifier: &recordingNotifier{}, logs: &bytes.Buffer{},
		registry: &portstest.Recipients{Stored: []domain.RegisteredRecipient{
			{Project: "acme", ExternalID: "u1", Addresses: map[string]string{"email": "a@x.com"}, Attributes: map[string]any{"name": "Ana"}},
			{Project: "acme", ExternalID: "u2", Addresses: map[string]string{"email": "b@x.com"}, Attributes: map[string]any{"name": "Bia"}},
		}},
		channels: &countedChannels{Channels: &portstest.Channels{Stored: []domain.Channel{
			{Project: "acme", Name: "email", Provider: "mail", AddressLabel: "email", Settings: map[string]any{}, Credentials: map[string]any{}},
			{Project: "acme", Name: "orphan", Provider: "gone", AddressLabel: "email", Settings: map[string]any{}, Credentials: map[string]any{}},
		}}}}
	l.flows = &portstest.Flows{Templates: l.templates, Groups: &portstest.Groups{}}
	l.template(t, []string{}, map[string]map[string]string{"email": {"subject": "Pedido {{.data.order_id}}", "html": "<p>Oi {{.recipient.attributes.name}}</p>"}})
	ctx := context.Background()
	if _, err := l.flows.CreateFlow(ctx, domain.Flow{Project: "acme", Key: "receipts", Event: "order.paid", Template: "receipt"}, domain.AuditEntry{}); err != nil {
		t.Fatal(err)
	}
	triggered, _ := l.flows.EventFlows(ctx, "acme", "order.paid")
	l.flow = triggered[0].FlowRef
	logger := slog.New(slog.NewJSONHandler(l.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	notifiers := map[string]ports.Notifier{"mail": l.notifier}
	l.FlowBatches = NewFlowBatches(l.history, &portstest.Projects{Stored: []domain.Project{{Slug: "acme"}}}, l.registry, l.flows, l.templates,
		NewChannelCache(l.channels, logger), NewTemplateCache(notifiers), notifiers, 30, logger)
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
	b := domain.FlowBatch{Envelope: domain.Envelope{Project: "acme", ID: uuid.MustParse(publicationUUID), OccurredAt: time.Now().UTC().Truncate(time.Microsecond)},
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
}
