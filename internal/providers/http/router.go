// Package http is the API: Gin stays inside this folder.
package http

import (
	"crypto/rand"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/felipemaejima/message-dispatcher/docs/api"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"
)

func init() {
	gin.SetMode(gin.ReleaseMode) // no debug lines in the JSON log
	binding.EnableDecoderDisallowUnknownFields = true
	// errors[].field is the JSON path, not the Go one
	binding.Validator.Engine().(*validator.Validate).RegisterTagNameFunc(func(f reflect.StructField) string {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		return name
	})
}

// New returns the API handler.
func New(logger *slog.Logger) http.Handler { return router(logger) }

func router(logger *slog.Logger) *gin.Engine {
	r := gin.New()
	r.UseRawPath = true // a%2Fb is one segment (external_id), unescaped to a/b
	r.UnescapePathValues = true
	r.Use(requestID, logRequests(logger), recovery, limitBody)
	v1 := r.Group("/v1")
	v1.GET("/openapi.yaml", func(c *gin.Context) { c.Data(http.StatusOK, "application/yaml", api.OpenAPI) })
	r.NoRoute(handle(func(*gin.Context) error { return newProblem(http.StatusNotFound, slugNotFound, "") }))
	return r
}

const requestIDKey = "request_id"

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// requestID keeps the client's X-Request-Id when it is safe to echo and log, else makes a UUID.
func requestID(c *gin.Context) {
	id := c.GetHeader("X-Request-Id")
	if !validRequestID.MatchString(id) {
		id = newUUID()
	}
	c.Set(requestIDKey, id)
	c.Header("X-Request-Id", id)
}

// newUUID returns a random (version 4) UUID.
func newUUID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// logRequests writes one line per request. It logs the route template, not the
// path, which may carry an external_id; the fields and levels belong to telemetry.
func logRequests(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		status := c.Writer.Status()
		attrs := []any{"method", c.Request.Method, "route", c.FullPath(), "status", status,
			"duration_ms", time.Since(start).Milliseconds(), requestIDKey, c.GetString(requestIDKey)}
		level := slog.LevelInfo
		if status >= http.StatusInternalServerError {
			level = slog.LevelError
		}
		if len(c.Errors) > 0 {
			attrs = append(attrs, "error", c.Errors.Errors())
		}
		logger.Log(c.Request.Context(), level, "request", attrs...)
	}
}
