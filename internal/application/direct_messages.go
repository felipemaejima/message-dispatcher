package application

import (
	"context"
	"errors"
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
	history   ports.History
	projects  ports.Projects
	channels  *ChannelCache
	notifiers map[string]ports.Notifier // the Provider registry, by Provider name
	retention time.Duration             // HISTORY_RETENTION_DAYS
	logger    *slog.Logger

	mu    sync.Mutex
	known map[string]bool // Projects found: never deleted in v2, so kept without expiry
}

func NewDirectMessages(history ports.History, projects ports.Projects, channels *ChannelCache,
	notifiers map[string]ports.Notifier, retentionDays int, logger *slog.Logger) *DirectMessages {
	return &DirectMessages{history: history, projects: projects, channels: channels, notifiers: notifiers,
		retention: time.Duration(retentionDays) * 24 * time.Hour, logger: logger, known: map[string]bool{}}
}

// route is how a Channel named in content delivers: its Provider, the most
// Attempts it allows and the content, or the reason all its Deliveries fail.
type route struct {
	channel     CachedChannel
	notifier    ports.Notifier
	maxAttempts int
	content     map[string]string
	refused     domain.DeliveryReason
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
	db := context.WithoutCancel(ctx)
	if r := (*domain.Rejection)(nil); errors.As(err, &r) {
		return h.reject(db, m, *r)
	}
	switch found, err := h.projectExists(db, m.Project); {
	case err != nil:
		return h.failed(m, err)
	case !found:
		return h.deadLetter(m, domain.ReasonUnknownProject)
	}
	at := now()
	if m.OccurredAt.Before(at.Add(-h.retention)) || m.OccurredAt.After(at.Add(domain.DaysAhead*24*time.Hour)) {
		return h.reject(db, m, domain.Rejection{Reason: domain.ReasonOutOfWindow})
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
		return h.failed(m, err)
	}
	if len(states) == len(ids) && !slices.ContainsFunc(slices.Collect(maps.Values(states)), func(s domain.DeliveryState) bool { return !s.Status.Final() }) {
		return domain.Ack
	}
	routes, err := h.routes(db, m, names)
	if err != nil {
		return h.failed(m, err)
	}

	// ponytail: uma transação por Publication; juntar Publications num commit se o S1 acusar o Postgres.
	first := domain.HistoryBatch{Publication: &domain.PublicationRecord{Project: m.Project, ID: m.ID, OccurredAt: m.OccurredAt,
		Type: domain.TypeDirectMessage, RecipientCount: len(m.To), ReceivedAt: at}}
	sends := map[string][]*send{} // by Channel name
	deferred := map[string]bool{} // Channels whose bucket has no token within maxRateWait
	var reserved []*rate.Reservation
	k := 0
	for _, r := range m.To {
		for _, name := range names {
			id := ids[k]
			k++
			state, stored := states[id]
			if stored && state.Status.Final() {
				continue
			}
			rt := routes[name]
			d := domain.DeliveryRecord{ID: id, OccurredAt: m.OccurredAt, Project: m.Project, PublicationID: m.ID, Channel: name,
				RecipientExternalID: r.ExternalID, AttemptCount: state.AttemptCount, At: at}
			address, hasAddress := r.Addresses[rt.channel.AddressLabel]
			switch {
			case rt.refused != "":
				d.Status, d.Reason = domain.StatusFailed, rt.refused
			case len(r.Addresses) == 0: // interim until recipients-groups: no registry to look the external_id up
				d.Status, d.Reason = domain.StatusSkipped, domain.RecipientNotFound
			case !hasAddress:
				d.Status, d.Reason = domain.StatusSkipped, domain.MissingAddress
			case state.AttemptCount >= rt.maxAttempts:
				d.Status, d.Reason = domain.StatusFailed, domain.AttemptsExhausted
			case deferred[name]: // no row for a new one, an existing one stays as it is
				continue
			default:
				var reservation *rate.Reservation
				if rt.channel.Limiter != nil {
					if reservation = rt.channel.Limiter.Reserve(); reservation.Delay() > maxRateWait {
						reservation.Cancel()
						deferred[name] = true
						continue
					}
					reserved = append(reserved, reservation)
				}
				d.Status, d.Address = domain.StatusSending, address
				d.AttemptCount++
				a := domain.AttemptRecord{DeliveryID: id, OccurredAt: m.OccurredAt, Number: d.AttemptCount, StartedAt: at,
					Result: domain.ResultSending, Provider: rt.channel.Provider}
				first.Attempts = append(first.Attempts, a)
				sends[name] = append(sends[name], &send{delivery: d, attempt: a, reservation: reservation,
					outbound: domain.OutboundDelivery{ID: id, Address: address, Content: rt.content}})
			}
			first.Deliveries = append(first.Deliveries, d)
		}
	}
	if err := h.history.Record(db, first); err != nil {
		for _, r := range slices.Backward(reserved) { // the last first: Cancel gives back no token booked after it
			r.Cancel()
		}
		return h.failed(m, err)
	}
	h.logExhausted(m, first.Deliveries)
	out := domain.Ack
	for _, name := range names {
		if deferred[name] {
			out = domain.RetryRateLimit
			h.logger.Warn("deliveries deferred", append(logAttrs(m), "channel", name)...)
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
				start := time.Now()
				// The call in flight outlives the cancellation, bounded by the adapter's timeout.
				providerID, err := rt.notifier.Send(db, config, s.outbound)
				<-rt.channel.Slots
				s.attempt.Duration = time.Since(start)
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
		if err := h.history.Record(db, second); err != nil {
			return h.failed(m, err)
		}
	}
	h.logExhausted(m, second.Deliveries)
	for _, d := range second.Deliveries {
		if d.Status == domain.StatusRetrying {
			out = domain.Prevail(out, domain.RetryAttempt(d.AttemptCount))
			h.logger.Info("delivery retrying", deliveryAttrs(m, d)...)
		}
	}
	return out
}

// logExhausted warns of each recorded Delivery that ran out of Attempts.
func (h *DirectMessages) logExhausted(m domain.DirectMessage, recorded []domain.DeliveryRecord) {
	for _, d := range recorded {
		if d.Reason == domain.AttemptsExhausted {
			h.logger.Warn("delivery failed", append(deliveryAttrs(m, d), "reason", d.Reason)...)
		}
	}
}

// deliveryAttrs is the project and id of m and d's id, Channel and Attempt
// count, as log attributes: never the Recipient.
func deliveryAttrs(m domain.DirectMessage, d domain.DeliveryRecord) []any {
	return append(logAttrs(m), "delivery_id", d.ID.String(), "channel", d.Channel, "attempt", d.AttemptCount)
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
		fields := notifier.Fields()
		content, ok := fields.CheckContent(m.Content[name])
		if !ok {
			routes[name] = route{channel: ch, refused: domain.InvalidContent}
			continue
		}
		rt := route{channel: ch, notifier: notifier, maxAttempts: fields.MaxAttempts, content: content}
		if rt.maxAttempts == 0 {
			rt.maxAttempts = domain.MaxAttempts
		}
		routes[name] = rt
	}
	return routes, nil
}

// projectExists asks Postgres once per Project found, and every time for one
// not found: no negative cache.
func (h *DirectMessages) projectExists(ctx context.Context, slug string) (bool, error) {
	h.mu.Lock()
	found := h.known[slug]
	h.mu.Unlock()
	if found {
		return true, nil
	}
	_, err := h.projects.Project(ctx, slug)
	if errors.Is(err, ports.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	h.mu.Lock()
	h.known[slug] = true
	h.mu.Unlock()
	return true, nil
}

// reject records a Publication refused before any Delivery, for its Project to
// see, and dead-letters it. Nothing is recorded without a Project that exists:
// malformed and too_large never read one.
func (h *DirectMessages) reject(ctx context.Context, m domain.DirectMessage, r domain.Rejection) domain.Outcome {
	if m.Project == "" {
		return h.deadLetter(m, r.Reason)
	}
	switch found, err := h.projectExists(ctx, m.Project); {
	case err != nil:
		return h.failed(m, err)
	case !found:
		return h.deadLetter(m, r.Reason)
	}
	rejection := domain.RejectedPublication{Project: m.Project, ReceivedAt: now(), Reason: r.Reason, Errors: r.Errors}
	if m.ID != (uuid.UUID{}) {
		rejection.PublicationID = &m.ID
	}
	// ponytail: rejeição repetida na reentrega; chave de deduplicação se incomodar.
	if err := h.history.Reject(ctx, rejection); err != nil {
		return h.failed(m, err)
	}
	return h.deadLetter(m, r.Reason)
}

// deadLetter logs the reason and, when they came, the project and id: never the body.
func (h *DirectMessages) deadLetter(m domain.DirectMessage, reason domain.Reason) domain.Outcome {
	h.logger.Warn("publication dead-lettered", append([]any{"reason", reason}, logAttrs(m)...)...)
	return domain.DeadLetter(reason)
}

// failed is a Postgres failure: the Publication goes back to the queue, and
// the consumer pauses until Postgres answers.
func (h *DirectMessages) failed(m domain.DirectMessage, err error) domain.Outcome {
	h.logger.Error("postgres failed", append(logAttrs(m), "error", err)...)
	return domain.RetryPostgres
}

// logAttrs is the project and id of m that came, as log attributes.
func logAttrs(m domain.DirectMessage) []any {
	var attrs []any
	if m.Project != "" {
		attrs = append(attrs, "project", m.Project)
	}
	if m.ID != (uuid.UUID{}) {
		attrs = append(attrs, "id", m.ID.String())
	}
	return attrs
}
