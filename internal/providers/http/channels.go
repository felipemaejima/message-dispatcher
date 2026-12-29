package http

import (
	"encoding/json"
	"net/http"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/gin-gonic/gin"
)

// createChannel is POST /v1/channels: 201 with the Channel, in the key's Project.
func createChannel(channels *application.Channels) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var body struct {
			Name         string         `json:"name"`
			Provider     string         `json:"provider"`
			AddressLabel string         `json:"address_label"`
			Settings     map[string]any `json:"settings"`
			Credentials  map[string]any `json:"credentials"`
			RateLimit    *float64       `json:"rate_limit"`
		}
		if err := bind(c, &body); err != nil {
			return err
		}
		actor, _ := principal(c)
		ch, err := channels.Create(c.Request.Context(), actor, domain.Channel{Project: actor.Project, Name: body.Name,
			Provider: body.Provider, AddressLabel: body.AddressLabel, Settings: body.Settings, Credentials: body.Credentials, RateLimit: body.RateLimit})
		if err != nil {
			return err
		}
		c.Header("Location", "/v1/channels/"+ch.Name)
		c.JSON(http.StatusCreated, ch)
		return nil
	})
}

// listChannels is GET /v1/channels: the page of the key's Project's Channels by name.
func listChannels(channels *application.Channels) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var after string
		limit, err := readPage(c, &after)
		if err != nil {
			return err
		}
		if after != "" && !domain.ValidChannelName(after) { // the cursor is not signed
			return newProblem(http.StatusBadRequest, slugValidation, "cursor does not decode")
		}
		k, _ := principal(c)
		rows, err := channels.List(c.Request.Context(), k.Project, after, limit+1)
		if err != nil {
			return err
		}
		p, err := newPage(c, rows, limit, func(ch domain.Channel) any { return ch.Name })
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, p)
		return nil
	})
}

// getChannel is GET /v1/channels/{name}: the Channel of the key's Project.
func getChannel(channels *application.Channels) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		k, _ := principal(c)
		ch, err := channels.Get(c.Request.Context(), k.Project, c.Param("name"))
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, ch)
		return nil
	})
}

// sent is a field of a PATCH body: Set says the body carried it, null included.
type sent[T any] struct {
	Set   bool
	Value T
}

func (s *sent[T]) UnmarshalJSON(b []byte) error { // encoding/json calls it on null too
	s.Set = true
	return json.Unmarshal(b, &s.Value)
}

// ptr is nil when the field was not sent, else its value.
func (s sent[T]) ptr() *T {
	if !s.Set {
		return nil
	}
	return &s.Value
}

// patchChannel is PATCH /v1/channels/{name}: 200 with the Channel. name is not a
// field of the body, so sending it is the 400 of an unknown field.
func patchChannel(channels *application.Channels) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var body struct {
			Provider     sent[string]         `json:"provider"`
			AddressLabel sent[string]         `json:"address_label"`
			Settings     sent[map[string]any] `json:"settings"`
			Credentials  sent[map[string]any] `json:"credentials"`
			RateLimit    sent[*float64]       `json:"rate_limit"`
		}
		if err := bind(c, &body); err != nil {
			return err
		}
		actor, _ := principal(c)
		ch, err := channels.Update(c.Request.Context(), actor, actor.Project, c.Param("name"), application.ChannelPatch{
			Provider: body.Provider.ptr(), AddressLabel: body.AddressLabel.ptr(), Settings: body.Settings.ptr(),
			Credentials: body.Credentials.ptr(), RateLimit: body.RateLimit.Value, RateLimitSent: body.RateLimit.Set})
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, ch)
		return nil
	})
}

// deleteChannel is DELETE /v1/channels/{name}: 204, and the name is free at once.
func deleteChannel(channels *application.Channels) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		actor, _ := principal(c)
		if err := channels.Delete(c.Request.Context(), actor, actor.Project, c.Param("name")); err != nil {
			return err
		}
		c.Status(http.StatusNoContent)
		return nil
	})
}
