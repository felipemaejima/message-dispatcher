package http

import (
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"strings"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
)

const problemsDoc = "https://github.com/felipemaejima/message-dispatcher/blob/main/docs/api/problems.md#"

// The slugs: anchors of docs/api/problems.md.
const (
	slugValidation      = "validation"
	slugNotFound        = "not-found"
	slugPayloadTooLarge = "payload-too-large"
	slugInternal        = "internal"
)

// problem is an RFC 9457 error. A handler returns one to pick the status; slug is
// its anchor in docs/api/problems.md. detail never carries an Address, data,
// external_id or credential.
type problem struct {
	Type      string             `json:"type"`
	Title     string             `json:"title"`
	Status    int                `json:"status"`
	Detail    string             `json:"detail,omitempty"`
	RequestID string             `json:"request_id"`
	Errors    domain.FieldErrors `json:"errors,omitempty"`
}

func newProblem(status int, slug, detail string) problem {
	return problem{Type: problemsDoc + slug, Title: http.StatusText(status), Status: status, Detail: detail}
}

// invalid is the 400 validation that lists errs.
func invalid(errs ...domain.FieldError) problem {
	p := newProblem(http.StatusBadRequest, slugValidation, "")
	p.Errors = errs
	return p
}

func (p problem) Error() string { return p.Type + ": " + p.Detail }

// handle is the only error path of a handler: a problem keeps its status,
// domain.FieldErrors is a 400 validation, any other error is a 500 whose message
// reaches the log, never the body.
func handle(h func(*gin.Context) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := h(c); err != nil {
			abort(c, err)
		}
	}
}

// recovery answers a panic like handle answers an error: the value and the stack
// reach the log, never the body.
func recovery(c *gin.Context) {
	defer func() {
		if v := recover(); v != nil {
			abort(c, fmt.Errorf("panic: %v\n%s", v, debug.Stack()))
		}
	}()
	c.Next()
}

func abort(c *gin.Context, err error) {
	var p problem
	var broken domain.FieldErrors
	switch {
	case errors.As(err, &p):
	case errors.As(err, &broken):
		p = invalid(broken...)
	default:
		_ = c.Error(err)
		p = newProblem(http.StatusInternalServerError, slugInternal, "")
	}
	p.RequestID = c.GetString(requestIDKey)
	c.Header("Content-Type", "application/problem+json")
	c.AbortWithStatusJSON(p.Status, p)
}

// maxBody caps every request body.
const maxBody = 1 << 20

func limitBody(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBody)
}

// bind decodes the JSON body into v and checks its binding tags.
func bind(c *gin.Context, v any) error {
	err := c.ShouldBindJSON(v)
	var tooLarge *http.MaxBytesError
	var broken validator.ValidationErrors
	switch {
	case err == nil:
		return nil
	case errors.As(err, &tooLarge):
		return newProblem(http.StatusRequestEntityTooLarge, slugPayloadTooLarge, "")
	case errors.As(err, &broken):
		errs := make([]domain.FieldError, len(broken))
		for i, e := range broken {
			_, path, _ := strings.Cut(e.Namespace(), ".") // drops the Go struct name
			errs[i] = domain.FieldError{Field: path, Rule: e.Tag()}
		}
		return invalid(errs...)
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		return invalid(domain.FieldError{Rule: "unknown"})
	}
	return invalid(domain.FieldError{Rule: "json"})
}
