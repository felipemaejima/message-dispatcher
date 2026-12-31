package http

import (
	"net/http"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/gin-gonic/gin"
)

// createFlow is POST /v1/flows: 201 with the Flow, in the key's Project.
func createFlow(flows *application.Flows) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var body struct {
			Key      string   `json:"key"`
			Event    string   `json:"event"`
			Template string   `json:"template"`
			Groups   []string `json:"groups"`
		}
		if err := bind(c, &body); err != nil {
			return err
		}
		actor, _ := principal(c)
		f, err := flows.Create(c.Request.Context(), actor, domain.Flow{Project: actor.Project, Key: body.Key, Event: body.Event,
			Template: body.Template, Groups: body.Groups})
		if err != nil {
			return err
		}
		c.Header("Location", "/v1/flows/"+f.Key)
		c.JSON(http.StatusCreated, f)
		return nil
	})
}

// getFlow is GET /v1/flows/{key}: the Flow of the key's Project.
func getFlow(flows *application.Flows) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		k, _ := principal(c)
		f, err := flows.Get(c.Request.Context(), k.Project, c.Param("key"))
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, f)
		return nil
	})
}
