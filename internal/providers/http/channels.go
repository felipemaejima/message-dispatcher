package http

import (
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
