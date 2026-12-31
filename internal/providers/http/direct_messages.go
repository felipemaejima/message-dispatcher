package http

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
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

// occurredAtLayout is the published occurred_at, in UTC to the microsecond with
// a fixed width: a candidate stamp weighs what any replay of the same body does,
// so the 1 MiB test on it holds for the replay.
const occurredAtLayout = "2006-01-02T15:04:05.000000Z07:00"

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
// confirmed; the worker has not consumed it yet. With an Idempotency-Key, a
// replay of the same body republishes the stamp the key holds.
func createDirectMessage(publisher ports.Publisher, idempotencyKeys ports.IdempotencyKeys) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		raw, err := io.ReadAll(c.Request.Body)
		if err != nil {
			return err
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(raw))
		var body struct {
			Project *string         `json:"project"`
			Content json.RawMessage `json:"content,omitempty"`
			To      []recipientBody `json:"to"`
		}
		if err := bind(c, &body); err != nil {
			return err
		}
		k, _ := principal(c)
		var errs domain.FieldErrors
		if body.Project != nil && *body.Project != k.Project {
			errs = append(errs, domain.FieldError{Field: "project", Rule: "eq"})
		}
		key, hasKey, valid := idempotencyKey(c.Request.Header)
		if !valid {
			errs = append(errs, domain.FieldError{Field: "Idempotency-Key", Rule: "pattern"})
		}
		// stamp is the Publication with id and occurredAt, as published, read back by the worker's function.
		stamp := func(id uuid.UUID, occurredAt time.Time) ([]byte, domain.DirectMessage, error) {
			// SetEscapeHTML(false): the html content goes as sent, not 6 bytes per < > &.
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
			err := enc.Encode(struct {
				Version    int             `json:"version"`
				Type       string          `json:"type"`
				Project    string          `json:"project"`
				ID         uuid.UUID       `json:"id"`
				OccurredAt string          `json:"occurred_at"`
				Content    json.RawMessage `json:"content,omitempty"`
				To         []recipientBody `json:"to"`
			}{2, domain.TypeDirectMessage, k.Project, id, occurredAt.UTC().Format(occurredAtLayout), body.Content, body.To})
			if err != nil {
				return nil, domain.DirectMessage{}, err
			}
			stamped := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
			m, err := domain.ParseDirectMessage(stamped)
			if r := (*domain.Rejection)(nil); errors.As(err, &r) && r.Reason == domain.ReasonTooLarge {
				return nil, m, newProblem(http.StatusRequestEntityTooLarge, slugPayloadTooLarge, "the Publication, once stamped, passes 1 MiB")
			}
			return stamped, m, err
		}
		stamped, m, err := stamp(uuid.New(), time.Now().UTC().Truncate(time.Microsecond))
		var r *domain.Rejection
		switch {
		case errors.As(err, &r):
			errs = append(errs, r.Errors...)
		case err != nil:
			return err
		}
		if errs != nil {
			return errs
		}
		replayed := false
		if hasKey {
			fingerprint := sha256.Sum256(append([]byte(domain.TypeDirectMessage+"\x00"), raw...))
			var id uuid.UUID
			var occurredAt time.Time
			takenAt := time.Now()
			id, occurredAt, replayed, err = idempotencyKeys.Take(c.Request.Context(), ports.IdempotencyKey{Project: k.Project, Key: key,
				Fingerprint: fingerprint[:], ID: m.ID, OccurredAt: m.OccurredAt}, takenAt)
			if err != nil {
				return err
			}
			// The client giving up is the case the key is for: the lock goes free anyway, else it expires in 30 s.
			defer func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), publishTimeout)
				defer cancel()
				if err := idempotencyKeys.Release(ctx, k.Project, key, takenAt); err != nil {
					_ = c.Error(err)
				}
			}()
			if replayed {
				if stamped, m, err = stamp(id, occurredAt); err != nil {
					return err
				}
			}
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), publishTimeout)
		defer cancel()
		if err := publisher.Publish(ctx, domain.QueueDefault, stamped); err != nil {
			return err
		}
		if replayed {
			c.Header("Idempotent-Replayed", "true")
		}
		occurredAt := m.OccurredAt.Format(time.RFC3339Nano)
		c.Header("Location", "/v1/publications/"+m.ID.String()+"?occurred_at="+url.QueryEscape(occurredAt))
		c.JSON(http.StatusAccepted, gin.H{"id": m.ID, "occurred_at": occurredAt})
		return nil
	})
}

// idempotencyKey reads the Idempotency-Key header: 1 to 255 ASCII characters
// 0x20 to 0x7E without " or \, raw or as the draft's Structured Fields String,
// whose quotes it drops. Empty or repeated, the header is not valid.
func idempotencyKey(h http.Header) (key string, present, valid bool) {
	values := h.Values("Idempotency-Key")
	if len(values) == 0 {
		return "", false, true
	}
	key = values[0]
	if len(key) >= 2 && key[0] == '"' && key[len(key)-1] == '"' {
		key = key[1 : len(key)-1]
	}
	if len(values) > 1 || len(key) < 1 || len(key) > 255 {
		return "", true, false
	}
	for _, b := range []byte(key) {
		if b < 0x20 || b > 0x7e || b == '"' || b == '\\' {
			return "", true, false
		}
	}
	return key, true, true
}
