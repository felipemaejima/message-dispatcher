package http

import (
	"math"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/gin-gonic/gin"
)

// lookup reads the {id} and the optional ?occurred_at= of a history route by id.
// An id that is not a UUID names nothing: 404.
func lookup(c *gin.Context) (uuid.UUID, *time.Time, error) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return id, nil, ports.ErrNotFound
	}
	s := c.Query("occurred_at")
	if s == "" {
		return id, nil, nil
	}
	at, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return id, nil, newProblem(http.StatusBadRequest, slugValidation, "occurred_at must be RFC 3339")
	}
	at = at.UTC().Truncate(time.Microsecond) // what timestamptz stores
	return id, &at, nil
}

// nullTime is t in UTC, or JSON null for the zero time.
func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

// null is s, or JSON null for "".
func null[T ~string](s T) *T {
	if s == "" {
		return nil
	}
	return &s
}

// getPublication is GET /v1/publications/{id}: the Publication of the key's
// Project with its Deliveries counted. 404 until the worker consumed it.
func getPublication(history ports.HistoryReader) gin.HandlerFunc {
	type count struct {
		Status domain.DeliveryStatus  `json:"status"`
		Reason *domain.DeliveryReason `json:"reason"`
		Count  int                    `json:"count"`
	}
	type flowRun struct {
		Flow           string               `json:"flow"`
		Template       domain.TemplateRef   `json:"template"`
		Status         domain.FlowRunStatus `json:"status"`
		Reason         *string              `json:"reason"`
		Missing        []string             `json:"missing"` // null unless blocked
		RecipientCount *int                 `json:"recipient_count"`
	}
	return handle(func(c *gin.Context) error {
		id, at, err := lookup(c)
		if err != nil {
			return err
		}
		k, _ := principal(c)
		p, err := history.Publication(c.Request.Context(), k.Project, id, at)
		if err != nil {
			return err
		}
		counts := make([]count, len(p.DeliveryCounts))
		for i, n := range p.DeliveryCounts {
			counts[i] = count{n.Status, null(n.Reason), n.Count}
		}
		runs := make([]flowRun, len(p.FlowRuns))
		for i, r := range p.FlowRuns {
			runs[i] = flowRun{Flow: r.Flow.Key, Template: r.Template, Status: r.Status, Reason: null(r.Reason), Missing: r.Missing}
			if r.Status == domain.FlowRunExpanded {
				runs[i].RecipientCount = &r.RecipientCount
			}
		}
		c.JSON(http.StatusOK, gin.H{"id": p.ID, "type": p.Type, "name": null(p.Name), "occurred_at": p.OccurredAt.UTC(),
			"received_at": p.ReceivedAt.UTC(), "recipient_count": p.RecipientCount, "delivery_counts": counts, "flow_runs": runs})
		return nil
	})
}

// delivery is the item of a Delivery: a Delivery in docs/api/openapi.yaml.
type delivery struct {
	ID            uuid.UUID `json:"id"`
	PublicationID uuid.UUID `json:"publication_id"`
	OccurredAt    time.Time `json:"occurred_at"`
	Channel       string    `json:"channel"`
	Recipient     struct {
		ExternalID *string `json:"external_id"`
	} `json:"recipient"`
	Address   *string                `json:"address"`
	Status    domain.DeliveryStatus  `json:"status"`
	Reason    *domain.DeliveryReason `json:"reason"`
	Flow      *string                `json:"flow"`     // the key; null in a Direct message
	Template  *domain.TemplateRef    `json:"template"` // null in a Direct message
	CreatedAt time.Time              `json:"created_at"`
	UpdatedAt time.Time              `json:"updated_at"`
	Reports   struct {
		DeliveredAt  *time.Time `json:"delivered_at"`
		BouncedAt    *time.Time `json:"bounced_at"`
		ComplainedAt *time.Time `json:"complained_at"`
		RejectedAt   *time.Time `json:"rejected_at"`
	} `json:"reports"`
}

// newDelivery is d as k reads it: without the Address unless k covers manage,
// for it may be the registry's, which a publish key does not read.
func newDelivery(d domain.Delivery, k domain.Key) delivery {
	if !k.Scope.Covers(domain.ScopeManage) {
		d.Address = ""
	}
	out := delivery{ID: d.ID, PublicationID: d.PublicationID, OccurredAt: d.OccurredAt.UTC(), Channel: d.Channel, Address: null(d.Address),
		Status: d.Status, Reason: null(d.Reason), Flow: null(d.Flow), CreatedAt: d.CreatedAt.UTC(), UpdatedAt: d.UpdatedAt.UTC()}
	out.Recipient.ExternalID = null(d.RecipientExternalID)
	r := &out.Reports
	r.DeliveredAt, r.BouncedAt, r.ComplainedAt, r.RejectedAt = nullTime(d.Reports.DeliveredAt), nullTime(d.Reports.BouncedAt),
		nullTime(d.Reports.ComplainedAt), nullTime(d.Reports.RejectedAt)
	if d.Template.Key != "" {
		out.Template = &d.Template
	}
	return out
}

func newDeliveries(rows []domain.Delivery, k domain.Key) []delivery {
	items := make([]delivery, len(rows))
	for i, d := range rows {
		items[i] = newDelivery(d, k)
	}
	return items
}

// listPublicationDeliveries is GET /v1/publications/{id}/deliveries: the page of
// the Publication's Deliveries, by id.
func listPublicationDeliveries(history ports.HistoryReader) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		id, at, err := lookup(c)
		if err != nil {
			return err
		}
		var after uuid.UUID // the cursor is not signed: decoding it as a UUID checks it
		limit, err := readPage(c, &after)
		if err != nil {
			return err
		}
		k, _ := principal(c)
		rows, err := history.PublicationDeliveries(c.Request.Context(), k.Project, id, at, after, limit+1)
		if err != nil {
			return err
		}
		p, err := newPage(c, newDeliveries(rows, k), limit, func(d delivery) any { return d.ID })
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, p)
		return nil
	})
}

// getDelivery is GET /v1/deliveries/{id}: the Delivery of the key's Project with
// its Attempts, [] when it has none.
func getDelivery(history ports.HistoryReader) gin.HandlerFunc {
	type attempt struct {
		Number            int                  `json:"number"`
		StartedAt         time.Time            `json:"started_at"`
		DurationMS        *int64               `json:"duration_ms"`
		Result            domain.AttemptResult `json:"result"`
		Provider          string               `json:"provider"`
		ProviderMessageID *string              `json:"provider_message_id"`
		HTTPStatus        *int                 `json:"http_status"`
		ProviderCode      *string              `json:"provider_code"`
		Error             *string              `json:"error"`
	}
	return handle(func(c *gin.Context) error {
		id, at, err := lookup(c)
		if err != nil {
			return err
		}
		k, _ := principal(c)
		d, err := history.Delivery(c.Request.Context(), k.Project, id, at)
		if err != nil {
			return err
		}
		attempts := make([]attempt, len(d.Attempts))
		for i, a := range d.Attempts {
			attempts[i] = attempt{Number: a.Number, StartedAt: a.StartedAt.UTC(), Result: a.Result, Provider: a.Provider,
				ProviderMessageID: null(a.ProviderMessageID), ProviderCode: null(a.ProviderCode), Error: null(a.Error)}
			if a.Result != domain.ResultSending { // the duration comes with the outcome
				ms := a.Duration.Milliseconds()
				attempts[i].DurationMS = &ms
			}
			if a.HTTPStatus != 0 {
				attempts[i].HTTPStatus = &a.HTTPStatus
			}
		}
		c.JSON(http.StatusOK, struct {
			delivery
			Attempts []attempt `json:"attempts"`
		}{newDelivery(d, k), attempts})
		return nil
	})
}

// listDeliveries is GET /v1/deliveries: the page of the Deliveries of the key's
// Project that occurred within [from, to), newest first.
func listDeliveries(history ports.HistoryReader) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		k, _ := principal(c)
		f := ports.DeliveryFilter{Project: k.Project}
		var err error
		if f.From, f.To, err = period(c); err != nil {
			return err
		}
		f.Status, f.Reason = domain.DeliveryStatus(c.Query("status")), domain.DeliveryReason(c.Query("reason"))
		f.Channel, f.Recipient, f.Flow = c.Query("channel"), c.Query("recipient"), c.Query("flow")
		// text refuses a NUL and invalid UTF-8: nothing holds them, and Postgres would answer an error.
		if filters := string(f.Status) + string(f.Reason) + f.Channel + f.Recipient + f.Flow; strings.ContainsRune(filters, 0) || !utf8.ValidString(filters) {
			return newProblem(http.StatusBadRequest, slugValidation, "a filter must be UTF-8 without NUL")
		}
		if s := c.Query("publication"); s != "" {
			id, err := uuid.Parse(s)
			if err != nil {
				return newProblem(http.StatusBadRequest, slugValidation, "publication must be a UUID")
			}
			f.Publication = &id
		}
		f.After = ports.DeliveryPosition{OccurredAt: f.To, ID: uuid.Max()} // before every row of the interval
		limit, err := readPage(c, &f.After)
		if err != nil {
			return err
		}
		rows, err := history.ListDeliveries(c.Request.Context(), f, limit+1)
		if err != nil {
			return err
		}
		p, err := newPage(c, newDeliveries(rows, k), limit, func(d delivery) any { return ports.DeliveryPosition{OccurredAt: d.OccurredAt, ID: d.ID} })
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, p)
		return nil
	})
}

// listRejectedPublications is GET /v1/rejected-publications: the page of the
// Publications the worker refused in the key's Project, newest first.
func listRejectedPublications(history ports.HistoryReader) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		k, _ := principal(c)
		f := ports.RejectedFilter{Project: k.Project}
		var err error
		if f.From, f.To, err = period(c); err != nil {
			return err
		}
		f.After = ports.RejectedPosition{ReceivedAt: f.To, ID: math.MaxInt64} // before every row of the interval
		limit, err := readPage(c, &f.After)
		if err != nil {
			return err
		}
		rows, err := history.RejectedPublications(c.Request.Context(), f, limit+1)
		if err != nil {
			return err
		}
		p, err := newPage(c, rows, limit, func(r domain.RejectedPublication) any {
			return ports.RejectedPosition{ReceivedAt: r.ReceivedAt, ID: r.ID}
		})
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, p)
		return nil
	})
}
