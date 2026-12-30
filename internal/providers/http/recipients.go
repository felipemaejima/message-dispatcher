package http

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/gin-gonic/gin"
)

// jsonObject is a JSON object whose numbers stay json.Number, so attributes
// keep every digit through a merge and back to jsonb.
type jsonObject map[string]any

func (o *jsonObject) UnmarshalJSON(b []byte) error { // encoding/json calls it on null too
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return err
	}
	*o = m
	return nil
}

// createRecipient is POST /v1/recipients: 201 with the Recipient, in the key's Project.
func createRecipient(recipients *application.Recipients) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var body struct {
			ExternalID string         `json:"external_id"`
			Addresses  map[string]any `json:"addresses"`
			Attributes jsonObject     `json:"attributes"`
		}
		if err := bind(c, &body); err != nil {
			return err
		}
		actor, _ := principal(c)
		r, err := recipients.Create(c.Request.Context(), actor, body.ExternalID, body.Addresses, body.Attributes)
		if err != nil {
			return err
		}
		c.Header("Location", "/v1/recipients/"+url.PathEscape(r.ExternalID))
		c.JSON(http.StatusCreated, r)
		return nil
	})
}

// listRecipients is GET /v1/recipients: the page of the key's Project's
// Recipients by external_id.
func listRecipients(recipients *application.Recipients) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var after string
		limit, err := readPage(c, &after)
		if err != nil {
			return err
		}
		if after != "" && domain.ExternalIDRule(after) != "" { // the cursor is not signed
			return newProblem(http.StatusBadRequest, slugValidation, "cursor does not decode")
		}
		k, _ := principal(c)
		rows, err := recipients.List(c.Request.Context(), k.Project, after, limit+1)
		if err != nil {
			return err
		}
		p, err := newPage(c, rows, limit, func(r domain.RegisteredRecipient) any { return r.ExternalID })
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, p)
		return nil
	})
}

// getRecipient is GET /v1/recipients/{external_id}: the Recipient of the key's Project.
func getRecipient(recipients *application.Recipients) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		k, _ := principal(c)
		r, err := recipients.Get(c.Request.Context(), k.Project, c.Param("external_id"))
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, r)
		return nil
	})
}

// patchRecipient is PATCH /v1/recipients/{external_id}: 200 with the Recipient.
// The body is a JSON Merge Patch read as JSON whatever its Content-Type;
// external_id is not a field of it, so sending it is the 400 of an unknown field.
func patchRecipient(recipients *application.Recipients) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var body struct {
			Addresses  sent[map[string]any] `json:"addresses"`
			Attributes sent[jsonObject]     `json:"attributes"`
		}
		if err := bind(c, &body); err != nil {
			return err
		}
		patch := domain.RecipientPatch{Addresses: body.Addresses.ptr()}
		if body.Attributes.Set {
			attributes := map[string]any(body.Attributes.Value)
			patch.Attributes = &attributes
		}
		actor, _ := principal(c)
		r, err := recipients.Patch(c.Request.Context(), actor, actor.Project, c.Param("external_id"), patch)
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, r)
		return nil
	})
}

// deleteRecipient is DELETE /v1/recipients/{external_id}: 204, and the
// external_id is free at once.
func deleteRecipient(recipients *application.Recipients) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		actor, _ := principal(c)
		if err := recipients.Delete(c.Request.Context(), actor, actor.Project, c.Param("external_id")); err != nil {
			return err
		}
		c.Status(http.StatusNoContent)
		return nil
	})
}
