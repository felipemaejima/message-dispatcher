package http

import (
	"context"
	"net/http"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/gin-gonic/gin"
)

// createGroup is POST /v1/groups: 201 with the Group, in the key's Project.
func createGroup(groups *application.Groups) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var body struct {
			Key string `json:"key"`
		}
		if err := bind(c, &body); err != nil {
			return err
		}
		actor, _ := principal(c)
		g, err := groups.Create(c.Request.Context(), actor, body.Key)
		if err != nil {
			return err
		}
		c.Header("Location", "/v1/groups/"+g.Key)
		c.JSON(http.StatusCreated, g)
		return nil
	})
}

// getGroup is GET /v1/groups/{key}: the Group of the key's Project.
func getGroup(groups *application.Groups) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		k, _ := principal(c)
		g, err := groups.Get(c.Request.Context(), k.Project, c.Param("key"))
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, g)
		return nil
	})
}

// listGroups is GET /v1/groups: the page of the key's Project's Groups by key.
func listGroups(groups *application.Groups) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var after string
		limit, err := readPage(c, &after)
		if err != nil {
			return err
		}
		if after != "" && !domain.ValidProjectSlug(after) { // the cursor is not signed
			return newProblem(http.StatusBadRequest, slugValidation, "cursor does not decode")
		}
		k, _ := principal(c)
		rows, err := groups.List(c.Request.Context(), k.Project, after, limit+1)
		if err != nil {
			return err
		}
		p, err := newPage(c, rows, limit, func(g domain.Group) any { return g.Key })
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, p)
		return nil
	})
}

// deleteGroup is DELETE /v1/groups/{key}: 204, its members gone with it and
// the key free at once.
func deleteGroup(groups *application.Groups) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		actor, _ := principal(c)
		if err := groups.Delete(c.Request.Context(), actor, actor.Project, c.Param("key")); err != nil {
			return err
		}
		c.Status(http.StatusNoContent)
		return nil
	})
}

// changeMembers is POST or DELETE /v1/groups/{key}/members, by change, one of
// groups' methods: 204, the external_ids all added or removed, or none. A
// missing Group is the 404 before any 400 of the body.
func changeMembers(groups *application.Groups, change func(context.Context, domain.Key, string, string, []string) error) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		actor, _ := principal(c)
		if _, err := groups.Get(c.Request.Context(), actor.Project, c.Param("key")); err != nil {
			return err
		}
		var body struct {
			ExternalIDs []string `json:"external_ids"`
		}
		if err := bind(c, &body); err != nil {
			return err
		}
		if err := change(c.Request.Context(), actor, actor.Project, c.Param("key"), body.ExternalIDs); err != nil {
			return err
		}
		c.Status(http.StatusNoContent)
		return nil
	})
}

// listMembers is GET /v1/groups/{key}/members: the page of the Group's members
// by external_id. A missing Group is the 404 before any 400 of limit or cursor.
func listMembers(groups *application.Groups) gin.HandlerFunc {
	type member struct {
		ExternalID string `json:"external_id"`
	}
	return handle(func(c *gin.Context) error {
		k, _ := principal(c)
		if _, err := groups.Get(c.Request.Context(), k.Project, c.Param("key")); err != nil {
			return err
		}
		var after string
		limit, err := readPage(c, &after)
		if err != nil {
			return err
		}
		if after != "" && domain.ExternalIDRule(after) != "" { // the cursor is not signed
			return newProblem(http.StatusBadRequest, slugValidation, "cursor does not decode")
		}
		ids, err := groups.Members(c.Request.Context(), k.Project, c.Param("key"), after, limit+1)
		if err != nil {
			return err
		}
		rows := make([]member, len(ids))
		for i, id := range ids {
			rows[i] = member{id}
		}
		p, err := newPage(c, rows, limit, func(m member) any { return m.ExternalID })
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, p)
		return nil
	})
}
