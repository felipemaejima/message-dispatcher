package http

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
)

const problemsDoc = "https://github.com/felipemaejima/message-dispatcher/blob/main/docs/api/problems.md#"

// problem is an RFC 9457 error. A handler returns one to pick the status; slug is
// its anchor in docs/api/problems.md. detail never carries an Address, data,
// external_id or credential.
type problem struct {
	Type      string `json:"type"`
	Title     string `json:"title"`
	Status    int    `json:"status"`
	Detail    string `json:"detail,omitempty"`
	RequestID string `json:"request_id"`
}

func newProblem(status int, slug, detail string) problem {
	return problem{Type: problemsDoc + slug, Title: http.StatusText(status), Status: status, Detail: detail}
}

func (p problem) Error() string { return p.Type + ": " + p.Detail }

// handle is the only error path of a handler: a problem keeps its status, any other
// error is a 500 whose message reaches the log, never the body.
func handle(h func(*gin.Context) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		err := h(c)
		if err == nil {
			return
		}
		var p problem
		if !errors.As(err, &p) {
			_ = c.Error(err)
			p = newProblem(http.StatusInternalServerError, "internal", "")
		}
		p.RequestID = c.GetString(requestIDKey)
		c.Header("Content-Type", "application/problem+json")
		c.AbortWithStatusJSON(p.Status, p)
	}
}
