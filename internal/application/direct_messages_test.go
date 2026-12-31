package application

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
)

// mailFields is what the test's mail Provider declares as content.
var mailFields = domain.ProviderFields{Content: []domain.Field{
	{Name: "subject", Kind: domain.KindLine, Required: true},
	{Name: "html", Kind: domain.KindHTML, Required: true},
	{Name: "text", Kind: domain.KindText},
}}

// recordingNotifier is a Provider that records what it sends; fail, when set,
// decides each Send's error.
type recordingNotifier struct {
	maxAttempts     int  // what it declares
	addressOptional bool // what it declares: it reaches the Recipient without an Address
	mu              sync.Mutex
	sent            []domain.OutboundDelivery
	fail            func(domain.OutboundDelivery) error
	onSend          func(ctx context.Context) // runs inside Send, before it returns
}

func (n *recordingNotifier) Fields() domain.ProviderFields {
	f := mailFields
	f.MaxAttempts = n.maxAttempts
	f.AddressOptional = n.addressOptional
	return f
}
func (n *recordingNotifier) ValidateChannel(_, _ map[string]any) error { return nil }
func (*recordingNotifier) ParseReports(domain.ChannelConfig, http.Header, []byte) ([]domain.DeliveryReport, error) {
	return nil, domain.ErrNoReports
}
func (n *recordingNotifier) Send(ctx context.Context, _ domain.ChannelConfig, d domain.OutboundDelivery) (string, error) {
	if n.onSend != nil {
		n.onSend(ctx)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sent = append(n.sent, d)
	if n.fail != nil {
		if err := n.fail(d); err != nil {
			return "", err
		}
	}
	return "msg-" + d.Address, nil
}

func (n *recordingNotifier) addresses() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []string
	for _, d := range n.sent {
		out = append(out, d.Address)
	}
	return slices.Sorted(slices.Values(out))
}

// worker is a Direct message handler over in-memory fakes: Project acme, its
// Channels email (mail) and orphan (a Provider out of the registry), and
// HISTORY_RETENTION_DAYS 30. Its JSON log goes to logs.
type worker struct {
	*DirectMessages
	history  *portstest.History
	registry *portstest.Recipients
	notifier *recordingNotifier
	room     *recordingNotifier // a Provider that declares the Address optional
	stored   *portstest.Channels
	logs     *bytes.Buffer
}

func newWorker() *worker {
	w := &worker{history: &portstest.History{}, registry: &portstest.Recipients{}, notifier: &recordingNotifier{},
		room: &recordingNotifier{addressOptional: true}, logs: &bytes.Buffer{}}
	logger := slog.New(slog.NewJSONHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	channels := &portstest.Channels{Stored: []domain.Channel{
		{Project: "acme", Name: "email", Provider: "mail", AddressLabel: "email", Settings: map[string]any{}, Credentials: map[string]any{}},
		{Project: "acme", Name: "orphan", Provider: "gone", AddressLabel: "email", Settings: map[string]any{}, Credentials: map[string]any{}},
		{Project: "acme", Name: "text", Provider: "mail", AddressLabel: "sms", Settings: map[string]any{}, Credentials: map[string]any{}},
		{Project: "acme", Name: "room", Provider: "room", AddressLabel: "room_user_id", Settings: map[string]any{}, Credentials: map[string]any{}},
	}}
	projects := &portstest.Projects{Stored: []domain.Project{{Slug: "acme"}}}
	w.stored = channels
	w.DirectMessages = NewDirectMessages(NewAdmission(w.history, projects, 30), w.registry, NewChannelCache(channels, logger),
		map[string]ports.Notifier{"mail": w.notifier, "room": w.room}, logger)
	return w
}

const publicationUUID = "0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b"

// publish is a Direct message of acme that occurred now, with change applied.
func publish(t *testing.T, change func(m map[string]any)) []byte {
	t.Helper()
	m := map[string]any{
		"version": 2, "type": "direct_message", "project": "acme", "id": publicationUUID,
		"occurred_at": time.Now().UTC().Format(time.RFC3339Nano),
		"content":     map[string]any{"email": map[string]any{"subject": "Oi", "html": "<p>Secret body</p>"}},
		"to": []any{
			map[string]any{"external_id": "u-alice", "addresses": map[string]any{"email": "alice@example.com"}},
			map[string]any{"addresses": map[string]any{"sms": "+5511999999999"}},
			map[string]any{"external_id": "u-bob"},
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

// statuses is each stored Delivery's channel, Recipient identity, status and reason, sorted.
func (w *worker) statuses() []string {
	var out []string
	for _, d := range w.history.Stored {
		who := d.RecipientExternalID
		if who == "" {
			who = d.Address
		}
		out = append(out, strings.Join([]string{d.Channel, who, string(d.Status), string(d.Reason)}, " "))
	}
	return slices.Sorted(slices.Values(out))
}

func (w *worker) handle(t *testing.T, body []byte) domain.Outcome {
	t.Helper()
	out := w.Handle(context.Background(), body)
	for _, secret := range []string{"alice@example.com", "+5511999999999", "u-alice", "u-bob", "Secret body", providerSays} {
		if strings.Contains(w.logs.String(), secret) {
			t.Errorf("log leaks %q: %s", secret, w.logs.String())
		}
	}
	return out
}

// providerSays is the text of a Provider's error, which may echo an Address: never logged.
const providerSays = "provider says alice@example.com is unknown"

// lines is each JSON log line whose msg is msg.
func (w *worker) lines(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for raw := range bytes.Lines(w.logs.Bytes()) {
		var line map[string]any
		if err := json.Unmarshal(raw, &line); err != nil {
			t.Fatalf("log line %q is not JSON: %v", raw, err)
		}
		if line["msg"] == msg {
			out = append(out, line)
		}
	}
	return out
}

// has reports whether line carries every field of want, and none of absent.
func has(line map[string]any, want map[string]any, absent ...string) bool {
	for k, v := range want {
		if line[k] != v {
			return false
		}
	}
	for _, k := range absent {
		if _, ok := line[k]; ok {
			return false
		}
	}
	return true
}

func TestOperatorAtDebugFollowsAPublicationThroughEachDeliveryAndAttemptByItsContext(t *testing.T) {
	w := newWorker()

	w.handle(t, publish(t, nil))

	pub := uuid.MustParse(publicationUUID)
	alice := domain.DeliveryID("acme", pub, "", "e:u-alice", "email").String()
	bob := domain.DeliveryID("acme", pub, "", "e:u-bob", "email").String()
	context := map[string]any{"project": "acme", "publication_id": publicationUUID}
	sent, skipped, attempts := w.lines(t, "delivery sent"), w.lines(t, "delivery skipped"), w.lines(t, "attempt")
	if len(sent) != 1 || !has(sent[0], merge(context, map[string]any{"level": "DEBUG", "delivery_id": alice, "channel": "email",
		"provider": "mail", "attempt": 1.0}), "reason", "error") {
		t.Errorf("sent lines %v, want alice's at debug with its context", sent)
	}
	if len(skipped) != 2 || !slices.ContainsFunc(skipped, func(l map[string]any) bool {
		return has(l, merge(context, map[string]any{"level": "DEBUG", "delivery_id": bob, "channel": "email", "reason": "recipient_not_found"}), "attempt")
	}) {
		t.Errorf("skipped lines %v, want two at debug, bob's with recipient_not_found", skipped)
	}
	if len(attempts) != 1 || !has(attempts[0], merge(context, map[string]any{"level": "DEBUG", "delivery_id": alice, "provider": "mail",
		"attempt": 1.0, "result": "succeeded"}), "http_status", "provider_code", "error") {
		t.Errorf("attempt lines %v, want alice's first, succeeded, at debug", attempts)
	}
}

func merge(a, b map[string]any) map[string]any {
	m := maps.Clone(a)
	maps.Copy(m, b)
	return m
}

func TestOperatorSeesAProviderRefusalByItsReasonStatusAndCodeNeverItsText(t *testing.T) {
	for _, tc := range []struct {
		err         error
		msg, level  string
		reason      any
		status      any
		code, class any
	}{
		{&domain.ProviderError{Class: domain.ClassPermanent, HTTPStatus: 422, Code: "validation_error", Message: providerSays},
			"delivery failed", "WARN", "provider_rejected", 422.0, "validation_error", "permanent"},
		{&domain.ProviderError{Class: domain.ClassTransient, HTTPStatus: 503, Message: providerSays},
			"delivery retrying", "INFO", nil, 503.0, nil, "transient"},
		{errors.New(providerSays), "delivery retrying", "INFO", nil, nil, nil, "transient"},
	} {
		w := newWorker()
		w.notifier.fail = func(domain.OutboundDelivery) error { return tc.err }

		w.handle(t, publish(t, nil))

		want := map[string]any{"level": tc.level, "project": "acme", "publication_id": publicationUUID, "channel": "email", "provider": "mail",
			"attempt": 1.0}
		absent := []string{"error"}
		for k, v := range map[string]any{"reason": tc.reason, "http_status": tc.status, "provider_code": tc.code} {
			if v == nil {
				absent = append(absent, k)
			} else {
				want[k] = v
			}
		}
		if lines := w.lines(t, tc.msg); len(lines) != 1 || !has(lines[0], want, absent...) {
			t.Errorf("%v: %s lines %v, want one with %v and without %v", tc.err, tc.msg, lines, want, absent)
		}
		if lines := w.lines(t, "attempt"); len(lines) != 1 || lines[0]["result"] != tc.class || lines[0]["http_status"] != tc.status {
			t.Errorf("%v: attempt lines %v, want one %v with the status", tc.err, lines, tc.class)
		}
	}
}

func TestSystemPublishingADirectMessageHasItSentAndTheOutcomesRecorded(t *testing.T) {
	w := newWorker()

	out := w.handle(t, publish(t, nil))

	if out != domain.Ack {
		t.Errorf("outcome %+v, want ack", out)
	}
	want := []string{"email  skipped missing_address", "email u-alice sent ", "email u-bob skipped recipient_not_found"}
	if got := w.statuses(); !slices.Equal(got, want) {
		t.Errorf("deliveries %q, want %q", got, want)
	}
	if got := w.notifier.addresses(); !slices.Equal(got, []string{"alice@example.com"}) {
		t.Errorf("sent to %v, want alice only", got)
	}
	sent := w.notifier.sent[0]
	pub := uuid.MustParse(publicationUUID)
	if sent.ID != domain.DeliveryID("acme", pub, "", "e:u-alice", "email") || !maps.Equal(sent.Content, map[string]string{"subject": "Oi", "html": "<p>Secret body</p>"}) {
		t.Errorf("sent %+v, want alice's Delivery id and the email content", sent)
	}
	attempt := w.history.Attempts[portstest.AttemptKey{Delivery: sent.ID, Number: 1}]
	if attempt.Result != domain.ResultSucceeded || attempt.ProviderMessageID != "msg-alice@example.com" || attempt.Provider != "mail" || len(w.history.Attempts) != 1 {
		t.Errorf("attempts %+v, want one succeeded with the Provider's id", w.history.Attempts)
	}
	if p := w.history.Publications; len(p) != 1 || p[0].RecipientCount != 3 || p[0].Type != "direct_message" || p[0].ID != pub {
		t.Errorf("publications %+v, want one with 3 Recipients", p)
	}
	if d := w.history.Stored[sent.ID]; d.Address != "alice@example.com" || d.AttemptCount != 1 {
		t.Errorf("alice's Delivery %+v, want the Address sent to and 1 Attempt", d)
	}
}

func TestSystemPublishingWhatTheWorkerRefusesHasItDeadLetteredWithItsReason(t *testing.T) {
	for _, tc := range []struct {
		body []byte
		want domain.Reason
	}{
		{[]byte("not json"), domain.ReasonMalformed},
		{publish(t, func(m map[string]any) { m["pad"] = strings.Repeat("x", domain.MaxPublicationSize) }), domain.ReasonTooLarge},
		{[]byte(`{"channel":"resend","message":{"to":["alice@example.com"]}}`), domain.ReasonUnsupportedVersion},
		{publish(t, func(m map[string]any) { m["type"] = "event" }), domain.ReasonUnknownType},
		{publish(t, func(m map[string]any) { m["to"] = []any{} }), domain.ReasonInvalid},
		{publish(t, func(m map[string]any) { m["project"] = "globex" }), domain.ReasonUnknownProject},
		{publish(t, func(m map[string]any) { m["occurred_at"] = "2020-01-01T00:00:00Z" }), domain.ReasonOutOfWindow},
	} {
		w := newWorker()

		out := w.handle(t, tc.body)

		if out != domain.DeadLetter(tc.want) || w.history.Writes != 0 || len(w.notifier.sent) != 0 {
			t.Errorf("%s: outcome %+v, %d writes, %d sends, want dead_letter(%s) with nothing written nor sent", tc.want, out, w.history.Writes, len(w.notifier.sent), tc.want)
		}
		if lines := w.lines(t, "publication dead-lettered"); len(lines) != 1 || !has(lines[0], map[string]any{"level": "WARN", "reason": string(tc.want)}) {
			t.Errorf("%s: log %s, want a warn with the reason", tc.want, w.logs.String())
		}
	}
}

func TestOperatorSeesTheProjectAndPublicationIDOfADeadLetterWhenTheyCame(t *testing.T) {
	w := newWorker()

	w.handle(t, publish(t, func(m map[string]any) { m["project"] = "globex" }))

	if lines := w.lines(t, "publication dead-lettered"); len(lines) != 1 ||
		!has(lines[0], map[string]any{"reason": "unknown_project", "project": "globex", "publication_id": publicationUUID}) {
		t.Errorf("log %s, want the reason with project and publication_id", w.logs.String())
	}
}

func TestSystemRepublishingADeliveredDirectMessageHasNothingSentNorWrittenAgain(t *testing.T) {
	w := newWorker()
	body := publish(t, nil)
	w.handle(t, body)
	writes := w.history.Writes

	out := w.handle(t, body)

	if out != domain.Ack || w.history.Writes != writes || len(w.notifier.sent) != 1 {
		t.Errorf("outcome %+v, %d writes after %d, %d sends, want ack without writing nor sending again", out, w.history.Writes, writes, len(w.notifier.sent))
	}
}

// register stores in acme's registry each Recipient's Addresses, by external_id.
func (w *worker) register(addresses map[string]map[string]string) {
	for id, a := range addresses {
		w.registry.Stored = append(w.registry.Stored, domain.RegisteredRecipient{Project: "acme", ExternalID: id, Addresses: a, Attributes: map[string]any{}})
	}
}

// deliveredTo is each stored Delivery's channel, Recipient identity, status, reason and Address, sorted.
func (w *worker) deliveredTo() []string {
	var out []string
	for _, d := range w.history.Stored {
		out = append(out, strings.Join([]string{d.Channel, cmp.Or(d.RecipientExternalID, "-"), string(d.Status), cmp.Or(string(d.Reason), "-"), cmp.Or(d.Address, "-")}, " "))
	}
	return slices.Sorted(slices.Values(out))
}

// twoChannels is content for email (label email) and text (label sms).
var twoChannels = map[string]any{"email": map[string]any{"subject": "Oi", "html": "<p>x</p>"}, "text": map[string]any{"subject": "Oi", "html": "<p>x</p>"}}

func TestRecipientGetsTheInlineAddressOfAChannelsLabelElseTheRegisteredOneElseItsDeliverySkipped(t *testing.T) {
	w := newWorker()
	w.register(map[string]map[string]string{"u-reg": {"email": "reg@x.com", "sms": "+55reg"}, "u-sms-only": {"sms": "+55only"}})

	out := w.handle(t, publish(t, func(m map[string]any) {
		m["content"] = twoChannels
		m["to"] = []any{
			map[string]any{"external_id": "u-reg", "addresses": map[string]any{"email": "inline@x.com"}},
			map[string]any{"external_id": "u-sms-only"},
			map[string]any{"external_id": "u-ghost"},
			map[string]any{"external_id": "u-unregistered", "addresses": map[string]any{"email": "un@x.com"}},
			map[string]any{"addresses": map[string]any{"sms": "+55anon"}},
		}
	}))

	if out != domain.Ack {
		t.Errorf("outcome %+v, want ack", out)
	}
	want := []string{
		"email - skipped missing_address -",           // no external_id, inline only in another label
		"email u-ghost skipped recipient_not_found -", // not registered, no inline Address
		"email u-reg sent - inline@x.com",             // the inline wins on its label
		"email u-sms-only skipped missing_address -",  // registered, no Address in the label
		"email u-unregistered sent - un@x.com",
		"text - sent - +55anon",
		"text u-ghost skipped recipient_not_found -",
		"text u-reg sent - +55reg", // the other labels come from the registry
		"text u-sms-only sent - +55only",
		"text u-unregistered skipped missing_address -", // not registered, inline only in another label
	}
	if got := w.deliveredTo(); !slices.Equal(got, want) {
		t.Errorf("deliveries\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := w.notifier.addresses(); !slices.Equal(got, []string{"+55anon", "+55only", "+55reg", "inline@x.com", "un@x.com"}) {
		t.Errorf("sent to %v", got)
	}
}

func TestSystemPublishingWithEveryAddressInlineHasTheRegistryNeverRead(t *testing.T) {
	inline := func(m map[string]any) {
		m["content"] = twoChannels
		m["to"] = []any{
			map[string]any{"external_id": "u-1", "addresses": map[string]any{"email": "1@x.com", "sms": "+551"}},
			map[string]any{"addresses": map[string]any{"email": "2@x.com"}}, // no external_id: never looked up
		}
	}
	w := newWorker()

	w.handle(t, publish(t, inline))

	if n := w.registry.AddressReads.Load(); n != 0 {
		t.Errorf("%d registry reads, want none", n)
	}
	w = newWorker()

	w.handle(t, publish(t, func(m map[string]any) {
		inline(m)
		m["to"] = append(m["to"].([]any), map[string]any{"external_id": "u-3", "addresses": map[string]any{"email": "3@x.com"}},
			map[string]any{"external_id": "u-4"})
	}))

	if n := w.registry.AddressReads.Load(); n != 1 {
		t.Errorf("%d registry reads, want one for u-3 and u-4", n)
	}
}

func TestSystemSavingRecipientsThroughAPublicationRegistersThemBeforeTheLookupWithoutAnAuditLine(t *testing.T) {
	w := newWorker()
	w.registry.Stored = []domain.RegisteredRecipient{{Project: "acme", ExternalID: "u-old", Addresses: map[string]string{"email": "old@x.com"},
		Attributes: map[string]any{"plan": "free", "keep": true}}}

	out := w.handle(t, publish(t, func(m map[string]any) {
		m["to"] = []any{
			map[string]any{"external_id": "u-new", "save": true, "attributes": map[string]any{"plan": "pro"}},
			map[string]any{"external_id": "u-old", "save": true, "addresses": map[string]any{"sms": "+55old"}, "attributes": map[string]any{"plan": nil, "tier": 1}},
			map[string]any{"external_id": "u-unsaved", "addresses": map[string]any{"sms": "+55no"}},
		}
	}))

	if out != domain.Ack {
		t.Errorf("outcome %+v, want ack", out)
	}
	want := []string{
		"email u-new skipped missing_address -", // registered by its save, without an email: not recipient_not_found
		"email u-old sent - old@x.com",
		"email u-unsaved skipped missing_address -",
	}
	if got := w.deliveredTo(); !slices.Equal(got, want) {
		t.Errorf("deliveries %q, want %q", got, want)
	}
	registry := map[string][2]any{}
	for _, r := range w.registry.Stored {
		registry[r.ExternalID] = [2]any{r.Addresses, r.Attributes}
	}
	wantRegistry := map[string][2]any{
		"u-new": {map[string]string{}, map[string]any{"plan": "pro"}},
		"u-old": {map[string]string{"email": "old@x.com", "sms": "+55old"}, map[string]any{"keep": true, "tier": json.Number("1")}},
	}
	if !reflect.DeepEqual(registry, wantRegistry) {
		t.Errorf("registry %v, want %v", registry, wantRegistry)
	}
	if len(w.registry.Audit) != 0 {
		t.Errorf("audit %v, want none: the save is the worker's write", w.registry.Audit)
	}
}

func TestSystemPatchingARecipientBetweenTwoRoundsOfAPublicationKeepsThePatchOverItsSave(t *testing.T) {
	w := newWorker()
	w.notifier.fail = func(domain.OutboundDelivery) error { return errors.New("timeout") }
	body := publish(t, func(m map[string]any) {
		m["to"] = []any{map[string]any{"external_id": "u-1", "save": true, "addresses": map[string]any{"email": "first@x.com"}}}
	})
	if out := w.handle(t, body); out != domain.RetryAttempt(1) {
		t.Fatalf("first round %+v, want retry(attempt, 1)", out)
	}
	patch := map[string]any{"email": "patched@x.com"}
	if _, err := w.registry.PatchRecipient(context.Background(), "acme", "u-1", domain.RecipientPatch{Addresses: &patch}, domain.AuditEntry{}); err != nil {
		t.Fatal(err)
	}
	w.notifier.fail = nil

	w.handle(t, body)

	if got := w.registry.Stored[0].Addresses["email"]; got != "patched@x.com" {
		t.Errorf("registered email %q after the second round, want the PATCH's", got)
	}
	if got := w.deliveredTo(); !slices.Equal(got, []string{"email u-1 sent - first@x.com"}) {
		t.Errorf("deliveries %q, want sent to the inline Address", got)
	}
}

func TestSystemPublishingWhilePostgresFailsOnTheRegistryHasThePublicationRetriedForPostgres(t *testing.T) {
	for name, to := range map[string]any{
		"save":   []any{map[string]any{"external_id": "u-1", "save": true, "addresses": map[string]any{"email": "a@x.com"}}},
		"lookup": []any{map[string]any{"external_id": "u-1"}},
	} {
		w := newWorker()
		w.registry.Err = outage

		out := w.handle(t, publish(t, func(m map[string]any) { m["to"] = to }))

		if out != domain.RetryPostgres || w.history.Writes != 0 {
			t.Errorf("%s: outcome %+v with %d writes, want retry(postgres) with nothing written", name, out, w.history.Writes)
		}
	}
}

// unstorableRegistry is a registry whose store cannot hold the attributes saved.
type unstorableRegistry struct{ *portstest.Recipients }

func (unstorableRegistry) SaveRecipients(context.Context, string, map[string]domain.RecipientPatch, time.Time) error {
	return domain.FieldErrors{{Field: "attributes", Rule: "range"}}
}

func TestSystemSavingAttributesTheStoreCannotHoldHasThePublicationRejectedNotRetried(t *testing.T) {
	w := newWorker()
	w.recipients = unstorableRegistry{w.registry}

	out := w.handle(t, publish(t, func(m map[string]any) {
		m["to"] = []any{map[string]any{"external_id": "u-1", "save": true, "attributes": map[string]any{"n": json.Number("1e99")}}} // the envelope keeps it: the store is the backstop
	}))

	if out != domain.DeadLetter(domain.ReasonInvalid) || len(w.history.Stored) != 0 {
		t.Errorf("outcome %+v with deliveries %v, want dead_letter(invalid) with none", out, w.history.Stored)
	}
	want := domain.FieldErrors{{Field: "to.attributes", Rule: "range"}}
	if r := w.history.Rejected; len(r) != 1 || r[0].Reason != domain.ReasonInvalid || !reflect.DeepEqual(r[0].Errors, want) {
		t.Errorf("rejected %+v, want one invalid with %v", r, want)
	}
}

// attributesWithKeys is an attributes value with n keys.
func attributesWithKeys(n int) map[string]any {
	out := map[string]any{}
	for i := range n {
		out[fmt.Sprintf("k%04d", i)] = i
	}
	return out
}

func TestSystemPublishingAttributesOver1000ItemsHasThePublicationRejectedAtTheirPath(t *testing.T) {
	w := newWorker()
	tags := make([]any, domain.MaxItems+1)
	for i := range tags {
		tags[i] = "t"
	}

	out := w.handle(t, publish(t, func(m map[string]any) {
		m["to"] = []any{
			map[string]any{"external_id": "u-1", "attributes": attributesWithKeys(domain.MaxItems)},
			map[string]any{"external_id": "u-2", "attributes": map[string]any{"tags": tags}},
		}
	}))

	if out != domain.DeadLetter(domain.ReasonInvalid) || len(w.history.Stored) != 0 {
		t.Errorf("outcome %+v with deliveries %v, want dead_letter(invalid) with none", out, w.history.Stored)
	}
	want := domain.FieldErrors{{Field: "to[1].attributes.tags", Rule: "too_many_items"}}
	if r := w.history.Rejected; len(r) != 1 || !reflect.DeepEqual(r[0].Errors, want) {
		t.Errorf("rejected %+v, want one with %v", r, want)
	}
}

// 900 keys registered and 200 saved pass the envelope alone and sum 1,100.
func TestSystemSavingAttributesWhoseMergePasses1000KeysHasThePublicationRejectedAndNothingSaved(t *testing.T) {
	w := newWorker()
	full := attributesWithKeys(900)
	w.registry.Stored = []domain.RegisteredRecipient{{Project: "acme", ExternalID: "u-z", Addresses: map[string]string{"email": "z@x.com"}, Attributes: full}}
	added := map[string]any{}
	for i := range 200 {
		added[fmt.Sprintf("new%d", i)] = true
	}

	out := w.handle(t, publish(t, func(m map[string]any) {
		m["to"] = []any{
			map[string]any{"external_id": "u-a", "save": true, "attributes": map[string]any{"plan": "pro"}}, // saved first, by external_id
			map[string]any{"external_id": "u-z", "save": true, "attributes": added},
		}
	}))

	if out != domain.DeadLetter(domain.ReasonInvalid) || len(w.history.Stored) != 0 {
		t.Errorf("outcome %+v with deliveries %v, want dead_letter(invalid) with none", out, w.history.Stored)
	}
	want := domain.FieldErrors{{Field: "to[1].attributes", Rule: "too_many_items"}}
	if r := w.history.Rejected; len(r) != 1 || r[0].Reason != domain.ReasonInvalid || !reflect.DeepEqual(r[0].Errors, want) {
		t.Errorf("rejected %+v, want one invalid with %v", r, want)
	}
	if got := w.registry.Stored; len(got) != 1 || !reflect.DeepEqual(got[0].Attributes, attributesWithKeys(900)) {
		t.Errorf("registry %d Recipients, want u-z alone and unchanged", len(got))
	}
}

// failingRecord is the in-memory history whose Record number fail (1-based) fails with err.
type failingRecord struct {
	*portstest.History
	calls, fail int
	err         error // outage when nil
}

func (f *failingRecord) Record(ctx context.Context, batch domain.HistoryBatch) error {
	if f.calls++; f.calls == f.fail {
		return cmp.Or(f.err, outage)
	}
	return f.History.Record(ctx, batch)
}

func TestSystemPublishingWhilePostgresFailsHasThePublicationRetriedForPostgres(t *testing.T) {
	for _, step := range []string{"project", "deliveries", "channels", "second record"} { // the first record: below, with the reservations
		w := newWorker()
		switch step {
		case "project":
			w.projects = failingProjects{}
		case "channels":
			w.DirectMessages.channels = NewChannelCache(failingChannels{}, slog.New(slog.DiscardHandler))
		case "deliveries":
			w.history.Err = outage
		case "second record":
			w.DirectMessages.history = &failingRecord{History: w.history, fail: 2}
		}

		out := w.handle(t, publish(t, nil))

		if out != domain.RetryPostgres {
			t.Errorf("%s: outcome %+v, want retry(postgres)", step, out)
		}
		if !strings.Contains(w.logs.String(), `"level":"ERROR"`) {
			t.Errorf("%s: log %s, want an error", step, w.logs.String())
		}
	}
}

// outage is the error the Postgres adapter gives when Postgres is down; dataError,
// one it refuses the data with, which every redelivery would meet again;
// postgresFailures, each with the outcome a handler owes it.
var (
	outage           = fmt.Errorf("%w: connection reset", ports.ErrPostgresTransient)
	dataError        = errors.New(`ERROR: duplicate key value violates unique constraint "publications_pkey" (SQLSTATE 23505)`)
	postgresFailures = []struct {
		err  error
		want domain.Outcome
	}{
		{outage, domain.RetryPostgres},
		{dataError, domain.DeadLetter(domain.ReasonPostgresError)},
	}
)

func TestSystemPublishingWhatPostgresRefusesHasItDeadLetteredAsPostgresErrorInsteadOfPausingTheWorker(t *testing.T) {
	for _, step := range []string{"deliveries", "first record"} {
		w := newWorker()
		switch step {
		case "deliveries":
			w.history.Err = dataError
		case "first record":
			w.DirectMessages.history = &failingRecord{History: w.history, fail: 1, err: dataError}
		}

		out := w.handle(t, publish(t, nil))

		if out != domain.DeadLetter(domain.ReasonPostgresError) {
			t.Errorf("%s: outcome %+v, want dead_letter(postgres_error)", step, out)
		}
		logs := w.logs.String()
		if !strings.Contains(logs, `"level":"ERROR"`) || !strings.Contains(logs, "23505") || strings.Contains(logs, "Secret body") {
			t.Errorf("%s: log %s, want an error carrying the error, never the body", step, logs)
		}
	}
}

type failingProjects struct{ *portstest.Projects }

func (failingProjects) Project(context.Context, string) (domain.Project, error) {
	return domain.Project{}, outage
}

type failingChannels struct{ *portstest.Channels }

func (failingChannels) ChannelsByName(context.Context, string, []string) ([]domain.Channel, error) {
	return nil, outage
}

func TestSystemPublishingToChannelsTheProjectCannotUseHasThoseDeliveriesFailedAndTheOthersSent(t *testing.T) {
	w := newWorker()

	out := w.handle(t, publish(t, func(m map[string]any) {
		m["content"] = map[string]any{"email": map[string]any{"subject": "Oi", "html": "x"}, "nao-existe": map[string]any{}, "orphan": map[string]any{"subject": "Oi", "html": "x"}}
		m["to"] = []any{map[string]any{"external_id": "u-alice", "addresses": map[string]any{"email": "alice@example.com"}}}
	}))

	want := []string{"email u-alice sent ", "nao-existe u-alice failed channel_not_configured", "orphan u-alice failed channel_not_configured"}
	if got := w.statuses(); out != domain.Ack || !slices.Equal(got, want) {
		t.Errorf("outcome %+v, deliveries %q, want ack and %q", out, got, want)
	}
}

func TestSystemPublishingContentTheProviderRefusesHasThatChannelsDeliveriesFailed(t *testing.T) {
	for name, content := range map[string]map[string]any{
		"unknown field":    {"subject": "Oi", "html": "x", "body": "x"},
		"required absent":  {"subject": "Oi"},
		"required empty":   {"subject": "", "html": "x"},
		"value not string": {"subject": "Oi", "html": 42},
	} {
		w := newWorker()

		w.handle(t, publish(t, func(m map[string]any) { m["content"] = map[string]any{"email": content} }))

		want := []string{"email  failed invalid_content", "email u-alice failed invalid_content", "email u-bob failed invalid_content"}
		if got := w.statuses(); !slices.Equal(got, want) || len(w.notifier.sent) != 0 {
			t.Errorf("%s: deliveries %q, %d sends, want %q and nothing sent", name, got, len(w.notifier.sent), want)
		}
	}
}

func TestRecipientNeverGetsALineBreakInAOneLineField(t *testing.T) {
	w := newWorker()

	w.handle(t, publish(t, func(m map[string]any) {
		m["content"] = map[string]any{"email": map[string]any{"subject": "Oi\r\nBcc: x", "html": "<p>\r\n</p>", "text": "a\nb"}}
	}))

	if got := w.notifier.sent[0].Content; got["subject"] != "OiBcc: x" || got["html"] != "<p>\r\n</p>" || got["text"] != "a\nb" {
		t.Errorf("sent %q, want CR and LF removed from subject only", got)
	}
}

func TestSystemSendingThroughAProviderThatRefusesGetsTheDeliveryRetriedOrFailedByTheErrorClass(t *testing.T) {
	for _, tc := range []struct {
		err    error
		result domain.AttemptResult
		status domain.DeliveryStatus
		reason domain.DeliveryReason
		out    domain.Outcome
	}{
		{&domain.ProviderError{Class: domain.ClassPermanent, HTTPStatus: 422, Code: "validation_error", Message: "bad to"}, "permanent", domain.StatusFailed, domain.ProviderRejected, domain.Ack},
		{&domain.ProviderError{Class: domain.ClassTransient, HTTPStatus: 503, Message: "down"}, "transient", domain.StatusRetrying, "", domain.RetryAttempt(1)},
		{&domain.ProviderError{Class: domain.ClassRateLimited, HTTPStatus: 429, Message: "slow down"}, "rate_limited", domain.StatusRetrying, "", domain.RetryAttempt(1)},
		{errors.New("dial tcp: i/o timeout"), "transient", domain.StatusRetrying, "", domain.RetryAttempt(1)},
	} {
		w := newWorker()
		w.notifier.fail = func(domain.OutboundDelivery) error { return tc.err }

		out := w.handle(t, publish(t, nil))

		id := domain.DeliveryID("acme", uuid.MustParse(publicationUUID), "", "e:u-alice", "email")
		d, a := w.history.Stored[id], w.history.Attempts[portstest.AttemptKey{Delivery: id, Number: 1}]
		if out != tc.out || d.Status != tc.status || d.Reason != tc.reason || a.Result != tc.result {
			t.Errorf("%v: outcome %+v, delivery %s %q, attempt %s, want %+v, %s %q and attempt %s", tc.err, out, d.Status, d.Reason, a.Result, tc.out, tc.status, tc.reason, tc.result)
		}
		var perr *domain.ProviderError
		if errors.As(tc.err, &perr) && (a.HTTPStatus != perr.HTTPStatus || a.ProviderCode != perr.Code || a.Error != perr.Message) {
			t.Errorf("%v: attempt %+v, want the status, code and message", tc.err, a)
		}
		if strings.Contains(w.logs.String(), "bad to") || strings.Contains(w.logs.String(), "slow down") {
			t.Errorf("log leaks the Provider's error: %s", w.logs.String())
		}
	}
}

func TestWorkerRedeliveringAPublicationResendsWhatWasLeftSendingUpTo8Attempts(t *testing.T) {
	w := newWorker()
	body := publish(t, func(m map[string]any) {
		m["to"] = []any{
			map[string]any{"external_id": "u-alice", "addresses": map[string]any{"email": "alice@example.com"}},
			map[string]any{"external_id": "u-carol", "addresses": map[string]any{"email": "carol@example.com"}},
			map[string]any{"external_id": "u-dave", "addresses": map[string]any{"email": "dave@example.com"}},
		}
	})
	pub, _ := domain.ParseDirectMessage(body)
	stored := func(who string, status domain.DeliveryStatus, attempts int) {
		id := domain.DeliveryID("acme", pub.ID, "", "e:"+who, "email")
		w.history.Record(context.Background(), domain.HistoryBatch{Deliveries: []domain.DeliveryRecord{{ID: id, OccurredAt: pub.OccurredAt,
			Project: "acme", PublicationID: pub.ID, Channel: "email", RecipientExternalID: who, Address: who + "@example.com", Status: status, AttemptCount: attempts}}})
	}
	stored("u-alice", domain.StatusSending, 3)
	stored("u-carol", domain.StatusSending, 8)
	stored("u-dave", domain.StatusSkipped, 0)

	out := w.handle(t, body)

	want := []string{"email u-alice sent ", "email u-carol failed attempts_exhausted", "email u-dave skipped "}
	if got := w.statuses(); out != domain.Ack || !slices.Equal(got, want) {
		t.Errorf("outcome %+v, deliveries %q, want ack and %q", out, got, want)
	}
	if got := w.notifier.addresses(); !slices.Equal(got, []string{"alice@example.com"}) {
		t.Errorf("sent to %v, want alice only", got)
	}
	alice := domain.DeliveryID("acme", pub.ID, "", "e:u-alice", "email")
	if a, ok := w.history.Attempts[portstest.AttemptKey{Delivery: alice, Number: 4}]; !ok || a.Result != domain.ResultSucceeded || w.history.Stored[alice].AttemptCount != 4 {
		t.Errorf("attempts %+v, want alice's 4th succeeded", w.history.Attempts)
	}
	if carol := w.history.Stored[domain.DeliveryID("acme", pub.ID, "", "e:u-carol", "email")]; carol.Address != "u-carol@example.com" {
		t.Errorf("carol %+v, want the Address she was sent to kept", carol)
	}
}

func TestSystemPublishingAtTheEdgesOfTheWindowHasItAcceptedJustInside(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		for _, tc := range []struct {
			at   time.Time
			want domain.Outcome
		}{
			{now.Add(-30 * 24 * time.Hour), domain.Ack},
			{now.Add(-30*24*time.Hour - time.Microsecond), domain.DeadLetter(domain.ReasonOutOfWindow)},
			{now.Add(7 * 24 * time.Hour), domain.Ack},
			{now.Add(7*24*time.Hour + time.Microsecond), domain.DeadLetter(domain.ReasonOutOfWindow)},
		} {
			w := newWorker()
			out := w.handle(t, publish(t, func(m map[string]any) { m["occurred_at"] = tc.at.Format(time.RFC3339Nano) }))
			if out != tc.want {
				t.Errorf("occurred_at %v (now %v): outcome %+v, want %+v", tc.at, now, out, tc.want)
			}
		}
	})
}

func TestWorkerStoppingMidPublicationFinishesTheSendInFlightRecordsItAndRequeuesTheRest(t *testing.T) {
	w := newWorker()
	ctx, stop := context.WithCancel(context.Background())
	var sendCtxErr error
	w.notifier.onSend = func(sendCtx context.Context) {
		stop() // SIGTERM arrives while the first send is in flight
		sendCtxErr = sendCtx.Err()
	}
	body := publish(t, func(m map[string]any) {
		m["to"] = []any{
			map[string]any{"external_id": "u-alice", "addresses": map[string]any{"email": "alice@example.com"}},
			map[string]any{"external_id": "u-carol", "addresses": map[string]any{"email": "carol@example.com"}},
		}
	})

	out := w.Handle(ctx, body)

	want := []string{"email u-alice sent ", "email u-carol sending "}
	if got := w.statuses(); out != domain.Requeue || !slices.Equal(got, want) || len(w.notifier.sent) != 1 {
		t.Errorf("outcome %+v, deliveries %q, %d sends, want requeue, %q and one send", out, got, len(w.notifier.sent), want)
	}
	if sendCtxErr != nil {
		t.Errorf("the send in flight saw %v, want it left to finish", sendCtxErr)
	}
}

func TestWorkerKeepsAProjectItFoundWithoutAskingAgain(t *testing.T) {
	w := newWorker()
	counted := &countedProjects{Projects: w.projects}
	w.projects = counted

	w.handle(t, publish(t, nil))
	w.handle(t, publish(t, func(m map[string]any) { m["id"] = uuid.New().String() }))

	if counted.calls != 1 {
		t.Errorf("asked %d times, want once", counted.calls)
	}
}

type countedProjects struct {
	ports.Projects
	calls int
}

func (c *countedProjects) Project(ctx context.Context, slug string) (domain.Project, error) {
	c.calls++
	return c.Projects.Project(ctx, slug)
}

func TestSystemPublishingWhatTheWorkerRefusesSeesWhyWhenItsProjectExists(t *testing.T) {
	id := uuid.MustParse(publicationUUID)
	invalid := domain.FieldErrors{{Field: "to", Rule: "min"}}
	for _, tc := range []struct {
		name string
		body []byte
		want []domain.RejectedPublication // ReceivedAt is not compared
	}{
		{"malformed", []byte(`{"project":"acme"`), nil},
		{"too_large", publish(t, func(m map[string]any) { m["pad"] = strings.Repeat("x", domain.MaxPublicationSize) }), nil},
		{"unsupported_version", publish(t, func(m map[string]any) { m["version"] = 1 }),
			[]domain.RejectedPublication{{Project: "acme", PublicationID: &id, Reason: domain.ReasonUnsupportedVersion}}},
		{"unknown_type without id", publish(t, func(m map[string]any) { m["type"] = "event"; delete(m, "id") }),
			[]domain.RejectedPublication{{Project: "acme", Reason: domain.ReasonUnknownType}}},
		{"invalid", publish(t, func(m map[string]any) { m["to"] = []any{} }),
			[]domain.RejectedPublication{{Project: "acme", PublicationID: &id, Reason: domain.ReasonInvalid, Errors: invalid}}},
		{"out_of_window", publish(t, func(m map[string]any) { m["occurred_at"] = "2020-01-01T00:00:00Z" }),
			[]domain.RejectedPublication{{Project: "acme", PublicationID: &id, Reason: domain.ReasonOutOfWindow}}},
		{"unknown_project", publish(t, func(m map[string]any) { m["project"] = "globex" }), nil},
		{"project of another Project, invalid", publish(t, func(m map[string]any) { m["project"] = "globex"; m["to"] = []any{} }), nil},
		{"project not a string", publish(t, func(m map[string]any) { m["project"] = 7; m["to"] = []any{} }), nil},
	} {
		w := newWorker()
		before := time.Now()

		out := w.handle(t, tc.body)

		if out.Kind != domain.OutcomeDeadLetter {
			t.Errorf("%s: outcome %+v, want dead_letter", tc.name, out)
		}
		for i := range w.history.Rejected {
			if r := &w.history.Rejected[i]; r.ReceivedAt.Before(before) || r.ReceivedAt.After(time.Now()) {
				t.Errorf("%s: received_at %v, want now", tc.name, r.ReceivedAt)
			} else {
				r.ReceivedAt = time.Time{}
			}
		}
		if got := w.history.Rejected; len(got) != len(tc.want) || (len(got) == 1 && !reflect.DeepEqual(got, tc.want)) {
			t.Errorf("%s: recorded %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestSystemPublishingWhatTheWorkerRefusesWhilePostgresFailsHasItRetriedForPostgresNotLost(t *testing.T) {
	for _, step := range []string{"project", "reject"} {
		w := newWorker()
		switch step {
		case "project":
			w.projects = failingProjects{}
		case "reject":
			w.history.Err = outage
		}

		out := w.handle(t, publish(t, func(m map[string]any) { m["version"] = 1 }))

		if out != domain.RetryPostgres {
			t.Errorf("%s: outcome %+v, want retry(postgres)", step, out)
		}
		if !strings.Contains(w.logs.String(), `"level":"ERROR"`) {
			t.Errorf("%s: log %s, want an error", step, w.logs.String())
		}
	}
}

// threeRecipients is a Direct message to alice, carol and dave on email.
func threeRecipients(t *testing.T) []byte {
	return publish(t, func(m map[string]any) {
		m["to"] = []any{
			map[string]any{"external_id": "u-alice", "addresses": map[string]any{"email": "alice@example.com"}},
			map[string]any{"external_id": "u-carol", "addresses": map[string]any{"email": "carol@example.com"}},
			map[string]any{"external_id": "u-dave", "addresses": map[string]any{"email": "dave@example.com"}},
		}
	})
}

// store records who's email Delivery of body as a previous round left it.
func (w *worker) store(t *testing.T, body []byte, who string, status domain.DeliveryStatus, attempts int) uuid.UUID {
	t.Helper()
	pub, _ := domain.ParseDirectMessage(body)
	id := domain.DeliveryID("acme", pub.ID, "", "e:"+who, "email")
	w.history.Record(context.Background(), domain.HistoryBatch{Deliveries: []domain.DeliveryRecord{{ID: id, OccurredAt: pub.OccurredAt,
		Project: "acme", PublicationID: pub.ID, Channel: "email", RecipientExternalID: who, Address: who + "@example.com", Status: status, AttemptCount: attempts}}})
	return id
}

func TestSystemWhoseProviderFailsAgainRetriesTheWholePublicationByItsFurthestAttempt(t *testing.T) {
	w := newWorker()
	w.notifier.fail = func(domain.OutboundDelivery) error {
		return &domain.ProviderError{Class: domain.ClassTransient, HTTPStatus: 503, Message: "down"}
	}
	body := threeRecipients(t)
	alice := w.store(t, body, "u-alice", domain.StatusRetrying, 3)
	w.store(t, body, "u-dave", domain.StatusSent, 1)

	out := w.handle(t, body)

	want := []string{"email u-alice retrying ", "email u-carol retrying ", "email u-dave sent "}
	if got := w.statuses(); out != domain.RetryAttempt(4) || !slices.Equal(got, want) {
		t.Errorf("outcome %+v, deliveries %q, want retry(attempt, 4) and %q", out, got, want)
	}
	if a, ok := w.history.Attempts[portstest.AttemptKey{Delivery: alice, Number: 4}]; !ok || a.Result != "transient" {
		t.Errorf("attempts %+v, want alice's 4th transient", w.history.Attempts)
	}
	if n := strings.Count(w.logs.String(), `"level":"INFO","msg":"delivery retrying"`); n != 2 {
		t.Errorf("log %s, want an info per Delivery retrying", w.logs.String())
	}
	if !strings.Contains(w.logs.String(), `"channel":"email","provider":"mail","attempt":4`) {
		t.Errorf("log %s, want the channel and the Attempt number", w.logs.String())
	}
}

func TestSystemWhoseProviderFailsTheLastAttemptHasTheDeliveryFailedAttemptsExhausted(t *testing.T) {
	w := newWorker()
	w.notifier.fail = func(domain.OutboundDelivery) error { return errors.New("dial tcp: i/o timeout") }
	body := publish(t, nil)
	alice := w.store(t, body, "u-alice", domain.StatusRetrying, 7)

	out := w.handle(t, body)

	d, a := w.history.Stored[alice], w.history.Attempts[portstest.AttemptKey{Delivery: alice, Number: 8}]
	if out != domain.Ack || d.Status != domain.StatusFailed || d.Reason != domain.AttemptsExhausted || a.Result != "transient" {
		t.Errorf("outcome %+v, delivery %s %s, attempt 8 %q, want ack, failed attempts_exhausted and attempt 8 transient", out, d.Status, d.Reason, a.Result)
	}
	if !strings.Contains(w.logs.String(), `"level":"WARN","msg":"delivery failed"`) || !strings.Contains(w.logs.String(), `"reason":"attempts_exhausted"`) {
		t.Errorf("log %s, want a warn with attempts_exhausted", w.logs.String())
	}
}

func TestWorkerStoppingAfterADeliveryWentToRetryingReturnsTheRetryNotTheRequeue(t *testing.T) {
	w := newWorker()
	ctx, stop := context.WithCancel(context.Background())
	w.notifier.fail = func(domain.OutboundDelivery) error { stop(); return errors.New("connection reset") }
	body := publish(t, func(m map[string]any) {
		m["to"] = []any{
			map[string]any{"external_id": "u-alice", "addresses": map[string]any{"email": "alice@example.com"}},
			map[string]any{"external_id": "u-carol", "addresses": map[string]any{"email": "carol@example.com"}},
		}
	})

	out := w.Handle(ctx, body)

	want := []string{"email u-alice retrying ", "email u-carol sending "}
	if got := w.statuses(); out != domain.RetryAttempt(1) || !slices.Equal(got, want) {
		t.Errorf("outcome %+v, deliveries %q, want retry(attempt, 1) and %q", out, got, want)
	}
}

func TestSystemOnAProviderAllowing3AttemptsHasTheDeliveryFailedOnTheThird(t *testing.T) {
	w := newWorker()
	w.notifier.maxAttempts = 3
	w.notifier.fail = func(domain.OutboundDelivery) error { return errors.New("connection reset") }
	body := publish(t, nil)
	alice := domain.DeliveryID("acme", uuid.MustParse(publicationUUID), "", "e:u-alice", "email")

	var outs []domain.Outcome
	for range 3 {
		outs = append(outs, w.handle(t, body))
	}

	want := []domain.Outcome{domain.RetryAttempt(1), domain.RetryAttempt(2), domain.Ack}
	if d := w.history.Stored[alice]; !slices.Equal(outs, want) || d.Status != domain.StatusFailed || d.Reason != domain.AttemptsExhausted || d.AttemptCount != 3 {
		t.Errorf("outcomes %+v, alice %s %s after %d Attempts, want %+v and failed attempts_exhausted after 3", outs, d.Status, d.Reason, d.AttemptCount, want)
	}
}

func TestSystemWhoseChannelWasRepointedToAProviderAllowingFewerAttemptsHasThoseAlreadyPastItFailed(t *testing.T) {
	w := newWorker()
	w.notifier.maxAttempts = 3 // the Provider the Channel points to now
	body := threeRecipients(t)
	alice := w.store(t, body, "u-alice", domain.StatusRetrying, 5)
	w.store(t, body, "u-carol", domain.StatusSending, 3)
	w.store(t, body, "u-dave", domain.StatusRetrying, 2)

	out := w.handle(t, body)

	want := []string{"email u-alice failed attempts_exhausted", "email u-carol failed attempts_exhausted", "email u-dave sent "}
	if got := w.statuses(); out != domain.Ack || !slices.Equal(got, want) {
		t.Errorf("outcome %+v, deliveries %q, want ack and %q", out, got, want)
	}
	if got := w.notifier.addresses(); !slices.Equal(got, []string{"dave@example.com"}) {
		t.Errorf("sent to %v, want dave only", got)
	}
	if _, ok := w.history.Attempts[portstest.AttemptKey{Delivery: alice, Number: 6}]; ok {
		t.Errorf("attempts %+v, want none for alice", w.history.Attempts)
	}
	if n := strings.Count(w.logs.String(), `"level":"WARN","msg":"delivery failed"`); n != 2 {
		t.Errorf("log %s, want a warn per Delivery out of Attempts", w.logs.String())
	}
}

// rateLimited limits the email Channel to perSecond, before its first load.
func (w *worker) rateLimited(perSecond float64) { w.stored.Stored[0].RateLimit = &perSecond }

// manyRecipients is a Direct message to u-00, u-01, … on email, in that order.
func manyRecipients(t *testing.T, n int) []byte {
	return publish(t, func(m map[string]any) {
		var to []any
		for i := range n {
			who := fmt.Sprintf("u-%02d", i)
			to = append(to, map[string]any{"external_id": who, "addresses": map[string]any{"email": who + "@example.com"}})
		}
		m["to"] = to
	})
}

func TestSystemPublishingToARateLimitedChannelHasTheTailBeyond5sDeferredWithoutRowsNorAttempts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorker()
		w.rateLimited(1)
		start := time.Now()

		out := w.handle(t, manyRecipients(t, 20))

		want := []string{"email u-00 sent ", "email u-01 sent ", "email u-02 sent ", "email u-03 sent ", "email u-04 sent ", "email u-05 sent "}
		if got := w.statuses(); out != domain.RetryRateLimit || !slices.Equal(got, want) || len(w.history.Attempts) != 6 {
			t.Errorf("outcome %+v, deliveries %q, %d Attempts, want retry(rate_limit), %q and 6 Attempts", out, got, len(w.history.Attempts), want)
		}
		if took := time.Since(start); took != 5*time.Second {
			t.Errorf("took %v, want 5s: one send a second", took)
		}
		if n := strings.Count(w.logs.String(), `"level":"WARN","msg":"deliveries deferred"`); n != 1 || !strings.Contains(w.logs.String(), `"project":"acme","publication_id":"`+publicationUUID+`","channel":"email"`) {
			t.Errorf("log %s, want one warn with project and channel", w.logs.String())
		}
	})
}

func TestProjectReadingTheAttemptsOfARateLimitedChannelSeesWhenEachProviderCallStartedAndHowLongItTook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorker()
		w.rateLimited(1)
		w.notifier.onSend = func(context.Context) { time.Sleep(200 * time.Millisecond) } // the Provider takes 200 ms to answer
		recorded := time.Now()

		w.handle(t, manyRecipients(t, 3))

		for i := range 3 {
			id := domain.DeliveryID("acme", uuid.MustParse(publicationUUID), "", fmt.Sprintf("e:u-%02d", i), "email")
			a := w.history.Attempts[portstest.AttemptKey{Delivery: id, Number: 1}]
			// u-00 is sent at once; each next one waits for its token, 1 s after the previous one.
			if want := recorded.Add(time.Duration(i) * time.Second); !a.StartedAt.Equal(want) || a.Duration != 200*time.Millisecond {
				t.Errorf("u-%02d's Attempt started at %v and took %v, want %v and 200ms", i, a.StartedAt, a.Duration, want)
			}
		}
	})
}

func TestRecipientsOfARateLimitedChannelNeverGetSendsFasterThanItsRateWhenTheProviderAnswersSlowly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorker()
		w.rateLimited(1)
		var mu sync.Mutex
		var calls []time.Time
		w.notifier.onSend = func(context.Context) {
			mu.Lock()
			calls = append(calls, time.Now())
			first := len(calls) == 1
			mu.Unlock()
			if first {
				time.Sleep(3 * time.Second) // the Provider takes 3 s to answer the first call
			}
		}
		other := bytes.Replace(manyRecipients(t, 3), []byte(publicationUUID), []byte(uuid.New().String()), 1)

		var wg sync.WaitGroup
		for _, body := range [][]byte{manyRecipients(t, 3), other} {
			wg.Go(func() { w.Handle(context.Background(), body) })
		}
		wg.Wait()

		slices.SortFunc(calls, func(a, b time.Time) int { return a.Compare(b) })
		for i := 1; i < len(calls); i++ {
			if gap := calls[i].Sub(calls[i-1]); gap < time.Second {
				t.Errorf("calls %d and %d %v apart, want at least 1s at 1 send a second: %v", i-1, i, gap, calls)
			}
		}
		if len(calls) != 6 {
			t.Errorf("%d calls, want the 6 Deliveries sent", len(calls))
		}
	})
}

func TestSystemPublishingWhilePostgresFailsTheFirstTransactionGetsTheChannelsTokensBackForTheNextRound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorker()
		w.rateLimited(1)
		w.DirectMessages.history = &failingRecord{History: w.history, fail: 1}
		body := manyRecipients(t, 20)

		out := w.handle(t, body)
		start := time.Now()
		again := w.handle(t, body)

		if out != domain.RetryPostgres || !strings.Contains(w.logs.String(), `"level":"ERROR"`) {
			t.Errorf("outcome %+v, log %s, want retry(postgres) and an error", out, w.logs.String())
		}
		if again != domain.RetryRateLimit || len(w.history.Attempts) != 6 || len(w.notifier.sent) != 6 {
			t.Errorf("next round: outcome %+v, %d Attempts, %d sends, want retry(rate_limit) with 6 sent, as on a full bucket", again, len(w.history.Attempts), len(w.notifier.sent))
		}
		if took := time.Since(start); took != 5*time.Second {
			t.Errorf("next round took %v, want 5s: its first send waits for nothing", took)
		}
	})
}

func TestSystemRetryingOnAChannelOtherPublicationsBookedHasItsDeliveriesLeftAsTheyAreForTheNextRound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorker()
		w.rateLimited(1)
		booked, _ := w.channels.Channels(context.Background(), "acme", []string{"email"})
		for range 6 { // other Publications in flight hold the next 5 s of the bucket
			booked["email"].Limiter.Reserve()
		}
		body := threeRecipients(t)
		alice := w.store(t, body, "u-alice", domain.StatusRetrying, 2)

		out := w.handle(t, body)

		want := []string{"email u-alice retrying "}
		if got := w.statuses(); out != domain.RetryRateLimit || !slices.Equal(got, want) || len(w.history.Attempts) != 0 || len(w.notifier.sent) != 0 {
			t.Errorf("outcome %+v, deliveries %q, %d Attempts, %d sends, want retry(rate_limit), %q and nothing tried", out, got, len(w.history.Attempts), len(w.notifier.sent), want)
		}
		if d := w.history.Stored[alice]; d.AttemptCount != 2 {
			t.Errorf("alice %+v, want her 2 Attempts untouched", d)
		}
	})
}

func TestSystemPublishingToAChannelWithoutRateLimitHasItsDeliveriesSentWithoutWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorker()
		start := time.Now()

		out := w.handle(t, manyRecipients(t, 20))

		if took := time.Since(start); out != domain.Ack || len(w.notifier.sent) != 20 || took != 0 {
			t.Errorf("outcome %+v, %d sends in %v, want ack with 20 sent at once", out, len(w.notifier.sent), took)
		}
	})
}

func TestSystemPublishingMorePublicationsAtOnceThanAChannelTakesHasTheRestWaitForAFreeProviderCallAndAllSent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorker()
		var mu sync.Mutex
		inFlight, most := 0, 0
		w.notifier.onSend = func(context.Context) {
			mu.Lock()
			inFlight++
			most = max(most, inFlight)
			mu.Unlock()
			time.Sleep(time.Second) // the Provider takes a second to answer
			mu.Lock()
			inFlight--
			mu.Unlock()
		}
		w.handle(t, publish(t, nil)) // the Project and the Channel are known from here on
		var bodies [][]byte
		for range channelSlots + 50 {
			bodies = append(bodies, publish(t, func(m map[string]any) { m["id"] = uuid.New().String() }))
		}

		var wg sync.WaitGroup
		for _, body := range bodies {
			wg.Go(func() { w.Handle(context.Background(), body) })
		}
		wg.Wait()

		if most != channelSlots || len(w.notifier.sent) != channelSlots+51 {
			t.Errorf("at most %d calls at once, %d sends, want %d at once and all %d sent", most, len(w.notifier.sent), channelSlots, channelSlots+51)
		}
	})
}

func TestWorkerStoppingWhileDeliveriesWaitForTheirTokensStopsWaitingRequeuesThemAndGivesTheTokensBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorker()
		w.rateLimited(1)
		ctx, stop := context.WithCancel(context.Background())
		w.notifier.onSend = func(context.Context) { stop() } // SIGTERM arrives during the first send
		start := time.Now()

		out := w.Handle(ctx, manyRecipients(t, 3))

		want := []string{"email u-00 sent ", "email u-01 sending ", "email u-02 sending "}
		if got := w.statuses(); out != domain.Requeue || !slices.Equal(got, want) || len(w.notifier.sent) != 1 {
			t.Errorf("outcome %+v, deliveries %q, %d sends, want requeue, %q and one send", out, got, len(w.notifier.sent), want)
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("took %v, want 0s: the others do not wait out their tokens", took)
		}
		channels, _ := w.channels.Channels(context.Background(), "acme", []string{"email"})
		if wait := channels["email"].Limiter.Reserve().Delay(); wait != time.Second {
			t.Errorf("the next send waits %v, want 1s: only u-00's token stays spent", wait)
		}
	})
}

func TestProjectReadingTheAttemptsOfDeliveriesTheWorkerStoppedBeforeSendingSeesTheTimeTheyWereRecorded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorker()
		w.rateLimited(1)
		ctx, stop := context.WithCancel(context.Background())
		w.notifier.onSend = func(context.Context) { // SIGTERM arrives 300 ms into the first send
			time.Sleep(300 * time.Millisecond)
			stop()
		}
		recorded := time.Now()

		w.Handle(ctx, manyRecipients(t, 3))

		for i, want := range []domain.AttemptResult{domain.ResultSucceeded, domain.ResultSending, domain.ResultSending} {
			id := domain.DeliveryID("acme", uuid.MustParse(publicationUUID), "", fmt.Sprintf("e:u-%02d", i), "email")
			if a := w.history.Attempts[portstest.AttemptKey{Delivery: id, Number: 1}]; a.Result != want || !a.StartedAt.Equal(recorded) {
				t.Errorf("u-%02d's Attempt %+v, want %s, started at %v", i, a, want, recorded)
			}
		}
		if took := time.Since(recorded); took != 300*time.Millisecond {
			t.Errorf("took %v, want the 300 ms of the send in flight", took)
		}
	})
}

func TestProviderGetsWithEachDeliveryOfADirectMessageTheReferenceItEchoesInItsReports(t *testing.T) {
	w := newWorker()
	occurredAt := time.Date(2026, 12, 27, 14, 3, 5, 123456789, time.UTC)

	w.handle(t, publish(t, func(m map[string]any) {
		m["occurred_at"] = occurredAt.Format(time.RFC3339Nano)
		m["to"] = []any{map[string]any{"external_id": "u-alice", "addresses": map[string]any{"email": "alice@example.com"}}}
	}))

	if len(w.notifier.sent) != 1 {
		t.Fatalf("sent %d, want 1", len(w.notifier.sent))
	}
	id := domain.DeliveryID("acme", uuid.MustParse(publicationUUID), "", "e:u-alice", "email")
	if got, want := w.notifier.sent[0].Ref, domain.EncodeDeliveryRef(id, occurredAt.Truncate(time.Microsecond)); got != want {
		t.Errorf("ref %q, want %q: the Delivery id with the Publication's occurred_at in microseconds", got, want)
	}
}

func TestRecipientWithoutTheChannelsLabelStillGetsTheDeliveryWhenTheProviderDoesNotRequireAnAddress(t *testing.T) {
	w := newWorker()
	w.register(map[string]map[string]string{"u-reg": {"room_user_id": "111222333444555666"}, "u-other": {"email": "o@x.com"}})

	out := w.handle(t, publish(t, func(m map[string]any) {
		m["content"] = map[string]any{"room": map[string]any{"subject": "Oi", "html": "<p>x</p>"}}
		m["to"] = []any{
			map[string]any{"external_id": "u-reg"},
			map[string]any{"external_id": "u-other"},
			map[string]any{"external_id": "u-ghost"},
		}
	}))

	if out != domain.Ack {
		t.Errorf("outcome %+v, want ack", out)
	}
	want := []string{
		"room u-ghost skipped recipient_not_found -", // no Recipient at all: an optional Address reaches none
		"room u-other sent - -",                      // registered without the label: delivered, Address null
		"room u-reg sent - 111222333444555666",
	}
	if got := w.deliveredTo(); !slices.Equal(got, want) {
		t.Errorf("deliveries\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := w.room.addresses(); !slices.Equal(got, []string{"", "111222333444555666"}) {
		t.Errorf("sent to %q", got)
	}
}
