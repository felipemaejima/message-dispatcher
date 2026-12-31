package application

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"
	"uuid"

	"golang.org/x/time/rate"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// DirectMessages is the worker's handler of a Direct message: it validates the
// Publication, makes its Deliveries, sends them through each Channel's Provider
// and records the outcomes, in two transactions. Safe for concurrent use.
type DirectMessages struct {
	*Admission
	recipients ports.Recipients
	channels   *ChannelCache
	notifiers  map[string]ports.Notifier // the Provider registry, by Provider name
	logger     *slog.Logger
}

func NewDirectMessages(admission *Admission, recipients ports.Recipients, channels *ChannelCache,
	notifiers map[string]ports.Notifier, logger *slog.Logger) *DirectMessages {
	return &DirectMessages{Admission: admission, recipients: recipients, channels: channels, notifiers: notifiers, logger: logger}
}

// Admission is what a Publication passes before its handler acts on it: its
// structure, its Project and its window. The worker's three handlers share
// one, and with it the cache of Projects found. Safe for concurrent use.
type Admission struct {
	history   ports.History
	projects  ports.Projects
	retention time.Duration // HISTORY_RETENTION_DAYS

	mu    sync.Mutex
	known map[string]bool // Projects found: never deleted in v2, so kept without expiry
}

// NewAdmission is the Admission of the Publications recorded in history, of
// the Projects in projects, that occurred within retentionDays.
func NewAdmission(history ports.History, projects ports.Projects, retentionDays int) *Admission {
	return &Admission{history: history, projects: projects, retention: time.Duration(retentionDays) * 24 * time.Hour, known: map[string]bool{}}
}

// admit is the outcome of the Publication e that err refused, whose Project
// does not exist or that occurred out of the window around at; ok when it
// passes them all.
func (a *Admission) admit(ctx context.Context, log *slog.Logger, e domain.Envelope, err error, at time.Time) (domain.Outcome, bool) {
	if r := (*domain.Rejection)(nil); errors.As(err, &r) {
		return a.reject(ctx, log, e, *r), false
	}
	switch found, err := a.projectExists(ctx, e.Project); {
	case err != nil:
		return postgresFailed(log, err), false
	case !found:
		return deadLetter(log, domain.ReasonUnknownProject), false
	}
	if e.OccurredAt.Before(at.Add(-a.retention)) || e.OccurredAt.After(at.Add(domain.DaysAhead*24*time.Hour)) {
		return a.reject(ctx, log, e, domain.Rejection{Reason: domain.ReasonOutOfWindow}), false
	}
	return domain.Outcome{}, true
}

// Handler hands each message to the handler of its type, reading it once: an
// Event to events, a flow_batch to batches, a delivery_report to reports,
// anything else to direct, which dead-letters what it does not handle.
func Handler(direct *DirectMessages, events *Events, batches *FlowBatches, reports *DeliveryReports) func(ctx context.Context, body []byte) domain.Outcome {
	return func(ctx context.Context, body []byte) domain.Outcome {
		switch p, err := domain.ParsePublication(body); p := p.(type) {
		case domain.ReportRecord:
			return reports.handle(ctx, p, err)
		case domain.Event:
			return events.handle(ctx, p, err)
		case domain.FlowBatch:
			return batches.handle(ctx, p, err)
		case domain.DirectMessage:
			return direct.handle(ctx, p, err)
		default:
			e, _ := p.(domain.Envelope)
			return direct.handle(ctx, domain.DirectMessage{Envelope: e}, err)
		}
	}
}

// route is how a Channel delivers: its Provider, the most Attempts it allows
// and the content, a Direct message's as checked or a Template's compiled, or
// the reason all its Deliveries fail.
type route struct {
	channel         CachedChannel
	notifier        ports.Notifier
	maxAttempts     int
	addressOptional bool
	content         map[string]string
	template        domain.CompiledContent
	refused         domain.DeliveryReason
}

// routeOn is how ch delivers through notifier, without its content.
func routeOn(ch CachedChannel, notifier ports.Notifier) route {
	f := notifier.Fields()
	rt := route{channel: ch, notifier: notifier, maxAttempts: f.MaxAttempts, addressOptional: f.AddressOptional}
	if rt.maxAttempts == 0 {
		rt.maxAttempts = domain.MaxAttempts
	}
	return rt
}

// addressFor is the Address a Recipient with the inline Addresses inline, and
// registered in the registry when found, gets on this route, or the reason its
// Delivery is skipped (domain.AddressOn).
func (rt route) addressFor(inline, registered map[string]string, found bool) (string, domain.DeliveryReason) {
	return domain.AddressOn(rt.channel.AddressLabel, inline, registered, found, rt.addressOptional)
}

// render is the content a Delivery with the template data data sends: the
// Template's rendered on it, or the Direct message's for nil data.
func (rt route) render(data map[string]any) (map[string]string, error) {
	if data == nil {
		return rt.content, nil
	}
	return rt.template.Render(data)
}

// target is a Delivery a round may touch, as its handler prepared it: its row
// without status nor Attempt count, the Address it gets or why it is skipped,
// and, in a flow_batch, the template data of its Recipient.
type target struct {
	delivery domain.DeliveryRecord
	address  string
	skipped  domain.DeliveryReason
	data     map[string]any
}

// send is a Delivery left in sending by the first transaction: its row, its
// Attempt, what the Provider gets and, on a rate-limited Channel, its token.
type send struct {
	delivery    domain.DeliveryRecord
	attempt     domain.AttemptRecord
	outbound    domain.OutboundDelivery
	reservation *rate.Reservation
	done        bool
}

// maxRateWait is the longest a Delivery waits for its Channel's token: beyond
// it, the Delivery and the rest of its Channel are deferred to the next round.
// ponytail: teto de 5 s e atraso mínimo de 2 min; o S7 recalibra.
const maxRateWait = 5 * time.Second

// Handle decides the outcome of one message. ctx ending (SIGTERM, broker lost)
// means start no new Provider call: the calls in flight finish and every
// write happens, on a context without its cancellation.
func (h *DirectMessages) Handle(ctx context.Context, body []byte) domain.Outcome {
	m, err := domain.ParseDirectMessage(body)
	return h.handle(ctx, m, err)
}

// handle is Handle of m, which ParseDirectMessage read with err.
func (h *DirectMessages) handle(ctx context.Context, m domain.DirectMessage, err error) domain.Outcome {
	log := h.logger.With(logAttrs(m.Envelope)...)
	db := context.WithoutCancel(ctx)
	at := now()
	if out, ok := h.admit(db, log, m.Envelope, err, at); !ok {
		return out
	}

	names := slices.Sorted(maps.Keys(m.Content))
	ids := make([]uuid.UUID, 0, len(m.To)*len(names))
	for i, r := range m.To {
		for _, name := range names {
			ids = append(ids, domain.DeliveryID(m.Project, m.ID, "", r.Identity(i), name))
		}
	}
	states, err := h.history.Deliveries(db, m.Project, m.OccurredAt, ids)
	if err != nil {
		return postgresFailed(log, err)
	}
	if allFinal(states, ids) {
		return domain.Ack
	}
	if len(states) == 0 { // the save runs only before any Delivery is stored: a later round would undo a PATCH made in between
		switch rejection, err := saveTo(db, h.recipients, m.Project, m.To, at); {
		case rejection != nil:
			return h.reject(db, log, m.Envelope, *rejection)
		case err != nil:
			return postgresFailed(log, err)
		}
	}
	routes, err := h.routes(db, m, names)
	if err != nil {
		return postgresFailed(log, err)
	}
	registered, err := h.registered(db, m, routes)
	if err != nil {
		return postgresFailed(log, err)
	}
	targets := make([]target, 0, len(ids))
	for _, r := range m.To {
		reg, found := registered[r.ExternalID]
		for _, name := range names {
			address, skipped := routes[name].addressFor(r.Addresses, reg.Addresses, found)
			targets = append(targets, target{delivery: domain.DeliveryRecord{ID: ids[len(targets)], OccurredAt: m.OccurredAt, Project: m.Project,
				PublicationID: m.ID, Channel: name, RecipientExternalID: r.ExternalID, At: at}, address: address, skipped: skipped})
		}
	}
	// ponytail: uma transação por Publication; juntar Publications num commit se o S1 acusar o Postgres.
	return deliver(ctx, db, log, h.history, routes, states, domain.HistoryBatch{Publication: &domain.PublicationRecord{Project: m.Project,
		ID: m.ID, OccurredAt: m.OccurredAt, Type: domain.TypeDirectMessage, RecipientCount: len(m.To), ReceivedAt: at}}, targets)
}

// allFinal says whether every one of ids is stored final in states.
func allFinal(states map[uuid.UUID]domain.DeliveryState, ids []uuid.UUID) bool {
	return len(states) == len(ids) && !slices.ContainsFunc(slices.Collect(maps.Values(states)), func(s domain.DeliveryState) bool { return !s.Status.Final() })
}

// deliver runs a round over the targets not yet final, by the first touch:
// the reservation, the render of a flow_batch's, the first transaction (with
// first's Publication), the sends, the second transaction and the outcome
// (docs/specs/delivery-guarantees.md#reserva-antes-da-primeira-transação).
func deliver(ctx, db context.Context, log *slog.Logger, history ports.History, routes map[string]route,
	states map[uuid.UUID]domain.DeliveryState, first domain.HistoryBatch, targets []target) domain.Outcome {
	sends := map[string][]*send{} // by Channel name
	deferred := map[string]bool{} // Channels whose bucket has no token within maxRateWait
	var reserved []*rate.Reservation
	for _, t := range targets {
		d := t.delivery
		state, stored := states[d.ID]
		if stored && state.Status.Final() {
			continue
		}
		d.AttemptCount = state.AttemptCount
		rt := routes[d.Channel]
		switch {
		case rt.refused != "":
			d.Status, d.Reason = domain.StatusFailed, rt.refused
		case t.skipped != "":
			d.Status, d.Reason = domain.StatusSkipped, t.skipped
		case state.AttemptCount >= rt.maxAttempts:
			d.Status, d.Reason = domain.StatusFailed, domain.AttemptsExhausted
		case deferred[d.Channel]: // no row for a new one, an existing one stays as it is
			continue
		default:
			var reservation *rate.Reservation
			if rt.channel.Limiter != nil {
				if reservation = rt.channel.Limiter.Reserve(); reservation.Delay() > maxRateWait {
					reservation.Cancel()
					deferred[d.Channel] = true
					continue
				}
			}
			// Only once reserved: a deferred Delivery is not rendered, and a slow
			// Channel does not render its tail again on every round.
			content, err := rt.render(t.data)
			if err != nil { // its token, the last booked, goes back
				if reservation != nil {
					reservation.Cancel()
				}
				d.Status, d.Reason = domain.StatusFailed, domain.RenderFailed
				break
			}
			if reservation != nil {
				reserved = append(reserved, reservation)
			}
			d.Status, d.Address = domain.StatusSending, t.address
			d.AttemptCount++
			a := domain.AttemptRecord{DeliveryID: d.ID, OccurredAt: d.OccurredAt, Number: d.AttemptCount, StartedAt: d.At,
				Result: domain.ResultSending, Provider: rt.channel.Provider}
			first.Attempts = append(first.Attempts, a)
			sends[d.Channel] = append(sends[d.Channel], &send{delivery: d, attempt: a, reservation: reservation,
				outbound: domain.OutboundDelivery{ID: d.ID, Ref: domain.EncodeDeliveryRef(d.ID, d.OccurredAt), Address: t.address, Content: content}})
		}
		first.Deliveries = append(first.Deliveries, d)
	}
	if first.Publication != nil || first.Deliveries != nil {
		if err := history.Record(db, first); err != nil {
			for _, r := range slices.Backward(reserved) { // the last first: Cancel gives back no token booked after it
				r.Cancel()
			}
			return postgresFailed(log, err)
		}
	}
	logRecorded(log, first, routes)
	out := domain.Ack
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		if deferred[name] {
			out = domain.RetryRateLimit
			log.Warn("deliveries deferred", "channel", name)
		}
	}
	if len(sends) == 0 {
		return out
	}

	var wg sync.WaitGroup
	for name, list := range sends {
		rt := routes[name]
		config := domain.ChannelConfig{Settings: rt.channel.Settings, Credentials: rt.channel.Credentials}
		wg.Go(func() {
			defer func() { // stopped (SIGTERM, broker lost): the tokens of the sends not made go back
				for _, s := range slices.Backward(list) { // the last first, as when the first transaction fails
					if !s.done && s.reservation != nil {
						s.reservation.Cancel()
					}
				}
			}()
			for _, s := range list {
				if s.reservation != nil {
					select {
					case <-time.After(s.reservation.Delay()):
					case <-ctx.Done():
					}
				}
				if ctx.Err() != nil {
					return
				}
				select { // waiting on a slot does not count for maxRateWait
				case rt.channel.Slots <- struct{}{}:
				case <-ctx.Done():
					return
				}
				if rt.channel.pace != nil { // a slow Send delays the next ones, of any Publication
					select {
					case <-time.After(time.Until(rt.channel.pace.next(time.Now(), rt.channel.Limiter.Limit()))):
					case <-ctx.Done():
						<-rt.channel.Slots
						return
					}
				}
				s.attempt.StartedAt = time.Now() // the first transaction's was provisional: the waits above do not count
				// The call in flight outlives the cancellation, bounded by the adapter's timeout.
				providerID, err := rt.notifier.Send(db, config, s.outbound)
				<-rt.channel.Slots
				s.attempt.Duration = time.Since(s.attempt.StartedAt)
				outcome(s, rt.maxAttempts, providerID, err)
			}
		})
	}
	wg.Wait()

	// ponytail: Attempt gravada para a Publication inteira antes do envio; gravar por trecho se o desligamento no meio de Publications grandes pesar.
	var second domain.HistoryBatch
	for _, list := range sends {
		for _, s := range list {
			if !s.done {
				out = domain.Prevail(out, domain.Requeue)
				continue
			}
			second.Deliveries = append(second.Deliveries, s.delivery)
			second.Attempts = append(second.Attempts, s.attempt)
		}
	}
	if len(second.Deliveries) > 0 {
		if err := history.Record(db, second); err != nil {
			return postgresFailed(log, err)
		}
	}
	logRecorded(log, second, routes)
	for _, d := range second.Deliveries {
		if d.Status == domain.StatusRetrying {
			out = domain.Prevail(out, domain.RetryAttempt(d.AttemptCount))
		}
	}
	return out
}

// logRecorded logs each Delivery of a recorded batch at the level of its
// status (docs/specs/telemetry.md#níveis), and at debug each Attempt that
// left sending. A Delivery's line carries its id, Channel and, when it has
// them, Provider, Attempt count and reason, and the HTTP status and code of its Provider's error,
// never the error's text nor the Recipient.
func logRecorded(log *slog.Logger, batch domain.HistoryBatch, routes map[string]route) {
	attempts := map[uuid.UUID]domain.AttemptRecord{}
	for _, a := range batch.Attempts {
		if a.Result != domain.ResultSending {
			attempts[a.DeliveryID] = a
		}
	}
	for _, d := range batch.Deliveries {
		attrs := []any{"delivery_id", d.ID.String(), "channel", d.Channel}
		if p := routes[d.Channel].channel.Provider; p != "" {
			attrs = append(attrs, "provider", p)
		}
		if d.AttemptCount > 0 {
			attrs = append(attrs, "attempt", d.AttemptCount)
		}
		if d.Reason != "" {
			attrs = append(attrs, "reason", d.Reason)
		}
		a, attempted := attempts[d.ID]
		if a.HTTPStatus != 0 {
			attrs = append(attrs, "http_status", a.HTTPStatus)
		}
		if a.ProviderCode != "" {
			attrs = append(attrs, "provider_code", a.ProviderCode)
		}
		dlog := log.With(attrs...)
		if attempted {
			dlog.Debug("attempt", "result", a.Result)
		}
		switch d.Status {
		case domain.StatusSent:
			dlog.Debug("delivery sent")
		case domain.StatusSkipped:
			dlog.Debug("delivery skipped")
		case domain.StatusRetrying:
			dlog.Info("delivery retrying")
		case domain.StatusFailed:
			dlog.Warn("delivery failed")
		}
	}
}

// outcome applies a Send's result to its Attempt and Delivery: any error not a
// *domain.ProviderError counts as transient, and a transient or rate_limited
// Attempt leaves the Delivery retrying, or failed attempts_exhausted on the
// last of maxAttempts.
func outcome(s *send, maxAttempts int, providerID string, err error) {
	s.done = true
	s.delivery.At = now()
	if err == nil {
		s.attempt.Result, s.attempt.ProviderMessageID = domain.ResultSucceeded, providerID
		s.delivery.Status = domain.StatusSent
		return
	}
	perr := &domain.ProviderError{Class: domain.ClassTransient, Message: err.Error()}
	errors.As(err, &perr)
	s.attempt.Result, s.attempt.HTTPStatus, s.attempt.ProviderCode, s.attempt.Error = domain.AttemptResult(perr.Class), perr.HTTPStatus, perr.Code, perr.Message
	switch {
	case perr.Class == domain.ClassPermanent:
		s.delivery.Status, s.delivery.Reason = domain.StatusFailed, domain.ProviderRejected
	case s.delivery.AttemptCount >= maxAttempts:
		s.delivery.Status, s.delivery.Reason = domain.StatusFailed, domain.AttemptsExhausted
	default:
		s.delivery.Status = domain.StatusRetrying
	}
}

// saveTo merges into the registry of project, at at, the Recipients of to with
// save. A refusal that every redelivery would meet again comes back as the
// Rejection to dead-letter, with its fields under to; any other error is to retry.
func saveTo(ctx context.Context, recipients ports.Recipients, project string, to []domain.Recipient, at time.Time) (*domain.Rejection, error) {
	patches := map[string]domain.RecipientPatch{}
	for _, r := range to {
		if r.Save {
			patches[r.ExternalID] = r.Patch()
		}
	}
	if len(patches) == 0 {
		return nil, nil
	}
	var unstorable domain.FieldErrors
	var refused domain.RecipientRefused
	switch err := recipients.SaveRecipients(ctx, project, patches, at); {
	case errors.As(err, &refused):
		i := slices.IndexFunc(to, func(r domain.Recipient) bool { return r.ExternalID == refused.ExternalID })
		for j := range refused.Errors {
			refused.Errors[j].Field = fmt.Sprintf("to[%d].", i) + refused.Errors[j].Field
		}
		return &domain.Rejection{Reason: domain.ReasonInvalid, Errors: refused.Errors}, nil
	case errors.As(err, &unstorable):
		for i := range unstorable {
			unstorable[i].Field = "to." + unstorable[i].Field
		}
		return &domain.Rejection{Reason: domain.ReasonInvalid, Errors: unstorable}, nil
	default:
		return nil, err
	}
}

// registered is the registry's Recipients, by external_id, among those of m
// missing an inline Address in the label of some Channel of routes that
// delivers: without any, no query.
func (h *DirectMessages) registered(ctx context.Context, m domain.DirectMessage, routes map[string]route) (map[string]domain.RegisteredRecipient, error) {
	var labels, lookup []string
	for _, rt := range routes {
		if rt.refused == "" {
			labels = append(labels, rt.channel.AddressLabel)
		}
	}
	for _, r := range m.To {
		if r.ExternalID != "" && slices.ContainsFunc(labels, func(label string) bool { _, inline := r.Addresses[label]; return !inline }) {
			lookup = append(lookup, r.ExternalID)
		}
	}
	if len(lookup) == 0 {
		return nil, nil
	}
	return h.recipients.RegisteredRecipients(ctx, m.Project, lookup)
}

// routes resolves each Channel named in content, in one query for those not
// cached, and holds its content against its Provider once.
func (h *DirectMessages) routes(ctx context.Context, m domain.DirectMessage, names []string) (map[string]route, error) {
	channels, err := h.channels.Channels(ctx, m.Project, names)
	if err != nil {
		return nil, err
	}
	routes := map[string]route{}
	for _, name := range names {
		ch, configured := channels[name]
		notifier, registered := h.notifiers[ch.Provider]
		if !configured || !registered {
			routes[name] = route{refused: domain.ChannelNotConfigured}
			continue
		}
		content, ok := notifier.Fields().CheckContent(m.Content[name])
		if !ok {
			routes[name] = route{channel: ch, refused: domain.InvalidContent}
			continue
		}
		rt := routeOn(ch, notifier)
		rt.content = content
		routes[name] = rt
	}
	return routes, nil
}

// projectExists asks Postgres once per Project found, and every time for one
// not found: no negative cache.
func (a *Admission) projectExists(ctx context.Context, slug string) (bool, error) {
	a.mu.Lock()
	found := a.known[slug]
	a.mu.Unlock()
	if found {
		return true, nil
	}
	_, err := a.projects.Project(ctx, slug)
	if errors.Is(err, ports.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	a.mu.Lock()
	a.known[slug] = true
	a.mu.Unlock()
	return true, nil
}

// reject records a Publication refused before any Delivery, for its Project to
// see, and dead-letters it. Nothing is recorded without a Project that exists:
// malformed and too_large never read one.
func (a *Admission) reject(ctx context.Context, log *slog.Logger, m domain.Envelope, r domain.Rejection) domain.Outcome {
	if m.Project == "" {
		return deadLetter(log, r.Reason)
	}
	switch found, err := a.projectExists(ctx, m.Project); {
	case err != nil:
		return postgresFailed(log, err)
	case !found:
		return deadLetter(log, r.Reason)
	}
	rejection := domain.RejectedPublication{Project: m.Project, ReceivedAt: now(), Reason: r.Reason, Errors: r.Errors}
	if m.ID != (uuid.UUID{}) {
		rejection.PublicationID = &m.ID
	}
	// ponytail: rejeição repetida na reentrega; chave de deduplicação se incomodar.
	if err := a.history.Reject(ctx, rejection); err != nil {
		return postgresFailed(log, err)
	}
	return deadLetter(log, r.Reason)
}

// deadLetter logs the reason on log, which carries the project and
// publication_id when they came: never the body.
func deadLetter(log *slog.Logger, reason domain.Reason) domain.Outcome {
	log.Warn("publication dead-lettered", "reason", reason)
	return domain.DeadLetter(reason)
}

// postgresFailed decides the message's fate on a Postgres failure: a transient
// one sends it back to the queue and pauses the consumer until Postgres
// answers; any other, which every redelivery would meet again, dead-letters it
// as postgres_error.
func postgresFailed(log *slog.Logger, err error) domain.Outcome {
	log.Error("postgres failed", "error", err)
	if errors.Is(err, ports.ErrPostgresTransient) {
		return domain.RetryPostgres
	}
	return domain.DeadLetter(domain.ReasonPostgresError)
}

// logAttrs is the project and publication_id of m that came, as log attributes.
func logAttrs(m domain.Envelope) []any {
	var attrs []any
	if m.Project != "" {
		attrs = append(attrs, "project", m.Project)
	}
	if m.ID != (uuid.UUID{}) {
		attrs = append(attrs, "publication_id", m.ID.String())
	}
	return attrs
}
