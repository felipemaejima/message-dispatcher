// Package http is the API: Gin stays inside this folder.
package http

import (
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/docs/api"
	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	httpRequests = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dispatcher_http_requests_total",
		Help: "API requests, by route template, method and status.",
	}, []string{"route", "method", "code"})
	httpDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "dispatcher_http_request_duration_seconds",
		Help:    "API request duration, by route template and method.",
		Buckets: prometheus.DefBuckets,
	}, []string{"route", "method"})
)

// standardMethods are the method label's values; any other method, which the
// client chooses freely, is other, so it cannot grow the series.
var standardMethods = []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
	http.MethodPatch, http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace}

func init() { gin.SetMode(gin.ReleaseMode) } // no debug lines in the JSON log

// Services is what the API calls.
type Services struct {
	Keys            ports.Keys // authenticates every request outside the open routes
	Projects        *application.Projects
	ProjectKeys     *application.ProjectKeys
	AuditLog        ports.AuditLog
	Channels        *application.Channels
	Templates       *application.Templates
	Recipients      *application.Recipients
	Groups          *application.Groups
	Flows           *application.Flows
	Notifiers       map[string]ports.Notifier // the Provider registry, keyed by Provider name
	Publisher       ports.Publisher           // the broker POST /v1/direct-messages and POST /v1/events publish to
	IdempotencyKeys ports.IdempotencyKeys     // the Idempotency-Key of POST /v1/direct-messages and POST /v1/events
	HistoryReader   ports.HistoryReader
}

// New returns the API handler.
func New(logger *slog.Logger, s Services) http.Handler { return router(logger, s) }

// router applies the auth per route group: each group takes one kind of key.
func router(logger *slog.Logger, s Services) *gin.Engine {
	r := gin.New()
	r.UseEscapedPath = true // a%2Fb is one segment (external_id); unescapeParams makes it a/b
	r.UnescapePathValues = false
	r.Use(recovery(logger), requestID, logRequests(logger), limitBody, unescapeParams)
	v1 := r.Group("/v1")
	v1.GET("/openapi.yaml", func(c *gin.Context) { c.Data(http.StatusOK, "application/yaml", api.OpenAPI) })
	v1.POST("/webhooks/:project/:channel", receiveReports(logger, s.Channels, s.Notifiers, s.Publisher))
	projects := v1.Group("/projects", authenticate(s.Keys), onlyInstanceKey)
	projects.POST("", createProject(s.Projects))
	projects.GET("", listProjects(s.Projects))
	projects.POST("/:project/keys", createProjectKey(s.ProjectKeys))
	projects.GET("/:project/keys", listProjectKeys(s.ProjectKeys))
	projects.DELETE("/:project/keys/:key_id", revokeProjectKey(s.ProjectKeys))
	v1.GET("/audit-log", authenticate(s.Keys), projectKeyCovering(domain.ScopeManage), listAuditLog(s.AuditLog))
	channels := v1.Group("/channels", authenticate(s.Keys), projectKeyCovering(domain.ScopeManage))
	channels.POST("", createChannel(s.Channels))
	channels.GET("", listChannels(s.Channels))
	channels.GET("/:name", getChannel(s.Channels))
	channels.PATCH("/:name", patchChannel(s.Channels))
	channels.DELETE("/:name", deleteChannel(s.Channels))
	templates := v1.Group("/templates", authenticate(s.Keys), projectKeyCovering(domain.ScopeManage))
	templates.POST("", createTemplate(s.Templates))
	templates.GET("", listTemplates(s.Templates))
	templates.GET("/:key", getTemplate(s.Templates))
	templates.PUT("/:key", putTemplate(s.Templates))
	templates.DELETE("/:key", deleteTemplate(s.Templates))
	templates.GET("/:key/versions", listTemplateVersions(s.Templates))
	templates.GET("/:key/versions/:n", getTemplateVersion(s.Templates))
	recipients := v1.Group("/recipients", authenticate(s.Keys), projectKeyCovering(domain.ScopeManage))
	recipients.POST("", createRecipient(s.Recipients))
	recipients.GET("", listRecipients(s.Recipients))
	recipients.GET("/:external_id", getRecipient(s.Recipients))
	recipients.PATCH("/:external_id", patchRecipient(s.Recipients))
	recipients.DELETE("/:external_id", deleteRecipient(s.Recipients))
	groups := v1.Group("/groups", authenticate(s.Keys), projectKeyCovering(domain.ScopeManage))
	groups.POST("", createGroup(s.Groups))
	groups.GET("", listGroups(s.Groups))
	groups.GET("/:key", getGroup(s.Groups))
	groups.DELETE("/:key", deleteGroup(s.Groups))
	groups.POST("/:key/members", changeMembers(s.Groups, s.Groups.AddMembers))
	groups.DELETE("/:key/members", changeMembers(s.Groups, s.Groups.RemoveMembers))
	groups.GET("/:key/members", listMembers(s.Groups))
	flows := v1.Group("/flows", authenticate(s.Keys), projectKeyCovering(domain.ScopeManage))
	flows.POST("", createFlow(s.Flows))
	flows.GET("", listFlows(s.Flows))
	flows.GET("/:key", getFlow(s.Flows))
	flows.PATCH("/:key", patchFlow(s.Flows))
	flows.DELETE("/:key", deleteFlow(s.Flows))
	v1.GET("/providers", authenticate(s.Keys), projectKeyCovering(domain.ScopeManage), listProviders(s.Notifiers))
	v1.POST("/direct-messages", authenticate(s.Keys), projectKeyCovering(domain.ScopePublish), createDirectMessage(s.Publisher, s.IdempotencyKeys))
	v1.POST("/events", authenticate(s.Keys), projectKeyCovering(domain.ScopePublish), createEvent(s.Publisher, s.IdempotencyKeys))
	v1.GET("/publications/:id", authenticate(s.Keys), projectKeyCovering(domain.ScopePublish, domain.ScopeManage), getPublication(s.HistoryReader))
	v1.GET("/publications/:id/deliveries", authenticate(s.Keys), projectKeyCovering(domain.ScopePublish, domain.ScopeManage), listPublicationDeliveries(s.HistoryReader))
	v1.GET("/deliveries", authenticate(s.Keys), projectKeyCovering(domain.ScopeManage), listDeliveries(s.HistoryReader))
	v1.GET("/deliveries/:id", authenticate(s.Keys), projectKeyCovering(domain.ScopePublish, domain.ScopeManage), getDelivery(s.HistoryReader))
	v1.GET("/rejected-publications", authenticate(s.Keys), projectKeyCovering(domain.ScopePublish, domain.ScopeManage),
		listRejectedPublications(s.HistoryReader))
	r.NoRoute(handle(func(*gin.Context) error { return newProblem(http.StatusNotFound, slugNotFound, "") }))
	return r
}

// unescapeParams unescapes each path param once, as a path segment: + stays +,
// where gin's own unescaping reads it as a query's space. A bad escape names nothing: 404.
func unescapeParams(c *gin.Context) {
	for i, p := range c.Params {
		v, err := url.PathUnescape(p.Value)
		if err != nil {
			abort(c, newProblem(http.StatusNotFound, slugNotFound, ""))
			return
		}
		c.Params[i].Value = v
	}
}

const requestIDKey = "request_id"

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// requestID keeps the client's X-Request-Id when it is safe to echo and log, else makes a UUID.
func requestID(c *gin.Context) {
	id := c.GetHeader("X-Request-Id")
	if !validRequestID.MatchString(id) {
		id = uuid.New().String()
	}
	c.Set(requestIDKey, id)
	c.Header("X-Request-Id", id)
}

// logRequests writes one line per request, also when a panic passes through on
// its way to recovery, at debug for a 2xx, info for a 4xx and error for a 5xx
// (docs/specs/telemetry.md#log). It logs the route template, never the path nor
// the query, which may carry an external_id, the key_id and project of an
// authenticated key, and what the handler put under logAttrsKey. It also counts the request and its duration by the same
// route (docs/specs/telemetry.md#http).
func logRequests(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		returned := false
		defer func() {
			status := c.Writer.Status()
			if !returned && !c.Writer.Written() { // recovery answers this panic with a 500
				status = http.StatusInternalServerError
			}
			route := c.FullPath()
			if route == "" {
				route = "unmatched"
			}
			elapsed := time.Since(start)
			method := c.Request.Method
			if !slices.Contains(standardMethods, method) {
				method = "other"
			}
			httpRequests.WithLabelValues(route, method, strconv.Itoa(status)).Inc()
			httpDuration.WithLabelValues(route, method).Observe(elapsed.Seconds())
			attrs := []any{"method", c.Request.Method, "route", route, "status", status,
				"duration_ms", elapsed.Milliseconds(), requestIDKey, c.GetString(requestIDKey)}
			if k, ok := principal(c); ok {
				attrs = append(attrs, "key_id", k.ID)
				if !k.IsInstanceKey() {
					attrs = append(attrs, "project", k.Project)
				}
			}
			extra, _ := c.Get(logAttrsKey)
			if extra, ok := extra.([]any); ok {
				attrs = append(attrs, extra...)
			}
			level := slog.LevelDebug
			switch {
			case status >= http.StatusInternalServerError:
				level = slog.LevelError
			case status >= http.StatusBadRequest:
				level = slog.LevelInfo
			}
			if status >= http.StatusInternalServerError && len(c.Errors) > 0 { // a 5xx's cause, from abort or c.Error, goes only to the log
				attrs = append(attrs, "error", c.Errors.Errors())
			}
			logger.Log(c.Request.Context(), level, "request", attrs...)
		}()
		c.Next()
		returned = true
	}
}

// listProjects is GET /v1/projects: the page of Projects by slug.
func listProjects(projects *application.Projects) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		return pageByKey(c, domain.ValidSlug, func(after string, limit int) ([]domain.Project, error) {
			return projects.List(c.Request.Context(), after, limit)
		}, func(p domain.Project) any { return p.Slug })
	})
}

// listProviders is GET /v1/providers: what each registered Provider declares, by
// name. The page is built once, from the process's memory, and ignores limit and
// cursor. A list without fields is [], never null.
func listProviders(notifiers map[string]ports.Notifier) gin.HandlerFunc {
	type provider struct {
		Name string `json:"name"`
		domain.ProviderFields
	}
	p := page[provider]{Data: []provider{}}
	for _, name := range slices.Sorted(maps.Keys(notifiers)) {
		f := notifiers[name].Fields()
		for _, list := range []*[]domain.Field{&f.Settings, &f.Credentials, &f.Content} {
			if *list == nil {
				*list = []domain.Field{}
			}
		}
		p.Data = append(p.Data, provider{name, f})
	}
	return func(c *gin.Context) { c.JSON(http.StatusOK, p) }
}

// createProject is POST /v1/projects: 201 with the Project, no Location, for
// a Project has no item route.
func createProject(projects *application.Projects) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var body struct {
			Slug string `json:"slug"`
		}
		if err := bind(c, &body); err != nil {
			return err
		}
		actor, _ := principal(c)
		p, err := projects.Create(c.Request.Context(), actor, body.Slug)
		if err != nil {
			return err
		}
		c.JSON(http.StatusCreated, p)
		return nil
	})
}

// listAuditLog is GET /v1/audit-log: the page of the audit_log of the key's
// Project, newest first. The Project is always the key's.
func listAuditLog(audit ports.AuditLog) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		k, _ := principal(c)
		f := ports.AuditFilter{Project: k.Project, ResourceType: c.Query("resource_type"),
			ResourceID: c.Query("resource_id"), ActorID: c.Query("actor_id")}
		var err error
		if f.From, f.To, err = period(c); err != nil {
			return err
		}
		f.After = ports.AuditPosition{OccurredAt: f.To, ID: math.MaxInt64} // before every row of the interval
		limit, err := readPage(c, &f.After)
		if err != nil {
			return err
		}
		rows, err := audit.ListAuditEntries(c.Request.Context(), f, limit+1)
		if err != nil {
			return err
		}
		p, err := newPage(c, rows, limit, func(i domain.AuditItem) any { return ports.AuditPosition{OccurredAt: i.OccurredAt, ID: i.ID} })
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, p)
		return nil
	})
}

// createProjectKey is POST /v1/projects/{project}/keys: 201 with the key, the only
// time it is shown, and no Location, for a Project key has no item route.
func createProjectKey(keys *application.ProjectKeys) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		var body struct {
			Scope domain.Scope `json:"scope"`
		}
		if err := bind(c, &body); err != nil {
			return err
		}
		actor, _ := principal(c)
		k, secret, err := keys.Create(c.Request.Context(), actor, c.Param("project"), body.Scope)
		if err != nil {
			return err
		}
		c.JSON(http.StatusCreated, gin.H{"id": k.ID, "prefix": k.Prefix, "scope": k.Scope, "key": secret, "created_at": k.CreatedAt})
		return nil
	})
}

// listProjectKeys is GET /v1/projects/{project}/keys: the page of the Project's
// keys, revoked ones included, by created_at then id.
func listProjectKeys(keys *application.ProjectKeys) gin.HandlerFunc {
	type position struct {
		CreatedAt time.Time `json:"created_at"`
		ID        string    `json:"id"`
	}
	return handle(func(c *gin.Context) error {
		var after position
		limit, err := readPage(c, &after)
		if err != nil {
			return err
		}
		if after.ID != "" { // the cursor is not signed: parse it, hand Postgres the canonical form
			id, err := uuid.Parse(after.ID)
			if err != nil {
				return newProblem(http.StatusBadRequest, slugValidation, "cursor does not decode")
			}
			after.ID = id.String()
		}
		rows, err := keys.List(c.Request.Context(), c.Param("project"), after.CreatedAt, after.ID, limit+1)
		if err != nil {
			return err
		}
		p, err := newPage(c, rows, limit, func(k domain.Key) any { return position{k.CreatedAt, k.ID} })
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, p)
		return nil
	})
}

// revokeProjectKey is DELETE /v1/projects/{project}/keys/{key_id}: 204, also for a
// key already revoked.
func revokeProjectKey(keys *application.ProjectKeys) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		actor, _ := principal(c)
		if err := keys.Revoke(c.Request.Context(), actor, c.Param("project"), c.Param("key_id")); err != nil {
			return err
		}
		c.Status(http.StatusNoContent)
		return nil
	})
}
