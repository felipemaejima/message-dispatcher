package http

import (
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/gin-gonic/gin"
)

// templateBody is the body of PUT /v1/templates/{key}; POST adds the key.
type templateBody struct {
	Content  map[string]map[string]*string `json:"content"` // pointers, so a null is seen
	Required []string                      `json:"required"`
}

// template is the body as t's content and required, or the 400 of each null in
// place of a Channel's content or of a source, which is no string.
func (b templateBody) template(t domain.Template) (domain.Template, error) {
	var nulls []domain.FieldError
	t.Content, t.Required = make(map[string]map[string]string, len(b.Content)), b.Required
	for _, name := range slices.Sorted(maps.Keys(b.Content)) {
		if b.Content[name] == nil {
			nulls = append(nulls, domain.FieldError{Field: "content." + name, Rule: "type"})
			continue
		}
		t.Content[name] = make(map[string]string, len(b.Content[name]))
		for _, field := range slices.Sorted(maps.Keys(b.Content[name])) {
			if source := b.Content[name][field]; source != nil {
				t.Content[name][field] = *source
			} else {
				nulls = append(nulls, domain.FieldError{Field: "content." + name + "." + field, Rule: "type"})
			}
		}
	}
	if nulls != nil {
		return t, invalid(nulls...)
	}
	return t, nil
}

// templateItem is a Template version as a listing shows it, without content.
type templateItem struct {
	Key       string    `json:"key"`
	Version   int       `json:"version"`
	CreatedAt time.Time `json:"created_at"`
}

func templateItems(rows []domain.Template) []templateItem {
	out := make([]templateItem, len(rows))
	for i, r := range rows {
		out[i] = templateItem{r.Key, r.Version, r.CreatedAt}
	}
	return out
}

// createTemplate is POST /v1/templates: 201 with the version created.
func createTemplate(templates *application.Templates) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var body struct {
			Key string `json:"key"`
			templateBody
		}
		if err := bind(c, &body); err != nil {
			return err
		}
		actor, _ := principal(c)
		t, err := body.template(domain.Template{Project: actor.Project, Key: body.Key})
		if err != nil {
			return err
		}
		v, err := templates.Create(c.Request.Context(), actor, t)
		if err != nil {
			return err
		}
		c.Header("Location", "/v1/templates/"+v.Key)
		c.JSON(http.StatusCreated, v)
		return nil
	})
}

// listTemplates is GET /v1/templates: the page of the key's Project's live
// Templates by key, each as its current version, without content.
func listTemplates(templates *application.Templates) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var after string
		limit, err := readPage(c, &after)
		if err != nil {
			return err
		}
		if after != "" && !domain.ValidSlug(after) { // the cursor is not signed
			return newProblem(http.StatusBadRequest, slugValidation, "cursor does not decode")
		}
		k, _ := principal(c)
		rows, err := templates.List(c.Request.Context(), k.Project, after, limit+1)
		if err != nil {
			return err
		}
		p, err := newPage(c, templateItems(rows), limit, func(i templateItem) any { return i.Key })
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, p)
		return nil
	})
}

// getTemplate is GET /v1/templates/{key}: the current version.
func getTemplate(templates *application.Templates) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		k, _ := principal(c)
		v, err := templates.Get(c.Request.Context(), k.Project, c.Param("key"))
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, v)
		return nil
	})
}

// putTemplate is PUT /v1/templates/{key}: 200 with the new version, or the
// current one when nothing changed. key is not a field of the body, so sending
// it is the 400 of an unknown field.
func putTemplate(templates *application.Templates) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var body templateBody
		if err := bind(c, &body); err != nil {
			return err
		}
		actor, _ := principal(c)
		t, err := body.template(domain.Template{Project: actor.Project, Key: c.Param("key")})
		if err != nil {
			return err
		}
		v, err := templates.Update(c.Request.Context(), actor, t)
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, v)
		return nil
	})
}

// deleteTemplate is DELETE /v1/templates/{key}: 204, and the key is free at once.
func deleteTemplate(templates *application.Templates) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		actor, _ := principal(c)
		if err := templates.Delete(c.Request.Context(), actor, actor.Project, c.Param("key")); err != nil {
			return err
		}
		c.Status(http.StatusNoContent)
		return nil
	})
}

// listTemplateVersions is GET /v1/templates/{key}/versions: the page of the
// live Template's versions by version, without content.
func listTemplateVersions(templates *application.Templates) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var after int
		limit, err := readPage(c, &after)
		if err != nil {
			return err
		}
		k, _ := principal(c)
		rows, err := templates.Versions(c.Request.Context(), k.Project, c.Param("key"), after, limit+1)
		if err != nil {
			return err
		}
		p, err := newPage(c, templateItems(rows), limit, func(i templateItem) any { return i.Version })
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, p)
		return nil
	})
}

// getTemplateVersion is GET /v1/templates/{key}/versions/{n}: the version n,
// live or deleted. An n that is no positive integer cannot exist: 404.
func getTemplateVersion(templates *application.Templates) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		n, err := strconv.ParseInt(c.Param("n"), 10, 32) // the column is an int
		if err != nil || n < 1 {
			return newProblem(http.StatusNotFound, slugNotFound, "")
		}
		k, _ := principal(c)
		v, err := templates.Version(c.Request.Context(), k.Project, c.Param("key"), int(n))
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, v)
		return nil
	})
}
