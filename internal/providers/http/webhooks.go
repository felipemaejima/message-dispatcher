package http

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/gin-gonic/gin"
)

// logAttrsKey holds the attributes a handler adds to its request line.
const logAttrsKey = "log_attrs"

// receiveReports is POST /v1/webhooks/{project}/{channel}, outside the Bearer:
// the Provider's signature is the only authentication. In order: the URL by
// the rules, without a query; the Channel, read every time; its Provider; the
// raw body; ParseReports; each Ref decoded, the others discarded; one
// delivery_report per report on the bulk queue; 204 after the last confirm
// (docs/specs/delivery-reports.md#ordem).
func receiveReports(logger *slog.Logger, channels *application.Channels, notifiers map[string]ports.Notifier, publisher ports.Publisher) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		project, name := c.Param("project"), c.Param("channel")
		if !domain.ValidSlug(project) {
			return ports.ErrNotFound
		}
		ch, err := channels.Get(c.Request.Context(), project, name)
		if err != nil {
			return err
		}
		c.Set(logAttrsKey, []any{"project", project, "channel", name}) // found: the URL is no longer anyone's guess
		if ch.Unreadable {
			// ponytail: log de credencial ilegível por pedido na rota; amostrar se um Channel quebrado inundar o log.
			logger.Error("channel credentials unreadable", "project", project, "channel", name)
			return ports.ErrNotFound
		}
		notifier, ok := notifiers[ch.Provider]
		if !ok {
			return ports.ErrNotFound
		}
		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			return err
		}
		log := logger.With("project", project, "channel", name, "provider", ch.Provider)
		reports, err := notifier.ParseReports(domain.ChannelConfig{Settings: ch.Settings, Credentials: ch.Credentials}, c.Request.Header, body)
		switch {
		case errors.Is(err, domain.ErrNoReports):
			return ports.ErrNotFound
		case errors.Is(err, domain.ErrInvalidSignature): // no WWW-Authenticate: the route takes no Bearer
			return newProblem(http.StatusUnauthorized, slugUnauthorized, "")
		case err != nil: // signed, but the Provider's format changed: an error would only make it retry
			log.Warn("webhook body not understood")
			c.Status(http.StatusNoContent)
			return nil
		}
		for _, r := range reports {
			if _, _, err := domain.DecodeDeliveryRef(r.Ref); err != nil {
				// ponytail: descarte na API só no log debug; contador próprio se um Channel mal configurado precisar de alerta.
				log.Debug("delivery report discarded")
				continue
			}
			message, err := json.Marshal(struct {
				Version    int               `json:"version"`
				Type       string            `json:"type"`
				Project    string            `json:"project"`
				Channel    string            `json:"channel"`
				Provider   string            `json:"provider"`
				Ref        string            `json:"ref"`
				ReportType domain.ReportType `json:"report_type"`
				ReportedAt time.Time         `json:"reported_at"`
			}{2, domain.TypeDeliveryReport, project, name, ch.Provider, r.Ref, r.Type, r.ReportedAt})
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(c.Request.Context(), publishTimeout)
			err = publisher.Publish(ctx, domain.QueueBulk, message)
			cancel()
			if err != nil {
				_ = c.Error(err)
				return newProblem(http.StatusServiceUnavailable, slugUnavailable, "the broker did not take the report: repeat later")
			}
		}
		c.Status(http.StatusNoContent)
		return nil
	})
}
