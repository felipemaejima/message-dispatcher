package http

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/gin-gonic/gin"
)

const problemsDoc = "https://github.com/felipemaejima/message-dispatcher/blob/main/docs/api/problems.md#"

// slug is an anchor of docs/api/problems.md; its own type keeps it from
// swapping places with detail.
type slug string

const (
	slugValidation        slug = "validation"
	slugUnauthorized      slug = "unauthorized"
	slugForbidden         slug = "forbidden"
	slugNotFound          slug = "not-found"
	slugAlreadyExists     slug = "already-exists"
	slugInUse             slug = "in-use"
	slugAmbiguousID       slug = "ambiguous-id"
	slugPayloadTooLarge   slug = "payload-too-large"
	slugInvalidConfig     slug = "invalid-configuration"
	slugInternal          slug = "internal"
	slugUnavailable       slug = "unavailable"
	slugKeyReused         slug = "idempotency-key-reused"
	slugKeyInFlight       slug = "idempotency-key-in-flight"
	slugUnknownRecipients slug = "unknown-recipients"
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
	// Candidates are the occurred_at of an ambiguous-id, to repeat the call with.
	Candidates []time.Time `json:"candidates,omitempty"`
	// Templates or Flows are the keys of those that cite the resource of an in-use.
	Templates []string `json:"templates,omitempty"`
	Flows     []string `json:"flows,omitempty"`
	// Missing are the external_ids of an unknown-recipients without a Recipient.
	Missing []string `json:"missing,omitempty"`
}

func newProblem(status int, s slug, detail string) problem {
	return problem{Type: problemsDoc + string(s), Title: http.StatusText(status), Status: status, Detail: detail}
}

// invalid is the 400 validation that lists errs.
func invalid(errs ...domain.FieldError) problem {
	p := newProblem(http.StatusBadRequest, slugValidation, "")
	p.Errors = errs
	return p
}

func (p problem) Error() string { return p.Type + ": " + p.Detail }

// handle is the only error path of a handler: a problem keeps its status,
// domain.FieldErrors is a 400 validation, domain.InvalidConfiguration a 422,
// ports.ErrNotFound a 404,
// ports.ErrAlreadyExists a 409, domain.InUse a 409 with its Templates or Flows, ports.AmbiguousID a 409 with its candidates,
// ports.UnknownRecipients a 422 with its missing,
// domain.ErrIdempotencyKeyReused a 422, domain.ErrIdempotencyKeyInFlight a 409, a body over the cap is a 413, any other error is
// a 500 whose message reaches the log, never the body.
func handle(h func(*gin.Context) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := h(c); err != nil {
			abort(c, err)
		}
	}
}

// recovery, the outermost middleware, answers a panic like handle answers an
// error: the value and the stack reach the log, never the body. It answers before
// it logs, so a broken logger cannot cost the client its 500.
func recovery(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler { // net/http drops the connection and logs nothing
				panic(v)
			}
			if !c.Writer.Written() { // else the client already has its status and part of the body
				abort(c, newProblem(http.StatusInternalServerError, slugInternal, ""))
			}
			logger.Log(c.Request.Context(), slog.LevelError, "panic", "panic", fmt.Sprint(v),
				"stack", string(debug.Stack()), requestIDKey, c.GetString(requestIDKey))
		}()
		c.Next()
	}
}

func abort(c *gin.Context, err error) {
	var p problem
	var broken domain.FieldErrors
	var refused domain.InvalidConfiguration
	var ambiguous ports.AmbiguousID
	var inUse domain.InUse
	var unknown ports.UnknownRecipients
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &p):
	case errors.As(err, &broken):
		p = invalid(broken...)
	case errors.As(err, &refused):
		p = newProblem(http.StatusUnprocessableEntity, slugInvalidConfig, refused.Detail)
		p.Errors = refused.Errors
	case errors.Is(err, ports.ErrAlreadyExists):
		p = newProblem(http.StatusConflict, slugAlreadyExists, "")
	case errors.As(err, &inUse):
		p = newProblem(http.StatusConflict, slugInUse, "the Templates listed cite it: nothing was written")
		p.Templates = inUse.Templates
		if inUse.Flows != nil {
			p.Detail, p.Flows = "the Flows listed cite it: nothing was written", inUse.Flows
		}
	case errors.As(err, &ambiguous):
		p = newProblem(http.StatusConflict, slugAmbiguousID, "the id was published at more than one occurred_at: repeat with one of the candidates")
		for _, at := range ambiguous.Candidates {
			p.Candidates = append(p.Candidates, at.UTC())
		}
	case errors.As(err, &unknown):
		p = newProblem(http.StatusUnprocessableEntity, slugUnknownRecipients, "some external_ids have no Recipient: nothing was written")
		p.Missing = unknown.Missing
	case errors.Is(err, domain.ErrIdempotencyKeyReused):
		p = newProblem(http.StatusUnprocessableEntity, slugKeyReused, "the Idempotency-Key was used with another body in the last 24 h")
	case errors.Is(err, domain.ErrIdempotencyKeyInFlight):
		p = newProblem(http.StatusConflict, slugKeyInFlight, "another request with the Idempotency-Key is still publishing: repeat in a few seconds")
	case errors.Is(err, ports.ErrNotFound):
		p = newProblem(http.StatusNotFound, slugNotFound, "")
	case errors.As(err, &tooLarge): // the body passed limitBody's cap
		p = newProblem(http.StatusRequestEntityTooLarge, slugPayloadTooLarge, "")
	default:
		_ = c.Error(err)
		p = newProblem(http.StatusInternalServerError, slugInternal, "")
	}
	p.RequestID = c.GetString(requestIDKey)
	c.Header("Content-Type", "application/problem+json")
	c.AbortWithStatusJSON(p.Status, p)
}
