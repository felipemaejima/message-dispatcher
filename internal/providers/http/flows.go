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

// listFlows is GET /v1/flows: the page of the key's Project's Flows by key.
func listFlows(flows *application.Flows) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		k, _ := principal(c)
		return pageByKey(c, domain.ValidSlug, func(after string, limit int) ([]domain.Flow, error) {
			return flows.List(c.Request.Context(), k.Project, after, limit)
		}, func(f domain.Flow) any { return f.Key })
	})
}

// patchFlow is PATCH /v1/flows/{key}: 200 with the Flow. key is not a field of
// the body, so sending it is the 400 of an unknown field.
func patchFlow(flows *application.Flows) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var body struct {
			Event    *string   `json:"event"`
			Template *string   `json:"template"`
			Groups   *[]string `json:"groups"`
		}
		if err := bind(c, &body); err != nil {
			return err
		}
		actor, _ := principal(c)
		f, err := flows.Update(c.Request.Context(), actor, actor.Project, c.Param("key"),
			domain.FlowPatch{Event: body.Event, Template: body.Template, Groups: body.Groups})
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, f)
		return nil
	})
}

// deleteFlow is DELETE /v1/flows/{key}: 204, and the key is free at once.
func deleteFlow(flows *application.Flows) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		actor, _ := principal(c)
		if err := flows.Delete(c.Request.Context(), actor, actor.Project, c.Param("key")); err != nil {
			return err
		}
		c.Status(http.StatusNoContent)
		return nil
	})
}
