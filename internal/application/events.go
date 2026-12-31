package application

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// Events is the worker's handler of an Event: it only expands it, never
// calling a Provider. It saves the Recipients of to, records the Publication,
// and emits, for each Flow of the Event's name its data satisfies, the lots of
// its audience, then records the Flow runs (docs/specs/flows.md#ordem). Safe
// for concurrent use.
type Events struct {
	admission
	recipients ports.Recipients
	flows      ports.Flows
	groups     ports.Groups
	publisher  ports.Publisher
	logger     *slog.Logger
}

func NewEvents(history ports.History, projects ports.Projects, recipients ports.Recipients, flows ports.Flows, groups ports.Groups,
	publisher ports.Publisher, retentionDays int, logger *slog.Logger) *Events {
	return &Events{admission: admission{history: history, projects: projects, retention: time.Duration(retentionDays) * 24 * time.Hour,
		known: map[string]bool{}}, recipients: recipients, flows: flows, groups: groups, publisher: publisher, logger: logger}
}

// publishTimeout bounds the broker's confirm of a lot.
const publishTimeout = 5 * time.Second

// publishFailed is a lot the broker did not take: the Event goes back to the
// queue and is expanded again, whole.
type publishFailed struct{ error }

// Handle decides the outcome of one Event. Every write happens on a context
// without ctx's cancellation; a lot published after ctx ended fails, and the
// Event is requeued.
func (h *Events) Handle(ctx context.Context, body []byte) domain.Outcome {
	e, err := domain.ParseEvent(body)
	return h.handle(ctx, e, err)
}

// handle is Handle of e, which ParseEvent read with err.
func (h *Events) handle(ctx context.Context, e domain.Event, err error) domain.Outcome {
	log := h.logger.With(logAttrs(e.Envelope)...)
	db := context.WithoutCancel(ctx)
	at := now()
	if out, ok := h.admit(db, log, e.Envelope, err, at); !ok {
		return out
	}
	// Before the Publication's row, so a save the limit refuses leaves none; on
	// every expansion, replays included (ADR 0007).
	switch rejection, err := saveTo(db, h.recipients, e.Project, e.To, at); {
	case rejection != nil:
		return h.reject(db, log, e.Envelope, *rejection)
	case err != nil:
		return failed(log, err)
	}
	if err := h.history.Record(db, domain.HistoryBatch{Publication: &domain.PublicationRecord{Project: e.Project, ID: e.ID,
		OccurredAt: e.OccurredAt, Type: domain.TypeEvent, Name: e.Name, RecipientCount: len(e.To), ReceivedAt: at}}); err != nil {
		return failed(log, err)
	}
	flows, err := h.flows.EventFlows(db, e.Project, e.Name)
	if err != nil {
		return failed(log, err)
	}
	if len(flows) == 0 {
		return domain.Ack
	}
	var exclude []string // the to wins over the Groups
	for _, r := range e.To {
		if r.ExternalID != "" {
			exclude = append(exclude, r.ExternalID)
		}
	}
	runs := make([]domain.FlowRun, 0, len(flows))
	for _, f := range flows {
		run := domain.FlowRun{ID: domain.FlowRunID(e.Project, e.ID, f.ID), OccurredAt: e.OccurredAt, Project: e.Project,
			PublicationID: e.ID, Flow: f.FlowRef, Template: f.Template, At: at}
		flog := log.With("flow_run_id", run.ID.String(), "flow", f.Key)
		if missing := domain.MissingPaths(withPrefix(f.Required, "data."), map[string]any{"data": e.Data}); missing != nil {
			run.Status, run.Reason, run.Missing = domain.FlowRunBlocked, domain.FlowRunMissingData, missing
			flog.Warn("flow blocked", "missing", missing)
			runs = append(runs, run)
			continue
		}
		count, err := h.emit(ctx, db, e, f, exclude)
		if refused := (publishFailed{}); errors.As(err, &refused) {
			flog.Warn("lot not published", "error", refused.error)
			return domain.Requeue
		}
		if err != nil {
			return failed(flog, err)
		}
		run.Status, run.RecipientCount = domain.FlowRunExpanded, count
		flog.Debug("flow expanded", "recipient_count", count)
		runs = append(runs, run)
	}
	if err := h.history.Record(db, domain.HistoryBatch{FlowRuns: runs}); err != nil {
		return failed(log, err)
	}
	return domain.Ack
}

// emit publishes the lots of f for e: the to whole on page 0, to the normal
// queue, then the audience of f's Groups but exclude, a page of
// domain.BatchSize at a time from page 1, to the bulk. It returns how many
// Recipients the lots carry, or a publishFailed.
func (h *Events) emit(ctx, db context.Context, e domain.Event, f domain.TriggeredFlow, exclude []string) (int, error) {
	b := domain.FlowBatch{Envelope: e.Envelope, Name: e.Name, Data: e.Data, Flow: f.FlowRef, Template: f.Template}
	count := 0
	publish := func(queue domain.Queue, recipients []domain.Recipient) error {
		b.Recipients = recipients
		ctx, cancel := context.WithTimeout(ctx, publishTimeout)
		defer cancel()
		if err := h.publisher.Publish(ctx, queue, b.Encode()); err != nil {
			return publishFailed{err}
		}
		count += len(recipients)
		b.Page++
		return nil
	}
	if len(e.To) > 0 {
		if err := publish(domain.QueueDefault, e.To); err != nil {
			return 0, err
		}
	}
	if len(f.Groups) == 0 {
		return count, nil
	}
	b.Page = 1
	err := h.groups.Audience(db, e.Project, f.Groups, exclude, domain.BatchSize, func(ids []string) error {
		page := make([]domain.Recipient, len(ids))
		for i, id := range ids {
			page[i] = domain.Recipient{ExternalID: id}
		}
		return publish(domain.QueueBulk, page)
	})
	return count, err
}

// withPrefix is the paths of required that start with prefix, nil for none:
// the expansion checks data.*, and each lot recipient.*.
func withPrefix(required []string, prefix string) []string {
	var out []string
	for _, path := range required {
		if strings.HasPrefix(path, prefix) {
			out = append(out, path)
		}
	}
	return out
}
