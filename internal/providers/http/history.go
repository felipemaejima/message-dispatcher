package http

import (
	"net/http"
	"time"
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
		c.JSON(http.StatusOK, gin.H{"id": p.ID, "type": p.Type, "occurred_at": p.OccurredAt.UTC(), "received_at": p.ReceivedAt.UTC(),
			"recipient_count": p.RecipientCount, "delivery_counts": counts})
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
	CreatedAt time.Time              `json:"created_at"`
	UpdatedAt time.Time              `json:"updated_at"`
}

func newDelivery(d domain.Delivery) delivery {
	out := delivery{ID: d.ID, PublicationID: d.PublicationID, OccurredAt: d.OccurredAt.UTC(), Channel: d.Channel, Address: null(d.Address),
		Status: d.Status, Reason: null(d.Reason), CreatedAt: d.CreatedAt.UTC(), UpdatedAt: d.UpdatedAt.UTC()}
	out.Recipient.ExternalID = null(d.RecipientExternalID)
	return out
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
		items := make([]delivery, len(rows))
		for i, d := range rows {
			items[i] = newDelivery(d)
		}
		p, err := newPage(c, items, limit, func(d delivery) any { return d.ID })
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
		Number            int       `json:"number"`
		StartedAt         time.Time `json:"started_at"`
		DurationMS        *int64    `json:"duration_ms"`
		Result            string    `json:"result"`
		Provider          string    `json:"provider"`
		ProviderMessageID *string   `json:"provider_message_id"`
		HTTPStatus        *int      `json:"http_status"`
		ProviderCode      *string   `json:"provider_code"`
		Error             *string   `json:"error"`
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
		}{newDelivery(d), attempts})
		return nil
	})
}
