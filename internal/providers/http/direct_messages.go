package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/gin-gonic/gin"
)

// publishTimeout bounds the broker's confirm.
const publishTimeout = 5 * time.Second

// recipientBody is a Recipient as the API takes it: its values go unread to the
// domain's validation, but an unknown field is the 400 of foundation.
type recipientBody struct {
	ExternalID json.RawMessage `json:"external_id,omitempty"`
	Addresses  json.RawMessage `json:"addresses,omitempty"`
	Attributes json.RawMessage `json:"attributes,omitempty"`
	Save       json.RawMessage `json:"save,omitempty"`
}

// createDirectMessage is POST /v1/direct-messages: it stamps version, type,
// the key's Project, a new id and occurred_at, validates the result with the
// worker's own function and publishes exactly those bytes. 202 once the broker
// confirmed; the worker has not consumed it yet.
func createDirectMessage(publisher ports.Publisher) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var body struct {
			Project *string         `json:"project"`
			Content json.RawMessage `json:"content,omitempty"`
			To      []recipientBody `json:"to,omitempty"`
		}
		if err := bind(c, &body); err != nil {
			return err
		}
		k, _ := principal(c)
		var errs domain.FieldErrors
		if body.Project != nil && *body.Project != k.Project {
			errs = append(errs, domain.FieldError{Field: "project", Rule: "eq"})
		}
		// SetEscapeHTML(false): the html content goes as sent, not 6 bytes per < > &.
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		err := enc.Encode(struct {
			Version    int             `json:"version"`
			Type       string          `json:"type"`
			Project    string          `json:"project"`
			ID         uuid.UUID       `json:"id"`
			OccurredAt time.Time       `json:"occurred_at"`
			Content    json.RawMessage `json:"content,omitempty"`
			To         []recipientBody `json:"to,omitempty"`
		}{2, domain.TypeDirectMessage, k.Project, uuid.New(), time.Now().UTC().Truncate(time.Microsecond), body.Content, body.To})
		if err != nil {
			return err
		}
		stamped := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
		m, err := domain.ParseDirectMessage(stamped)
		var r *domain.Rejection
		switch {
		case errors.As(err, &r) && r.Reason == domain.ReasonTooLarge:
			return newProblem(http.StatusRequestEntityTooLarge, slugPayloadTooLarge, "the Publication, once stamped, passes 1 MiB")
		case errors.As(err, &r):
			errs = append(errs, r.Errors...)
		case err != nil:
			return err
		}
		if errs != nil {
			return errs
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), publishTimeout)
		defer cancel()
		if err := publisher.Publish(ctx, stamped); err != nil {
			return err
		}
		occurredAt := m.OccurredAt.Format(time.RFC3339Nano)
		c.Header("Location", "/v1/publications/"+m.ID.String()+"?occurred_at="+url.QueryEscape(occurredAt))
		c.JSON(http.StatusAccepted, gin.H{"id": m.ID, "occurred_at": occurredAt})
		return nil
	})
}
