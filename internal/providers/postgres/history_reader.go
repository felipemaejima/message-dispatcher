package postgres

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// The reads by id are pgx by hand too: the occurred_at predicate goes in only
// when the caller gives it, so Postgres prunes the partitions at plan time
// instead of meeting an "IS NULL OR".

func (h *History) Publication(ctx context.Context, project string, id uuid.UUID, occurredAt *time.Time) (domain.PublicationSummary, error) {
	var s domain.PublicationSummary
	p, err := h.publication(ctx, project, id, occurredAt)
	if err != nil {
		return s, err
	}
	// ponytail: contagem sob demanda; contadores agregados se o S9 pesar.
	rows, err := h.pool.Query(ctx, `SELECT status, coalesce(reason, ''), count(*) FROM deliveries
		WHERE project = $1 AND publication_id = $2 AND occurred_at = $3 GROUP BY 1, 2 ORDER BY 1, 2`, project, pgUUID(id), p.OccurredAt)
	if err != nil {
		return s, err
	}
	counts, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.DeliveryCount, error) {
		var c domain.DeliveryCount
		return c, r.Scan(&c.Status, &c.Reason, &c.Count)
	})
	if err != nil {
		return s, err
	}
	if counts == nil {
		counts = []domain.DeliveryCount{}
	}
	rows, err = h.pool.Query(ctx, `SELECT flow_id, flow_key, template_key, template_version, status, reason, missing, recipient_count
		FROM flow_runs WHERE project = $1 AND publication_id = $2 AND occurred_at = $3 ORDER BY flow_key, flow_id`, project, pgUUID(id), p.OccurredAt)
	if err != nil {
		return s, err
	}
	runs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.FlowRun, error) {
		run := domain.FlowRun{Project: project, PublicationID: id, OccurredAt: p.OccurredAt}
		var reason pgtype.Text
		var count pgtype.Int4
		err := r.Scan(&run.Flow.ID, &run.Flow.Key, &run.Template.Key, &run.Template.Version, &run.Status, &reason, &run.Missing, &count)
		run.ID, run.Reason, run.RecipientCount = domain.FlowRunID(project, id, run.Flow.ID), reason.String, int(count.Int32)
		return run, err
	})
	if runs == nil {
		runs = []domain.FlowRun{}
	}
	return domain.PublicationSummary{PublicationRecord: p, DeliveryCounts: counts, FlowRuns: runs}, err
}

func (h *History) PublicationDeliveries(ctx context.Context, project string, id uuid.UUID, occurredAt *time.Time, after uuid.UUID, limit int) ([]domain.Delivery, error) {
	p, err := h.publication(ctx, project, id, occurredAt)
	if err != nil {
		return nil, err
	}
	rows, err := h.pool.Query(ctx, `SELECT `+deliveryColumns+` FROM deliveries
		WHERE project = $1 AND publication_id = $2 AND occurred_at = $3 AND id > $4 ORDER BY id LIMIT $5`,
		project, pgUUID(id), p.OccurredAt, pgUUID(after), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanDelivery)
}

func (h *History) Delivery(ctx context.Context, project string, id uuid.UUID, occurredAt *time.Time) (domain.Delivery, error) {
	query, args := atOccurredAt(`SELECT `+deliveryColumns+` FROM deliveries WHERE id = $1 AND project = $2`, occurredAt, pgUUID(id), project)
	rows, err := h.pool.Query(ctx, query, args...)
	if err != nil {
		return domain.Delivery{}, err
	}
	found, err := pgx.CollectRows(rows, scanDelivery)
	if err != nil {
		return domain.Delivery{}, err
	}
	d, err := ports.OnlyOne(found, func(d domain.Delivery) time.Time { return d.OccurredAt })
	if err != nil {
		return d, err
	}
	// attempts has no project: the Delivery, found in project, scopes them.
	rows, err = h.pool.Query(ctx, `SELECT number, started_at, duration_ms, result, provider, provider_message_id, http_status,
			provider_code, error FROM attempts WHERE delivery_id = $1 AND occurred_at = $2 ORDER BY number`, pgUUID(id), d.OccurredAt)
	if err != nil {
		return d, err
	}
	d.Attempts, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.AttemptRecord, error) {
		a := domain.AttemptRecord{DeliveryID: id, OccurredAt: d.OccurredAt}
		var duration pgtype.Int8
		var status pgtype.Int4
		var messageID, code, message pgtype.Text
		err := r.Scan(&a.Number, &a.StartedAt, &duration, &a.Result, &a.Provider, &messageID, &status, &code, &message)
		a.Duration, a.HTTPStatus = time.Duration(duration.Int64)*time.Millisecond, int(status.Int32)
		a.ProviderMessageID, a.ProviderCode, a.Error = messageID.String, code.String, message.String
		return a, err
	})
	return d, err
}

// atOccurredAt is the query of a read by id, whose two args are $1 and $2,
// with occurred_at = $3 when the caller gives it.
func atOccurredAt(query string, occurredAt *time.Time, args ...any) (string, []any) {
	if occurredAt == nil {
		return query, args
	}
	return query + ` AND occurred_at = $3`, append(args, *occurredAt)
}

// publication is the only stored Publication id of project at occurredAt.
func (h *History) publication(ctx context.Context, project string, id uuid.UUID, occurredAt *time.Time) (domain.PublicationRecord, error) {
	query, args := atOccurredAt(`SELECT occurred_at, type, coalesce(name, ''), recipient_count, received_at FROM publications WHERE project = $1 AND id = $2`,
		occurredAt, project, pgUUID(id))
	rows, err := h.pool.Query(ctx, query, args...)
	if err != nil {
		return domain.PublicationRecord{}, err
	}
	found, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.PublicationRecord, error) {
		p := domain.PublicationRecord{Project: project, ID: id}
		return p, r.Scan(&p.OccurredAt, &p.Type, &p.Name, &p.RecipientCount, &p.ReceivedAt)
	})
	if err != nil {
		return domain.PublicationRecord{}, err
	}
	return ports.OnlyOne(found, func(p domain.PublicationRecord) time.Time { return p.OccurredAt })
}

const deliveryColumns = `id, publication_id, occurred_at, channel, recipient_external_id, address, status, reason, flow_key,
	template_key, template_version, created_at, updated_at, delivered_at, bounced_at, complained_at, rejected_at`

func scanDelivery(r pgx.CollectableRow) (domain.Delivery, error) {
	var d domain.Delivery
	var id, publication pgtype.UUID
	var externalID, address, reason, flow, template pgtype.Text
	var version pgtype.Int4
	var delivered, bounced, complained, rejected pgtype.Timestamptz // NULL: zero
	err := r.Scan(&id, &publication, &d.OccurredAt, &d.Channel, &externalID, &address, &d.Status, &reason, &flow, &template, &version,
		&d.CreatedAt, &d.UpdatedAt, &delivered, &bounced, &complained, &rejected)
	d.Reports = domain.Reports{DeliveredAt: delivered.Time, BouncedAt: bounced.Time, ComplainedAt: complained.Time, RejectedAt: rejected.Time}
	d.ID, d.PublicationID = id.Bytes, publication.Bytes
	d.RecipientExternalID, d.Address, d.Reason = externalID.String, address.String, domain.DeliveryReason(reason.String)
	d.Flow, d.Template = flow.String, domain.TemplateRef{Key: template.String, Version: int(version.Int32)}
	return d, err
}

func (h *History) ListDeliveries(ctx context.Context, f ports.DeliveryFilter, limit int) ([]domain.Delivery, error) {
	query := `SELECT ` + deliveryColumns + ` FROM deliveries
		WHERE project = $1 AND occurred_at >= $2 AND occurred_at < $3 AND (occurred_at, id) < ($4, $5)`
	args := []any{f.Project, f.From, f.To, f.After.OccurredAt, pgUUID(f.After.ID)}
	// Each filter goes in only when given, so the planner picks the index of the
	// one at hand: deliveries_recipient, deliveries_publication or deliveries_period.
	where := func(column string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(` AND %s = $%d`, column, len(args))
	}
	if f.Status != "" {
		where("status", string(f.Status))
	}
	if f.Reason != "" {
		where("reason", string(f.Reason))
	}
	if f.Channel != "" {
		where("channel", f.Channel)
	}
	if f.Recipient != "" {
		where("recipient_external_id", f.Recipient)
	}
	if f.Publication != nil {
		where("publication_id", pgUUID(*f.Publication))
	}
	if f.Flow != "" {
		where("flow_key", f.Flow)
	}
	args = append(args, limit)
	rows, err := h.pool.Query(ctx, query+fmt.Sprintf(` ORDER BY occurred_at DESC, id DESC LIMIT $%d`, len(args)), args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanDelivery)
}
