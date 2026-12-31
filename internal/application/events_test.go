package application

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
)

// expansion is an Event handler over in-memory fakes: Project acme, its
// Template receipt requiring data.order_id, its Groups staff (u1, u2, u3) and
// empty, and HISTORY_RETENTION_DAYS 30. Its JSON log goes to logs.
type expansion struct {
	*Events
	history   *portstest.History
	registry  *portstest.Recipients
	templates *portstest.Templates
	flows     *portstest.Flows
	groups    *portstest.Groups
	publisher *portstest.Publisher
	logs      *bytes.Buffer
}

func newExpansion(t *testing.T) *expansion {
	t.Helper()
	x := &expansion{history: &portstest.History{}, registry: &portstest.Recipients{}, templates: &portstest.Templates{},
		publisher: &portstest.Publisher{}, logs: &bytes.Buffer{}}
	x.groups = &portstest.Groups{Recipients: x.registry}
	x.flows = &portstest.Flows{Templates: x.templates, Groups: x.groups}
	ctx := context.Background()
	if _, err := x.templates.CreateTemplate(ctx, domain.Template{Project: "acme", Key: "receipt", Required: []string{"data.order_id", "recipient.external_id"},
		Content: map[string]map[string]string{"email": {"subject": "Pedido {{.data.order_id}}"}}}, domain.AuditEntry{}); err != nil {
		t.Fatal(err)
	}
	if _, err := x.templates.CreateTemplate(ctx, domain.Template{Project: "acme", Key: "welcome", Required: []string{},
		Content: map[string]map[string]string{"email": {"subject": "Oi"}}}, domain.AuditEntry{}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"u1", "u2", "u3"} {
		x.registry.Stored = append(x.registry.Stored, domain.RegisteredRecipient{Project: "acme", ExternalID: id,
			Addresses: map[string]string{"email": id + "@x.com"}, Attributes: map[string]any{}})
	}
	x.groups.CreateGroup(ctx, domain.Group{Project: "acme", Key: "staff"}, domain.AuditEntry{})
	x.groups.CreateGroup(ctx, domain.Group{Project: "acme", Key: "empty"}, domain.AuditEntry{})
	if err := x.groups.AddMembers(ctx, "acme", "staff", []string{"u1", "u2", "u3"}, domain.AuditEntry{}); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewJSONHandler(x.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	x.Events = NewEvents(NewAdmission(x.history, &portstest.Projects{Stored: []domain.Project{{Slug: "acme"}}}, 30), x.registry, x.flows, x.groups,
		x.publisher, logger)
	return x
}

// flow stores the Flow key of acme reacting to order.paid with template and groups.
func (x *expansion) flow(t *testing.T, key, template string, groups ...string) {
	t.Helper()
	if _, err := x.flows.CreateFlow(context.Background(), domain.Flow{Project: "acme", Key: key, Event: "order.paid", Template: template,
		Groups: groups}, domain.AuditEntry{}); err != nil {
		t.Fatal(err)
	}
}

// orderPaid is an Event order.paid of acme that occurred now, with change applied.
func orderPaid(t *testing.T, change func(m map[string]any)) []byte {
	t.Helper()
	m := map[string]any{
		"version": 2, "type": "event", "project": "acme", "id": publicationUUID,
		"occurred_at": time.Now().UTC().Format(time.RFC3339Nano),
		"name":        "order.paid", "data": map[string]any{"order_id": 123},
		"to": []any{
			map[string]any{"external_id": "u2", "addresses": map[string]any{"email": "inline@x.com"}},
			map[string]any{"addresses": map[string]any{"email": "guest@x.com"}},
		},
	}
	if change != nil {
		change(m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (x *expansion) handle(t *testing.T, body []byte) domain.Outcome {
	t.Helper()
	out := x.Handle(context.Background(), body)
	for _, secret := range []string{"inline@x.com", "guest@x.com", "u2@x.com", `"u2"`} {
		if strings.Contains(x.logs.String(), secret) {
			t.Errorf("log leaks %q: %s", secret, x.logs.String())
		}
	}
	return out
}

// batches is each lot published, read back, with its queue.
func (x *expansion) batches(t *testing.T) ([]domain.FlowBatch, []domain.Queue) {
	t.Helper()
	var out []domain.FlowBatch
	for _, body := range x.publisher.Published {
		b, err := domain.ParseFlowBatch(body)
		if err != nil {
			t.Fatalf("published %s is no valid flow_batch: %v", body, err)
		}
		out = append(out, b)
	}
	return out, x.publisher.Queues
}

// who is the identity of each Recipient of b: its external_id, else its email.
func who(b domain.FlowBatch) []string {
	var out []string
	for _, r := range b.Recipients {
		if r.ExternalID != "" {
			out = append(out, r.ExternalID)
		} else {
			out = append(out, r.Addresses["email"])
		}
	}
	return out
}

// runs is each stored Flow run as "flow status count missing", sorted.
func (x *expansion) runs() []string {
	var out []string
	for _, r := range x.history.FlowRuns {
		out = append(out, fmt.Sprintf("%s %s %d %v", r.Flow.Key, r.Status, r.RecipientCount, r.Missing))
	}
	return slices.Sorted(slices.Values(out))
}

func TestSystemPublishingAnEventHasTheToLotOnTheNormalQueueAndTheGroupPagesOnTheBulkWithoutRepeatingWhoIsInTo(t *testing.T) {
	x := newExpansion(t)
	x.flow(t, "receipts", "welcome", "staff")

	out := x.handle(t, orderPaid(t, nil))

	if out != domain.Ack {
		t.Fatalf("outcome %+v, want ack", out)
	}
	lots, queues := x.batches(t)
	if len(lots) != 2 || !slices.Equal(queues, []domain.Queue{domain.QueueDefault, domain.QueueBulk}) {
		t.Fatalf("%d lots on %v, want the to on default then a page on bulk", len(lots), queues)
	}
	to, page := lots[0], lots[1]
	if to.Page != 0 || !slices.Equal(who(to), []string{"u2", "guest@x.com"}) || to.Recipients[0].Addresses["email"] != "inline@x.com" {
		t.Errorf("to lot page %d with %v, want page 0 with the to as it came, inline Address kept", to.Page, to.Recipients)
	}
	if page.Page != 1 || !slices.Equal(who(page), []string{"u1", "u3"}) || page.Recipients[0].Addresses != nil {
		t.Errorf("group page %d with %v, want page 1 with u1 and u3 by external_id alone, u2 left to the to", page.Page, page.Recipients)
	}
	for _, b := range lots {
		if b.ID != uuid.MustParse(publicationUUID) || b.Name != "order.paid" || b.Data["order_id"] != json.Number("123") ||
			b.Flow.Key != "receipts" || b.Flow.ID == 0 || b.Template != (domain.TemplateRef{Key: "welcome", Version: 1}) {
			t.Errorf("lot %+v, want the Event's id, name and data, the Flow and the frozen version", b)
		}
	}
	if got := x.runs(); !slices.Equal(got, []string{"receipts expanded 4 []"}) {
		t.Errorf("flow runs %v, want receipts expanded with 4 Recipients", got)
	}
}

func TestSystemPublishingAnEventToAGroupOver1000MembersHasItPagedBy1000OnTheBulk(t *testing.T) {
	x := newExpansion(t)
	ids := make([]string, 1001)
	for i := range ids {
		ids[i] = fmt.Sprintf("m%04d", i)
		x.registry.Stored = append(x.registry.Stored, domain.RegisteredRecipient{Project: "acme", ExternalID: ids[i]})
	}
	x.groups.CreateGroup(context.Background(), domain.Group{Project: "acme", Key: "all"}, domain.AuditEntry{})
	x.groups.AddMembers(context.Background(), "acme", "all", ids, domain.AuditEntry{})
	x.flow(t, "receipts", "welcome", "all")

	x.handle(t, orderPaid(t, func(m map[string]any) { delete(m, "to") }))

	lots, queues := x.batches(t)
	if len(lots) != 2 || len(lots[0].Recipients) != 1000 || lots[0].Page != 1 || who(lots[1])[0] != "m1000" || lots[1].Page != 2 ||
		!slices.Equal(queues, []domain.Queue{domain.QueueBulk, domain.QueueBulk}) {
		t.Errorf("%d lots on %v, want pages 1 and 2 of 1000 and 1 on bulk, no to lot", len(lots), queues)
	}
}

func TestSystemPublishingAnEventNoFlowReactsToHasItsRecipientsSavedAndThePublicationRecordedOnly(t *testing.T) {
	x := newExpansion(t)

	out := x.handle(t, orderPaid(t, func(m map[string]any) {
		m["to"] = []any{map[string]any{"external_id": "u9", "addresses": map[string]any{"email": "inline@x.com"}, "save": true}}
	}))

	if out != domain.Ack || len(x.publisher.Published) != 0 || len(x.history.FlowRuns) != 0 {
		t.Errorf("outcome %+v, %d published, %d flow runs, want ack with nothing published nor run", out, len(x.publisher.Published), len(x.history.FlowRuns))
	}
	if r, err := x.registry.Recipient(context.Background(), "acme", "u9"); err != nil || r.Addresses["email"] != "inline@x.com" {
		t.Errorf("registry u9 %+v, %v, want it saved", r, err)
	}
	if p := x.history.Publications; len(p) != 1 || p[0].Type != "event" || p[0].Name != "order.paid" || p[0].RecipientCount != 1 {
		t.Errorf("publications %+v, want the Event with its name and 1 Recipient", p)
	}
}

// orderedRecipients is a registry that notes whether a Publication was recorded before each save.
type orderedRecipients struct {
	*portstest.Recipients
	history      *portstest.History
	afterPublish bool
}

func (r *orderedRecipients) SaveRecipients(ctx context.Context, project string, patches map[string]domain.RecipientPatch, at time.Time) error {
	r.afterPublish = r.afterPublish || len(r.history.Publications) > 0
	return r.Recipients.SaveRecipients(ctx, project, patches, at)
}

func TestSystemPublishingAnEventHasTheSaveRunBeforeThePublicationRowAndOnEveryExpansion(t *testing.T) {
	x := newExpansion(t)
	registry := &orderedRecipients{Recipients: x.registry, history: x.history}
	x.recipients = registry
	body := orderPaid(t, func(m map[string]any) {
		m["to"] = []any{map[string]any{"external_id": "u9", "addresses": map[string]any{"email": "a@x.com"}, "save": true}}
	})

	x.handle(t, body)
	if registry.afterPublish {
		t.Errorf("the save ran after the Publication row")
	}
	x.registry.PatchRecipient(context.Background(), "acme", "u9", domain.RecipientPatch{Addresses: &map[string]any{"email": "patched@x.com"}}, domain.AuditEntry{})
	x.handle(t, body)

	if r, _ := x.registry.Recipient(context.Background(), "acme", "u9"); r.Addresses["email"] != "a@x.com" {
		t.Errorf("u9's email %q after the re-expansion, want the save's a@x.com over the PATCH (ADR 0007)", r.Addresses["email"])
	}
	if len(x.history.Publications) != 1 {
		t.Errorf("%d publications, want the one row", len(x.history.Publications))
	}
}

func TestSystemSavingAttributesWhoseMergePasses1000KeysThroughAnEventHasItRejectedWithoutAPublicationRow(t *testing.T) {
	x := newExpansion(t)
	x.flow(t, "receipts", "welcome", "staff")
	x.registry.Stored[0].Attributes = attributesWithKeys(900)
	added := map[string]any{}
	for i := range 200 {
		added[fmt.Sprintf("new%d", i)] = true
	}

	out := x.handle(t, orderPaid(t, func(m map[string]any) {
		m["to"] = []any{map[string]any{"external_id": "u1", "save": true, "attributes": added}}
	}))

	if out != domain.DeadLetter(domain.ReasonInvalid) || len(x.history.Publications) != 0 || len(x.publisher.Published) != 0 {
		t.Errorf("outcome %+v, %d publications, %d published, want dead_letter(invalid) with neither", out, len(x.history.Publications), len(x.publisher.Published))
	}
	want := domain.FieldErrors{{Field: "to[0].attributes", Rule: "too_many_items"}}
	if r := x.history.Rejected; len(r) != 1 || !reflect.DeepEqual(r[0].Errors, want) {
		t.Errorf("rejected %+v, want one with %v", r, want)
	}
}

func TestSystemPublishingAnEventWhoseDataLacksWhatAFlowsTemplateRequiresHasThatFlowBlockedAndTheOthersExpanded(t *testing.T) {
	x := newExpansion(t)
	x.flow(t, "receipts", "receipt", "staff")
	x.flow(t, "welcome", "welcome")

	out := x.handle(t, orderPaid(t, func(m map[string]any) { m["data"] = map[string]any{"order_id": nil} }))

	lots, _ := x.batches(t)
	if out != domain.Ack || len(lots) != 1 || lots[0].Flow.Key != "welcome" {
		t.Errorf("outcome %+v with %d lots, want ack with welcome's to lot alone", out, len(lots))
	}
	if got := x.runs(); !slices.Equal(got, []string{"receipts blocked 0 [data.order_id]", "welcome expanded 2 []"}) {
		t.Errorf("flow runs %v, want receipts blocked on data.order_id and welcome expanded", got)
	}
	var run domain.FlowRun
	for _, r := range x.history.FlowRuns {
		if r.Flow.Key == "receipts" {
			run = r
		}
	}
	warn := slices.IndexFunc(x.lines(t, "flow blocked"), func(l map[string]any) bool {
		return l["level"] == "WARN" && l["project"] == "acme" && l["publication_id"] == publicationUUID &&
			l["flow_run_id"] == run.ID.String() && fmt.Sprint(l["missing"]) == "[data.order_id]"
	})
	if run.Reason != domain.FlowRunMissingData || warn < 0 {
		t.Errorf("run %+v, log %s, want missing_data and a warn with its context and paths", run, x.logs)
	}
}

func TestSystemRepublishingAnEventMovesABlockedFlowRunToExpandedButNeverBack(t *testing.T) {
	x := newExpansion(t)
	x.flow(t, "receipts", "receipt")
	body := orderPaid(t, func(m map[string]any) { m["data"] = map[string]any{} })
	put := func(required []string) {
		x.templates.UpdateTemplate(context.Background(), domain.Template{Project: "acme", Key: "receipt", Required: required,
			Content: map[string]map[string]string{"email": {"subject": "Oi"}}}, domain.AuditEntry{})
	}

	x.handle(t, body)
	put([]string{})
	x.handle(t, body)
	put([]string{"data.order_id"})
	x.handle(t, body)

	if got := x.runs(); !slices.Equal(got, []string{"receipts expanded 2 []"}) {
		t.Errorf("flow runs %v, want receipts expanded, kept so after the third expansion", got)
	}
	for _, r := range x.history.FlowRuns {
		if r.Template.Version != 2 {
			t.Errorf("run %+v, want the version of the expansion that expanded it", r)
		}
	}
}

func TestSystemPublishingAnEventWhileTheBrokerRefusesALotHasItRequeuedWithoutFlowRuns(t *testing.T) {
	x := newExpansion(t)
	x.flow(t, "receipts", "welcome", "staff")
	x.publisher.Err = errors.New("rabbitmq: publish returned: NO_ROUTE")

	out := x.handle(t, orderPaid(t, nil))

	if out != domain.Requeue || len(x.history.FlowRuns) != 0 {
		t.Errorf("outcome %+v with %d flow runs, want requeue with none", out, len(x.history.FlowRuns))
	}
}

func TestSystemPublishingAnEventWhilePostgresFailsHasItRetriedForPostgresOrDeadLetteredWhenTheDataIsRefused(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want domain.Outcome
	}{
		{outage, domain.RetryPostgres},
		{dataError, domain.DeadLetter(domain.ReasonPostgresError)},
	} {
		for _, step := range []string{"save", "publication", "flow runs"} {
			x := newExpansion(t)
			x.flow(t, "receipts", "welcome", "staff")
			switch step {
			case "save":
				x.registry.Err = tc.err
			case "publication":
				x.history.Err = tc.err
			case "flow runs":
				x.Events.history = &failingRecord{History: x.history, fail: 2, err: tc.err}
			}

			out := x.handle(t, orderPaid(t, func(m map[string]any) {
				m["to"] = []any{map[string]any{"external_id": "u9", "addresses": map[string]any{"email": "a@x.com"}, "save": true}}
			}))

			if out != tc.want || len(x.history.FlowRuns) != 0 {
				t.Errorf("%s, %v: outcome %+v with %d flow runs, want %+v with none", step, tc.err, out, len(x.history.FlowRuns), tc.want)
			}
		}
	}
}

func TestWorkerHandsEachMessageToTheHandlerOfItsType(t *testing.T) {
	x := newExpansion(t)
	w := newWorker()
	l := newLot(t)
	handle := Handler(w.DirectMessages, x.Events, l.FlowBatches, nil)

	event := handle(context.Background(), orderPaid(t, nil))
	direct := handle(context.Background(), publish(t, nil))
	batch := handle(context.Background(), l.body(nil, member("u1")))

	if event != domain.Ack || len(x.history.Publications) != 1 || len(w.history.Publications) != 1 {
		t.Errorf("outcomes %+v %+v, %d and %d publications, want each recorded by its own handler", event, direct, len(x.history.Publications), len(w.history.Publications))
	}
	if batch != domain.Ack || len(l.history.Stored) != 1 {
		t.Errorf("flow_batch outcome %+v with %d deliveries, want ack with the lot's", batch, len(l.history.Stored))
	}
}

func TestWorkerTakesAFlowBatchOver1MiBAndDeadLettersAnEventOver1MiB(t *testing.T) {
	x := newExpansion(t)
	l := newLot(t)
	handle := Handler(newWorker().DirectMessages, x.Events, l.FlowBatches, nil)
	pad := strings.Repeat("x", domain.MaxPublicationSize)

	batch := handle(context.Background(), l.body(func(b *domain.FlowBatch) { b.Data["pad"] = pad }, member("u1")))
	event := handle(context.Background(), orderPaid(t, func(m map[string]any) { m["data"] = map[string]any{"pad": pad} }))

	if batch != domain.Ack || l.sent()["a@x.com"] == nil {
		t.Errorf("flow_batch over 1 MiB: outcome %+v, sent %v, want it sent", batch, l.sent())
	}
	if event != domain.DeadLetter(domain.ReasonTooLarge) || len(x.history.Rejected) != 0 {
		t.Errorf("event over 1 MiB: outcome %+v, %d rejections, want dead_letter(too_large) without a row", event, len(x.history.Rejected))
	}
}

func TestWorkerRecordsABodyOver1MiBOfAnUnknownTypeAsUnknownType(t *testing.T) {
	w := newWorker()
	handle := Handler(w.DirectMessages, newExpansion(t).Events, newLot(t).FlowBatches, nil)
	body := publish(t, func(m map[string]any) { m["type"], m["pad"] = "notice", strings.Repeat("x", domain.MaxPublicationSize) })

	out := handle(context.Background(), body)

	if r := w.history.Rejected; out != domain.DeadLetter(domain.ReasonUnknownType) || len(r) != 1 || r[0].Project != "acme" || r[0].Reason != domain.ReasonUnknownType {
		t.Errorf("outcome %+v, rejections %+v, want dead_letter(unknown_type) with acme's row", out, r)
	}
}

// lines is each JSON log line whose msg is msg.
func (x *expansion) lines(t *testing.T, msg string) []map[string]any {
	return (&worker{logs: x.logs}).lines(t, msg)
}
