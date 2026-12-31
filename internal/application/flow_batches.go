package application

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// FlowBatches is the worker's handler of a flow_batch: it sends the lot's
// Recipients the frozen version of the Template, rendered for each, through
// the pipeline of a Publication (docs/specs/flows.md#worker-o-flow_batch).
// Safe for concurrent use.
type FlowBatches struct {
	*Admission
	recipients ports.Recipients
	flows      ports.Flows
	templates  ports.Templates
	channels   *ChannelCache
	compiled   *TemplateCache
	notifiers  map[string]ports.Notifier // the Provider registry, by Provider name
	logger     *slog.Logger
}

func NewFlowBatches(admission *Admission, recipients ports.Recipients, flows ports.Flows, templates ports.Templates,
	channels *ChannelCache, compiled *TemplateCache, notifiers map[string]ports.Notifier, logger *slog.Logger) *FlowBatches {
	return &FlowBatches{Admission: admission, recipients: recipients, flows: flows, templates: templates, channels: channels, compiled: compiled,
		notifiers: notifiers, logger: logger}
}

// Handle decides the outcome of one flow_batch, as DirectMessages.Handle does.
func (h *FlowBatches) Handle(ctx context.Context, body []byte) domain.Outcome {
	b, err := domain.ParseFlowBatch(body)
	return h.handle(ctx, b, err)
}

// handle is Handle of b, which ParseFlowBatch read with err. The save already
// ran in the expansion.
// ponytail: lote renderizado inteiro em memória; teto = 2 filas × prefetch × lote × tamanho renderizado
// (2 × 400 × 1.000 × 50 KB = 40 GB no pior caso). Renderizar de novo no envio, ou gravar a Attempt por trecho, se o S4 (#131) acusar a memória.
// ponytail: e os dados do template de cada Recipient (atributos do cadastro mesclados aos inline) se montam para o lote inteiro
// antes da reserva. Montar por Recipient no envio se o S4 acusar a memória.
func (h *FlowBatches) handle(ctx context.Context, b domain.FlowBatch, err error) domain.Outcome {
	log := h.logger.With(logAttrs(b.Envelope)...)
	db := context.WithoutCancel(ctx)
	at := now()
	if out, ok := h.admit(db, log, b.Envelope, err, at); !ok {
		return out
	}
	log = log.With("flow_run_id", domain.FlowRunID(b.Project, b.ID, b.Flow.ID).String())
	live, err := h.flows.FlowExists(db, b.Project, b.Flow.ID)
	if err != nil {
		return postgresFailed(log, err)
	}
	version, err := h.templates.TemplateVersion(db, b.Project, b.Template.Key, b.Template.Version)
	if errors.Is(err, ports.ErrNotFound) { // versions are never deleted: a forged lot
		return h.reject(db, log, b.Envelope, domain.Rejection{Reason: domain.ReasonInvalid, Errors: domain.FieldErrors{{Field: "template", Rule: "unknown"}}})
	}
	if err != nil {
		return postgresFailed(log, err)
	}

	names := slices.Sorted(maps.Keys(version.Content))
	flow := strconv.FormatInt(b.Flow.ID, 10)
	targets := make([]target, 0, len(b.Recipients)*len(names))
	ids := make([]uuid.UUID, 0, cap(targets))
	for i, r := range b.Recipients {
		for _, name := range names {
			id := domain.DeliveryID(b.Project, b.ID, flow, r.Identity(i), name)
			ids = append(ids, id)
			targets = append(targets, target{delivery: domain.DeliveryRecord{ID: id, OccurredAt: b.OccurredAt, Project: b.Project,
				PublicationID: b.ID, Channel: name, RecipientExternalID: r.ExternalID, Flow: b.Flow, Template: b.Template, At: at}})
		}
	}
	states, err := h.history.Deliveries(db, b.Project, b.OccurredAt, ids)
	if err != nil {
		return postgresFailed(log, err)
	}
	if allFinal(states, ids) {
		return domain.Ack
	}
	if !live { // the emergency brake: what has not gone out is skipped, no Channel nor Recipient read
		var batch domain.HistoryBatch
		for _, t := range targets {
			if state, stored := states[t.delivery.ID]; !stored || !state.Status.Final() {
				d := t.delivery
				d.Status, d.Reason, d.AttemptCount = domain.StatusSkipped, domain.FlowDeleted, state.AttemptCount
				batch.Deliveries = append(batch.Deliveries, d)
			}
		}
		if err := h.history.Record(db, batch); err != nil {
			return postgresFailed(log, err)
		}
		logRecorded(log, batch, nil)
		return domain.Ack
	}

	routes, err := h.routes(db, version, names)
	if err != nil {
		return postgresFailed(log, err)
	}
	var lookup []string
	for _, r := range b.Recipients {
		if r.ExternalID != "" {
			lookup = append(lookup, r.ExternalID)
		}
	}
	registered := map[string]domain.RegisteredRecipient{}
	if lookup != nil {
		if registered, err = h.recipients.RegisteredRecipients(db, b.Project, lookup); err != nil {
			return postgresFailed(log, err)
		}
	}
	required := withPrefix(version.Required, "recipient.")                    // the data.* were met in the expansion
	shared := domain.TemplateData(b.Data, domain.TemplateRecipient{})["data"] // converted once per lot, read only by the templates
	for i, r := range b.Recipients {
		reg, found := registered[r.ExternalID]
		data := templateData(shared, r, reg)
		missing := domain.MissingPaths(required, data) != nil
		for j := range names {
			t := &targets[i*len(names)+j]
			t.address, t.skipped = domain.AddressOn(routes[t.delivery.Channel].channel.AddressLabel, r.Addresses, reg.Addresses, found, routes[t.delivery.Channel].addressOptional)
			if t.skipped == "" && missing {
				t.skipped = domain.MissingData
			}
			t.data = data
		}
	}
	return deliver(ctx, db, log, h.history, routes, states, domain.HistoryBatch{}, targets)
}

// templateData is what the template sees of the lot's data, as TemplateData
// converted it, and of r, inline in the lot, and reg, its registry entry
// (zero when not registered): its Addresses by the rule of
// Address, the inline winning in the labels it carries, and its attributes,
// the inline merged over the registry's for this send only. Built once per
// Recipient, for all its Channels.
// ponytail: a mescla chega a 2.000 chaves por objeto, e o range aninhado a ~4× o pior caso de templates (~64 ms por campo). Conferir no lote se o S4 acusar.
func templateData(data any, r domain.Recipient, reg domain.RegisteredRecipient) map[string]any {
	addresses := maps.Clone(reg.Addresses)
	if addresses == nil {
		addresses = map[string]string{}
	}
	maps.Copy(addresses, r.Addresses)
	attributes := reg.Attributes
	if r.Attributes != nil {
		attributes = domain.MergePatch(reg.Attributes, r.Attributes).(map[string]any)
	}
	out := domain.TemplateData(nil, domain.TemplateRecipient{ExternalID: r.ExternalID, Addresses: addresses, Attributes: attributes})
	out["data"] = data
	return out
}

// routes resolves each Channel of version by the cache, and its content
// compiled against the Channel's current Provider by the cache of versions.
func (h *FlowBatches) routes(ctx context.Context, version domain.Template, names []string) (map[string]route, error) {
	channels, err := h.channels.Channels(ctx, version.Project, names)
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
		compiled, broken := h.compiled.Content(version, name, ch.Provider)
		if broken != nil {
			routes[name] = route{channel: ch, refused: domain.InvalidContent}
			continue
		}
		rt := routeOn(ch, notifier)
		rt.template = compiled
		routes[name] = rt
	}
	return routes, nil
}
